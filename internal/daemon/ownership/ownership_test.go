package ownership_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/ownership"
	"glitched-nova/internal/daemon/store"
)

const howToFix = `Add it to %s in internal/daemon/ownership/ownership.go with its class:
  HubOwned    only the hub has the real copy (issues, settings, ...)
  Produced    made by a thread on a sandbox, then stored on the hub (messages, ...)
  Code        commits and uncommitted changes
  Disposable  can be lost with the sandbox (caches, logs, ...)
  Machine     belongs to one daemon (identity, pairing, ...)
For the first three, name the data. A new name also needs a check in
TestSandboxVanishes (internal/daemon/server/sandbox_vanishes_test.go).`

func TestEntriesAreComplete(t *testing.T) {
	t.Parallel()
	for _, list := range [][]ownership.Entry{ownership.Tables, ownership.Files} {
		seen := map[string]bool{}
		for _, x := range list {
			if seen[x.Name] {
				t.Errorf("%s is listed twice", x.Name)
			}
			seen[x.Name] = true
			if !x.Class.Valid() {
				t.Errorf("%s has unknown class %q", x.Name, x.Class)
			}
			if x.Class.Durable() && len(x.Data) == 0 {
				t.Errorf("%s is %s, so it has to name its data", x.Name, x.Class)
			}
			if !x.Class.Durable() && (len(x.Data) > 0 || x.Why == "") {
				t.Errorf("%s is %s, so it needs a reason and no data", x.Name, x.Class)
			}
		}
	}
}

// The tables come from a database that the store has just created, so a new
// migration can't be missed.
func TestTablesAreListed(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Names that start with sqlite_ belong to SQLite itself.
	rows, err := s.ReadQuery(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	real := map[string]bool{}
	for _, row := range rows.Values {
		name, ok := row[0].(string)
		if !ok {
			t.Fatalf("table name is %T", row[0])
		}
		real[name] = true
		if _, ok := ownership.Find(ownership.Tables, name); !ok {
			t.Errorf("table %s has no owner. "+howToFix, name, "Tables")
		}
	}
	for _, x := range ownership.Tables {
		if !real[x.Name] {
			t.Errorf("table %s is listed in internal/daemon/ownership/ownership.go but isn't in the database. Remove it.", x.Name)
		}
	}
}

// dynamicNames are files where a name that is joined to the data directory
// can't be read from the code, with what it is instead.
var dynamicNames = map[string]string{
	"internal/daemon/lifecycle/hostid.go": "temporary file, renamed to host-id",
	"internal/ui/state/visuals.go":        "only looks in folders that are listed",
}

func TestFilesAreListed(t *testing.T) {
	t.Parallel()
	names, unknown := dataDirNames(t, filepath.Join("..", "..", ".."))
	for name, at := range names {
		if _, ok := ownership.Find(ownership.Files, name); !ok {
			t.Errorf("%s: %q in the data directory has no owner. "+howToFix, at, name, "Files")
		}
	}
	for _, at := range unknown {
		t.Errorf("%s: can't tell which name in the data directory this is. Use a constant name, or add it to dynamicNames in this test.", at)
	}
	// If the scan stops finding names, it proves nothing.
	for _, name := range []string{"nova.sqlite", "secrets", "artifacts", "hubs.json", "worktree-folders.json", "account-pool", "sandbox-auth"} {
		if names[name] == "" {
			t.Errorf("the scan no longer finds %q", name)
		}
	}
}

var dataDirName = regexp.MustCompile(`(?i)^data_?dir$`)

// dataDirNames scans the Go code under root for calls that get a data directory
// followed by a name. It returns the names with where they are used, and the
// uses in filepath.Join whose name it can't read.
func dataDirNames(t *testing.T, root string) (names map[string]string, unknown []string) {
	t.Helper()
	type file struct {
		path, dir string
		ast       *ast.File
	}
	var files []file
	fset := token.NewFileSet()
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			parsed, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			files = append(files, file{filepath.ToSlash(rel), filepath.Dir(path), parsed})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// String constants, by directory and name for their own package and by
	// package name and name for the others.
	consts := map[string]string{}
	for _, f := range files {
		for _, decl := range f.ast.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, value := range vs.Values {
					if lit, ok := value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						s, _ := strconv.Unquote(lit.Value)
						consts[f.dir+"."+vs.Names[i].Name] = s
						consts[f.ast.Name.Name+"."+vs.Names[i].Name] = s
					}
				}
			}
		}
	}

	var read func(f file, x ast.Expr) string
	read = func(f file, x ast.Expr) string {
		switch x := x.(type) {
		case *ast.BasicLit:
			s, _ := strconv.Unquote(x.Value)
			return s
		case *ast.Ident:
			return consts[f.dir+"."+x.Name]
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok {
				return consts[pkg.Name+"."+x.Sel.Name]
			}
		case *ast.BinaryExpr: // A name with something added, as for a temporary file.
			return read(f, x.X)
		}
		return ""
	}
	isDataDir := func(x ast.Expr) bool {
		if lit, ok := x.(*ast.BasicLit); ok {
			return lit.Value == strconv.Quote(lifecycle.DefaultProdDirName)
		}
		if call, ok := x.(*ast.CallExpr); ok {
			x = call.Fun
		}
		switch x := x.(type) {
		case *ast.Ident:
			return dataDirName.MatchString(x.Name)
		case *ast.SelectorExpr:
			return dataDirName.MatchString(x.Sel.Name)
		}
		return false
	}

	names = map[string]string{}
	for at, value := range consts { // Constant paths, such as ".glitched-nova/x/y".
		if rest, ok := strings.CutPrefix(value, lifecycle.DefaultProdDirName+"/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			names[name] = at
		}
	}
	for _, f := range files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			at := slices.IndexFunc(call.Args, isDataDir)
			if at < 0 || at+1 >= len(call.Args) {
				return true
			}
			where := f.path + ":" + strconv.Itoa(fset.Position(call.Pos()).Line)
			fn, _ := call.Fun.(*ast.SelectorExpr)
			join := fn != nil && fn.Sel.Name == "Join"
			name, _, _ := strings.Cut(filepath.ToSlash(read(f, call.Args[at+1])), "/")
			switch {
			case name != "":
				names[name] = where
			case join && dynamicNames[f.path] == "":
				unknown = append(unknown, where)
			}
			return true
		})
	}
	return names, unknown
}
