package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPlanHasEachPieceOnce(t *testing.T) {
	var pkgs []pkg
	for path := range slow {
		pkgs = append(pkgs, pkg{ImportPath: module + path})
	}
	slices.SortFunc(pkgs, func(a, b pkg) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	for n := 1; n < 9; n++ {
		times := map[string]int{}
		for _, part := range plan(pkgs, n) {
			for _, u := range part {
				times[strings.TrimPrefix(u.Path, module)+" "+u.Piece]++
			}
		}
		want := 0
		for path := range slow {
			names := []string{path + " "}
			if of := pieces[path]; of > 0 {
				names = nil
				for i := range of {
					names = append(names, fmt.Sprintf("%s %d/%d", path, i+1, of))
				}
			}
			for _, name := range names {
				if want++; times[name] != 1 {
					t.Errorf("%d parts: %q is in them %d times", n, name, times[name])
				}
			}
		}
		if len(times) != want {
			t.Errorf("%d parts have %v", n, times)
		}
	}
}

// Whatever is missing from the results is an error, not only what failed.
func TestCheckFindsWhatIsMissing(t *testing.T) {
	const a, server = module + "a", module + "internal/daemon/server"
	event := func(action, path, test string) string {
		return fmt.Sprintf(`{"Action":%q,"Package":%q,"Test":%q,"Output":"said"}`+"\n", action, path, test)
	}
	passes := func(path string, tests ...string) (out string) {
		for _, test := range tests {
			out += event("run", path, test) + event("pass", path, test)
		}
		return out + event("pass", path, "")
	}
	good := map[string]string{"part-1.json": passes(a, "TestA", "TestA/sub") + event("skip", module+"none", "")}
	for i, test := range []string{"TestS1", "TestS2", "TestS3", "TestS4"} {
		name := fmt.Sprintf("glitched-nova_internal_daemon_server.%d-of-4", i+1)
		good[name+".list"] = server + "\nTestS1\nTestS2\nTestS3\nTestS4\n"
		good[name+".0.json"] = passes(server, test)
	}
	pkgs := []pkg{{ImportPath: a, TestGoFiles: []string{"a_test.go"}}, {ImportPath: module + "none"}, {ImportPath: server, XTestGoFiles: []string{"s_test.go"}}}
	const second = "glitched-nova_internal_daemon_server.2-of-4"
	for _, tc := range []struct {
		name   string
		change map[string]string // "" removes a file
		want   string            // in the only error, "" for none
	}{
		{"all is there", nil, ""},
		{"a skipped test", map[string]string{"part-1.json": event("skip", a, "TestA") + event("pass", a, "") + event("skip", module+"none", "")}, ""},
		{"a failed test", map[string]string{"part-1.json": event("fail", a, "TestA") + event("fail", a, "") + event("skip", module+"none", "")}, "a: TestA failed"},
		{"a package that failed without a test", map[string]string{"part-1.json": event("pass", a, "TestA") + event("fail", a, "") + event("skip", module+"none", "")}, `a: it ended with "fail"`},
		{"a test that didn't end", map[string]string{"part-1.json": event("run", a, "TestA") + event("fail", a, "") + event("skip", module+"none", "")}, "a: TestA didn't end"},
		{"a package that didn't end", map[string]string{"part-1.json": event("pass", a, "TestA") + event("skip", module+"none", "")}, `a: it ended with "nothing"`},
		{"a package that ran no test", map[string]string{"part-1.json": event("pass", a, "") + event("skip", module+"none", "")}, "a: it has tests, and none was run"},
		{"a package that isn't there", map[string]string{"part-1.json": passes(a, "TestA")}, "none: it was not run"},
		{"a test that no process ran", map[string]string{second + ".0.json": passes(server)}, "internal/daemon/server: TestS2 was not run"},
		{"a process that is gone", map[string]string{second + ".0.json": ""}, "internal/daemon/server: TestS2 was not run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range good {
				if other, ok := tc.change[name]; ok {
					text = other
				}
				if text == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := &report{pkgs: map[string]*outcome{}}
			if err := r.readAll(dir); err != nil {
				t.Fatal(err)
			}
			rows := r.verify(pkgs)
			if tc.want == "" && len(r.errors) != 0 || tc.want != "" && !slices.Equal(r.errors, []string{tc.want}) {
				t.Errorf("errors %q, want %q", r.errors, tc.want)
			}
			if tc.change == nil && (len(rows) != 2 || rows[0].passed != 1 || rows[1].passed != 4) {
				t.Errorf("rows %+v", rows)
			}
		})
	}

	// A whole piece is gone, with the list that it makes.
	dir := t.TempDir()
	for name, text := range good {
		if strings.HasPrefix(name, second) {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &report{pkgs: map[string]*outcome{}}
	if err := r.readAll(dir); err != nil {
		t.Fatal(err)
	}
	if r.verify(pkgs); !slices.Contains(r.errors, "internal/daemon/server: piece 2/4 was not run") {
		t.Errorf("errors %q", r.errors)
	}
}
