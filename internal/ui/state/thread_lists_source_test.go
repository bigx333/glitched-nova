package state

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The lists of threads change only in these functions, which keep the records of
// single threads right as well. Others call ShowThreads, ShowSubagents,
// ShowCaptains, UpsertThread, ForgetThread or UpdateThreadCopies.
var mayChangeThreadLists = []string{
	"ShowThreads", "ShowSubagents", "ShowCaptains", "ApplyCaptainRosters",
	"UpsertThread", "ForgetThread",
	"FailPendingLaunch", "CompletePendingLaunch", // of a thread the hub doesn't have yet
	"DemoteCaptain", // from one list to the other
	"SwitchToHub",   // with the records
}

// These fields of the same names are not the app's lists.
var otherThreadLists = []string{
	"cmd/nova/backend.go ws",
	"internal/ui/mobile/thread_groups.go needsYou",
	"internal/ui/mobile/thread_groups.go out[main]",
	"internal/ui/pages/pages.go p",
	"internal/ui/pages/threads.go p",
	"internal/ui/threads/threads.go groups[i]",
}

// threadListChanges returns where a file assigns to a list of threads, or to one
// of its elements, as "function: X.Field", or edits a thread that it looked up
// in them, as "function: *x".
func threadListChanges(file *ast.File, name string) []string {
	var found []string
	for _, decl := range file.Decls {
		where := "package"
		if f, ok := decl.(*ast.FuncDecl); ok {
			where = f.Name.Name
			if strings.HasPrefix(name, "internal/ui/state/") && slices.Contains(mayChangeThreadLists, where) {
				continue
			}
		}
		check := func(e ast.Expr) {
			for e != nil {
				switch x := e.(type) {
				case *ast.SelectorExpr:
					switch x.Sel.Name {
					case "Threads", "Subagents", "Captains", "CaptainRosters":
						if owner := types.ExprString(x.X); !slices.Contains(otherThreadLists, name+" "+owner) {
							found = append(found, where+": "+owner+"."+x.Sel.Name)
						}
						return
					}
					e = x.X
				case *ast.IndexExpr:
					e = x.X
				case *ast.ParenExpr:
					e = x.X
				case *ast.StarExpr:
					e = x.X
				default:
					return
				}
			}
		}
		looked := map[string]bool{} // names of threads that were looked up
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				// Its parameters hide what has the same name outside.
				outer := looked
				looked = maps.Clone(looked)
				for _, f := range n.Type.Params.List {
					for _, p := range f.Names {
						delete(looked, p.Name)
					}
				}
				ast.Inspect(n.Body, visit)
				looked = outer
				return false
			case *ast.AssignStmt:
				for _, e := range n.Lhs {
					check(e)
					if sel, ok := e.(*ast.SelectorExpr); ok {
						if x, ok := sel.X.(*ast.Ident); ok && looked[x.Name] {
							found = append(found, where+": *"+x.Name)
						}
					}
				}
				if x, ok := n.Lhs[0].(*ast.Ident); ok {
					looked[x.Name] = false
					if call, ok := n.Rhs[0].(*ast.CallExpr); ok {
						if f, ok := call.Fun.(*ast.SelectorExpr); ok {
							looked[x.Name] = slices.Contains([]string{"FindThread", "KnownThread", "listedThread"}, f.Sel.Name)
						}
					}
				}
			case *ast.RangeStmt:
				check(n.Key)
				check(n.Value)
			case *ast.UnaryExpr:
				if _, field := n.X.(*ast.SelectorExpr); n.Op == token.AND && field {
					check(n.X) // to assign through it
				}
			}
			return true
		}
		ast.Inspect(decl, visit)
	}
	return found
}

func TestThreadListsChangeInOnePlace(t *testing.T) {
	root, files := filepath.Join("..", "..", ".."), 0
	for _, dir := range []string{"internal/ui", "cmd/nova"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files++
			name, err := filepath.Rel(root, path)
			for _, c := range threadListChanges(file, filepath.ToSlash(name)) {
				t.Errorf("%s: %s is changed directly; use ShowThreads, ShowSubagents, ShowCaptains, UpsertThread, ForgetThread or UpdateThreadCopies", name, c)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("only %d files checked", files)
	}
}

func TestThreadListCheckFindsChanges(t *testing.T) {
	src := `package x
func f(st *state.AppState, r *refresher) {
	st.Threads = nil
	x, r.state.Captains = 1, nil
	func() { st.Subagents[0] = th }()
	st.Threads[i].Settled = true
	st.CaptainRosters["cap"] = nil
	p := &st.Threads
	n := len(st.Threads)
	_ = st.Captains
	st.ShowThreads(nil)
	if th, ok := st.FindThread("t"); ok {
		th.Title = "x"
		st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Title = "x" })
		func() { th.Title = "x" }()
		copied := *th
		copied.Title = "x"
	}
}
func ShowThreads() { st.Threads = nil }`
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"f: st.Threads", "f: r.state.Captains", "f: st.Subagents", "f: st.Threads", "f: st.CaptainRosters", "f: st.Threads", "f: *th", "f: *th", "ShowThreads: st.Threads"}
	if got := threadListChanges(file, "cmd/nova/x.go"); !slices.Equal(got, want) {
		t.Errorf("found %q\nwant  %q", got, want)
	}
}
