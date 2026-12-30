package state

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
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
	"SetThreadStatus",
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
// of its elements, as "function: X.Field".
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
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, e := range n.Lhs {
					check(e)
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
		})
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
}
func ShowThreads() { st.Threads = nil }`
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"f: st.Threads", "f: r.state.Captains", "f: st.Subagents", "f: st.Threads", "f: st.CaptainRosters", "f: st.Threads", "ShowThreads: st.Threads"}
	if got := threadListChanges(file, "cmd/nova/x.go"); !slices.Equal(got, want) {
		t.Errorf("found %q\nwant  %q", got, want)
	}
}
