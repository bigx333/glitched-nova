package panes_test

import (
	"testing"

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

	panes.OpenDiffFromChat(st, tid, "/srv/work/web/b.go")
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
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
	shows := func(desc, text, not string) {
		t.Helper()
		defer func() {
			if t.Failed() {
				t.Logf("%s: texts=%q toasts=%+v asked=%+v", desc, tt.Texts(), st.Toasts, bk.snapshotDiffs())
			}
		}()
		waitUntil(t, tt, desc, func() bool { return tt.HasText(text) })
		if tt.HasText(not) {
			t.Fatalf("%s: shows %q; texts=%q", desc, not, tt.Texts())
		}
	}
	const gone = "This file isn't changed any more"
	shows("the file", "new in web/b.go", "new in web/a.go")

	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("a.go")
	shows("another file", "new in web/a.go", "new in web/b.go")
	click("Uncommitted")
	tt.Frame()
	click("PR Preview")
	waitUntil(t, tt, "the other scope", func() bool {
		asked := bk.snapshotDiffs()
		return asked[len(asked)-1].Scope == protocol.DiffScopePRPreview
	})
	panes.OpenDiffFromChat(st, tid, "web/b.go") // the same file again
	st.Notify()
	shows("the file again", "new in web/b.go", "new in web/a.go")
	if asked := bk.snapshotDiffs(); asked[len(asked)-1].Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("asked for %+v", asked[len(asked)-1])
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}

	bk.mu.Lock()
	bk.diffFiles = []protocol.DiffFile{a}
	bk.mu.Unlock()
	panes.OpenDiffFromChat(st, tid, "web/b.go")
	st.Notify()
	shows("a file that is gone", gone, "new in web/a.go")
	click("a.go")
	shows("the user's choice", "new in web/a.go", gone)

	panes.OpenDiffFromChat(st, tid, "/srv/other/a.go")
	if n := len(st.Toasts); n != 1 {
		t.Fatalf("%d notices for a file outside the thread's folder", n)
	}
}
