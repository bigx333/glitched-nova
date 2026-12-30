package panes_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A diff opened from the chat shows that file as it is now, also in a pane that
// is open on another file or another scope. If it isn't changed any more, the
// pane says so and shows no other in its place.
func TestDiffFromTheChatOpensItsFile(t *testing.T) {
	const tid = "th-diffs"
	file := func(path string) protocol.DiffFile {
		return protocol.DiffFile{Path: path, Additions: 1, OldContent: "a\n", NewContent: "a\nnew in " + path + "\n"}
	}
	a, b := file("web/a.go"), file("web/b.go")
	bk := &diffReviewMockBackend{diffFiles: []protocol.DiffFile{a, b}}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/srv/work"}}
	mgr := panes.NewManager()
	defer mgr.Close()

	st.OpenDiffs(tid, "/srv/work/web/b.go")
	tabs := func() (out []state.PaneTab) {
		var walk func(n *state.TileNode)
		walk = func(n *state.TileNode) {
			if n == nil {
				return
			}
			for _, tab := range n.Tabs {
				if tab.Kind == state.PaneDiffs {
					out = append(out, tab)
				}
			}
			walk(n.First)
			walk(n.Second)
		}
		walk(st.LayoutForThread(tid).Root)
		return out
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}
	tab := tabs()[0]
	mount := func() *ui.Tester {
		return ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			mgr.RenderPane(st, tid, tab, "side", true)
			ui.Button("Card of b.go").OnClick(func() { st.OpenDiffs(tid, "web/b.go") })
		}, 1200, 760)
	}
	tt := mount()
	shows := func(desc, text, not string) {
		t.Helper()
		waitUntil(t, tt, desc, func() bool { return tt.HasText(text) })
		if tt.HasText(not) {
			t.Fatalf("%s: shows %q; texts=%q", desc, not, tt.Texts())
		}
	}
	const gone = "This file isn't changed any more"
	shows("the file", "web/b.go", "web/a.go")

	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("a.go")
	shows("another file", "web/a.go", "web/b.go")
	click("Card of b.go")
	shows("the same card again", "web/b.go", "web/a.go")
	click("a.go")
	click("Uncommitted")
	tt.Frame()
	click("PR Preview")
	waitUntil(t, tt, "the other scope", func() bool {
		asked := bk.snapshotDiffs()
		return asked[len(asked)-1].Scope == protocol.DiffScopePRPreview
	})
	st.OpenDiffs(tid, "web/b.go") // the same file again
	st.Notify()
	shows("the file again", "web/b.go", "web/a.go")
	if asked := bk.snapshotDiffs(); asked[len(asked)-1].Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("asked for %+v", asked[len(asked)-1])
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}

	bk.mu.Lock()
	bk.diffFiles = []protocol.DiffFile{a}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "web/b.go")
	st.Notify()
	shows("a file that is gone", gone, "web/a.go")
	click("a.go")
	shows("the user's choice", "web/a.go", gone)

	st.OpenDiffs(tid, "/srv/other/a.go")
	st.Notify()
	shows("a file outside the repository", "This file isn’t among this thread’s changes.", gone)
	st.OpenDiffs(tid, "web/../b.go")
	st.Notify()
	shows("a name with .. in it", "This file isn’t among this thread’s changes.", gone)

	// The thread's folder is one of the repository.
	bk.mu.Lock()
	bk.diffTop, bk.diffFolder, bk.diffFiles = "/srv", "web", []protocol.DiffFile{file("b.go"), b}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "/srv/work/b.go")
	st.Notify()
	shows("a file below the top", "web/b.go", gone)

	// The pane mounted anew keeps the user's choice.
	click("b.go")
	tt = mount()
	shows("mounted anew", "b.go", gone)
	if tt.HasText("web/b.go") {
		t.Fatalf("the chat's file is back; texts=%q", tt.Texts())
	}
}

// An older hub doesn't say where the thread's folder is in the repository. A
// file that the chat opened may be another one then, so Revert is only offered
// once the user has chosen it in the list.
func TestDiffFromTheChatRevertsOnlyWhatIsSure(t *testing.T) {
	const tid = "th-revert"
	st := state.NewAppState(nil)
	bk := &diffReviewMockBackend{diffFiles: []protocol.DiffFile{{Path: "a.txt", Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}}}
	st.Backend = bk
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	var tt *ui.Tester
	offered := func() bool {
		for y := float32(60); y < 400; y += 4 {
			tt.MoveTo(ui.Point{X: 700, Y: y})
			tt.Frame()
			if _, ok := tt.AccessNamed("Revert this change"); ok {
				return true
			}
		}
		return false
	}
	open := func(top string) {
		t.Helper()
		bk.mu.Lock()
		bk.diffTop = top
		n := len(bk.diffCalls)
		bk.mu.Unlock()
		st.OpenDiffs(tid, "a.txt")
		if tt == nil {
			tt = ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tab, "side", true)
			}, 1200, 760)
		}
		st.Notify()
		waitUntil(t, tt, "the diff", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("New text") })
		advance(tt)
	}
	open("")
	if offered() {
		t.Error("Revert is offered for a file that may be another one")
	}
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !offered() {
		t.Error("Revert isn't offered for a file of the list")
	}
	open("/w")
	if !offered() {
		t.Error("Revert isn't offered though the hub says which file it is")
	}
}

func advance(tt *ui.Tester) {
	for range 5 {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
}
