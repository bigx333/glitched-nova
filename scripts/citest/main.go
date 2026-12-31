// Command citest runs the test suite in parts, each on a machine of its own, and
// checks that together they ran all of it.
//
//	go run ./scripts/citest run -part 2/4 -out results
//	go run ./scripts/citest check results
//
// Each part leaves its results in a folder. check wants those of all parts in one,
// writes a table of them, and fails if a test failed, didn't end or didn't run.
package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const module = "glitched-nova/"

// slow has the packages that take long, in seconds that they add to a part on
// GitHub's Linux machines. Undivided packages run at the same time as others, so
// theirs are half of what go test says. A wrong number only makes the parts end at
// different times.
var slow = map[string]int{
	"internal/daemon/server":       360,
	"internal/ui/mobile":           290,
	"internal/daemon/orchestrator": 120,
	"internal/ui/thread":           110,
	"internal/ui/shell":            60,
	"cmd/nova":                     55,
	"internal/daemon/hosts":        30,
	"internal/daemon/runtime/git":  30,
	"internal/ui/pages":            25,
	"internal/daemon/provider":     25,
	"cmd/novad":                    25,
	"internal/ui/panes":            20,
}

// pieces has the packages that several parts share, because one machine would take
// too long or, with internal/ui/mobile, not have the memory. scripts/test-shards.sh
// divides their tests.
var pieces = map[string]int{
	"internal/daemon/server": 4,
	"internal/ui/mobile":     2,
}

type pkg struct {
	ImportPath                string
	TestGoFiles, XTestGoFiles []string
}

func (p pkg) hasTests() bool { return len(p.TestGoFiles)+len(p.XTestGoFiles) > 0 }

// unit is a package, or a piece of one: Piece "2/4", or "" for all of it.
type unit struct {
	Path, Piece string
	seconds     int
}

// plan divides the packages among n parts. Each part gets the same answer.
func plan(pkgs []pkg, n int) [][]unit {
	var units []unit
	for _, p := range pkgs {
		short := strings.TrimPrefix(p.ImportPath, module)
		seconds := cmp.Or(slow[short], 5)
		if of := pieces[short]; of > 1 {
			for i := range of {
				units = append(units, unit{p.ImportPath, fmt.Sprintf("%d/%d", i+1, of), seconds / of})
			}
			continue
		}
		units = append(units, unit{p.ImportPath, "", seconds})
	}
	slices.SortStableFunc(units, func(a, b unit) int { return b.seconds - a.seconds })
	parts, load := make([][]unit, n), make([]int, n)
	for _, u := range units {
		least := 0
		for i := range load {
			if load[i] < load[least] {
				least = i
			}
		}
		parts[least] = append(parts[least], u)
		load[least] += u.seconds
	}
	return parts
}

func list() ([]pkg, error) {
	cmd := exec.Command("go", "list", "-json=ImportPath,TestGoFiles,XTestGoFiles", "./...")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var pkgs []pkg
	for dec := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return pkgs, nil
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
}

// run runs one part. Its files are named after the part, so that those of all parts
// fit into one folder.
func run(part, parts int, out string) error {
	pkgs, err := list()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	var whole []string
	var failed error
	mine := plan(pkgs, parts)[part-1]
	for _, u := range mine {
		if u.Piece == "" {
			whole = append(whole, u.Path)
		}
	}
	if len(whole) > 0 {
		f, err := os.Create(filepath.Join(out, fmt.Sprintf("part-%d.json", part)))
		if err != nil {
			return err
		}
		cmd := exec.Command("go", append([]string{"test", "-json", "-race", "-count=1", "-timeout=15m"}, whole...)...)
		cmd.Stdout, cmd.Stderr = f, os.Stderr
		fmt.Printf("%s: %d packages\n", time.Now().Format(time.TimeOnly), len(whole))
		if err := cmd.Run(); err != nil {
			failed = fmt.Errorf("go test: %w", err)
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	for _, u := range mine {
		if u.Piece == "" {
			continue
		}
		fmt.Printf("%s: %s of %s\n", time.Now().Format(time.TimeOnly), u.Piece, u.Path)
		cmd := exec.Command("scripts/test-shards.sh", u.Path)
		cmd.Env = append(os.Environ(), "GOFLAGS=-race", "NOVA_TEST_PART="+u.Piece, "NOVA_TEST_RESULTS="+out)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s of %s: %w", u.Piece, u.Path, err))
		}
	}
	fmt.Println(time.Now().Format(time.TimeOnly) + ": done")
	return failed
}

type event struct {
	Action, Package, ImportPath, Test, Output string
	Elapsed                                   float64
}

// result is what is known of a package, or of a test: how it ended, "" if it
// didn't, and its output.
type result struct {
	ended   string
	seconds float64
	output  strings.Builder
}

type outcome struct {
	runs   []*result          // of the package: one for each process
	tests  map[string]*result // with subtests, by name
	listed map[string]bool    // the tests that a divided package has
	pieces map[string]bool
}

type report struct {
	pkgs   map[string]*outcome
	build  strings.Builder // what the compiler said
	errors []string
}

func (r *report) of(path string) *outcome {
	o := r.pkgs[path]
	if o == nil {
		o = &outcome{tests: map[string]*result{}, listed: map[string]bool{}, pieces: map[string]bool{}}
		r.pkgs[path] = o
	}
	return o
}

// read reads the results of one go test, or of one process of a divided package.
func (r *report) read(in io.Reader) error {
	now := map[string]*result{}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var e event
		if json.Unmarshal(lines.Bytes(), &e) != nil || e.Action == "" {
			r.build.WriteString(lines.Text() + "\n") // of the go command
			continue
		}
		if e.Package == "" {
			r.build.WriteString(e.Output)
			continue
		}
		o := r.of(e.Package)
		if now[e.Package] == nil {
			now[e.Package] = &result{}
			o.runs = append(o.runs, now[e.Package])
		}
		res := now[e.Package]
		if e.Test != "" {
			if res = o.tests[e.Test]; res == nil {
				res = &result{}
				o.tests[e.Test] = res
			}
		}
		switch e.Action {
		case "output":
			res.output.WriteString(e.Output)
		case "pass", "fail", "skip":
			if res.ended != "fail" {
				res.ended, res.seconds = e.Action, e.Elapsed
			}
		}
	}
	return lines.Err()
}

func (r *report) readAll(dir string) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		path := filepath.Join(dir, file.Name())
		if name, ok := strings.CutSuffix(file.Name(), ".list"); ok {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			names := strings.Fields(string(raw))
			if len(names) == 0 {
				return fmt.Errorf("%s is empty", file.Name())
			}
			o := r.of(names[0])
			o.pieces[strings.Replace(name[strings.LastIndex(name, ".")+1:], "-of-", "/", 1)] = true
			for _, test := range names[1:] {
				o.listed[test] = true
			}
		} else if strings.HasSuffix(file.Name(), ".json") {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			err = r.read(f)
			_ = f.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", file.Name(), err)
			}
		}
	}
	return nil
}

func (r *report) errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// row counts the tests of a package, without subtests.
type row struct {
	path                    string
	passed, failed, skipped int
	seconds                 float64
}

// verify finds what failed and what is missing: pkgs is all that has to be there.
func (r *report) verify(pkgs []pkg) (rows []row) {
	for _, p := range pkgs {
		short, o := strings.TrimPrefix(p.ImportPath, module), r.pkgs[p.ImportPath]
		if o == nil {
			r.errorf("%s: it was not run", short)
			continue
		}
		at := row{path: short}
		before := len(r.errors)
		for i := range pieces[short] {
			if piece := fmt.Sprintf("%d/%d", i+1, pieces[short]); !o.pieces[piece] {
				r.errorf("%s: piece %s was not run", short, piece)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(o.tests)) {
			t, sub := o.tests[name], strings.Contains(name, "/")
			switch t.ended {
			case "pass":
				at.passed += count(!sub)
			case "skip":
				at.skipped += count(!sub)
			case "fail":
				at.failed += count(!sub)
				r.errorf("%s: %s failed", short, name)
			default:
				at.failed += count(!sub)
				r.errorf("%s: %s didn't end", short, name)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(o.listed)) {
			if o.tests[name] == nil {
				r.errorf("%s: %s was not run", short, name)
			}
		}
		if p.hasTests() && len(o.tests) == 0 {
			r.errorf("%s: it has tests, and none was run", short)
		}
		for _, run := range o.runs {
			at.seconds = max(at.seconds, run.seconds)
			// With a failed test, that says it.
			if run.ended != "pass" && (run.ended != "skip" || p.hasTests()) && len(r.errors) == before {
				r.errorf("%s: it ended with %q", short, cmp.Or(run.ended, "nothing"))
			}
		}
		if len(o.runs) == 0 && len(r.errors) == before {
			r.errorf("%s: it was not run", short)
		}
		if p.hasTests() {
			rows = append(rows, at)
		}
	}
	return rows
}

func count(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (r *report) writeSummary(w io.Writer, rows []row) {
	var all row
	for _, at := range rows {
		all.passed, all.failed, all.skipped = all.passed+at.passed, all.failed+at.failed, all.skipped+at.skipped
	}
	verdict := "All packages ran"
	if len(r.errors) > 0 {
		verdict = "Failed"
	}
	fmt.Fprintf(w, "### %s: %d passed, %d failed, %d skipped, in %d packages\n\n", verdict, all.passed, all.failed, all.skipped, len(rows))
	for _, e := range r.errors {
		fmt.Fprintf(w, "- %s\n", e)
	}
	fmt.Fprint(w, "\n| Package | Passed | Failed | Skipped | Seconds |\n| --- | --: | --: | --: | --: |\n")
	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Compare(b.failed, a.failed) })
	for _, at := range rows {
		fmt.Fprintf(w, "| %s | %d | %d | %d | %.0f |\n", at.path, at.passed, at.failed, at.skipped, at.seconds)
	}
	fmt.Fprint(w, "\n<details><summary>Skipped tests</summary>\n\n")
	for _, path := range slices.Sorted(maps.Keys(r.pkgs)) {
		for _, name := range slices.Sorted(maps.Keys(r.pkgs[path].tests)) {
			if t := r.pkgs[path].tests[name]; t.ended == "skip" {
				fmt.Fprintf(w, "- %s %s: `%s`\n", strings.TrimPrefix(path, module), name, strings.ReplaceAll(why(t.output.String()), "`", "'"))
			}
		}
	}
	fmt.Fprint(w, "\n</details>\n")
}

// why returns the line of a skipped test's output with the reason.
func why(output string) string {
	reason := ""
	for line := range strings.Lines(output) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "=== ") && !strings.HasPrefix(line, "--- ") {
			reason = line
		}
	}
	return reason
}

// writeFailures prints the output of what failed or didn't end.
func (r *report) writeFailures(w io.Writer) {
	fmt.Fprint(w, r.build.String())
	for _, path := range slices.Sorted(maps.Keys(r.pkgs)) {
		o := r.pkgs[path]
		bad := false
		for _, name := range slices.Sorted(maps.Keys(o.tests)) {
			if t := o.tests[name]; t.ended != "pass" && t.ended != "skip" {
				bad = true
				fmt.Fprintf(w, "\n##### %s %s\n%s", path, name, t.output.String())
			}
		}
		for _, run := range o.runs {
			if bad || run.ended != "pass" && run.ended != "skip" {
				fmt.Fprintf(w, "\n##### %s\n%s", path, run.output.String())
			}
		}
	}
}

func check(dir string) error {
	pkgs, err := list()
	if err != nil {
		return err
	}
	r := &report{pkgs: map[string]*outcome{}}
	if err := r.readAll(dir); err != nil {
		return err
	}
	rows := r.verify(pkgs)
	var summary strings.Builder
	r.writeSummary(&summary, rows)
	if len(r.errors) > 0 {
		r.writeFailures(os.Stdout)
	}
	fmt.Println(summary.String())
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.WriteString(summary.String())
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	if len(r.errors) > 0 {
		return fmt.Errorf("%d problems", len(r.errors))
	}
	return nil
}

func command(args []string) error {
	usage := errors.New("usage: citest run -part 2/4 -out <folder> | citest check <folder>")
	if len(args) == 0 {
		return usage
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	part, out := flags.String("part", "1/1", "which part to run"), flags.String("out", "results", "a folder for the results")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "run":
		var k, n int
		if _, err := fmt.Sscanf(*part, "%d/%d", &k, &n); err != nil || k < 1 || k > n || flags.NArg() != 0 {
			return usage
		}
		return run(k, n, *out)
	case "check":
		if flags.NArg() != 1 {
			return usage
		}
		return check(flags.Arg(0))
	}
	return usage
}

func main() {
	if err := command(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "citest:", err)
		os.Exit(1)
	}
}
