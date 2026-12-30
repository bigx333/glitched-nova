package panes

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestDiffCommentBoxAddToChat(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "t-quote"
	m := NewManager()
	defer m.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := m.SetDiffPatch(tid, tab.ID, quotePatch); err != nil {
		t.Fatalf("SetDiffPatch: %v", err)
	}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		m.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
	t.Cleanup(tt.Close)

	// Across hunks: the heading lists each hunk's lines and the quote splits.
	m.StartDiffComment(tid, tab.ID, "a.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 2, End: 5})
	tt.Frame()
	if !tt.HasText("Comment on a.go:102-103, 201-202") {
		t.Fatalf("missing cross-hunk heading; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add to chat"); err != nil {
		t.Fatalf("click Add to chat: %v", err)
	}
	tt.Frame()
	quotes := st.TakeChatQuotes(tid)
	if len(quotes) != 1 || !strings.HasPrefix(quotes[0].Text, "a.go:L102-L103\n") || !strings.Contains(quotes[0].Text, "\n\na.go:L201-L202\n") {
		t.Fatalf("quotes = %+v", quotes)
	}
	if tt.HasText("Comment on a.go:102-103, 201-202") {
		t.Fatal("empty comment box should close after Add to chat")
	}

}

func TestDiffHeaderCommentOnDeletedFileQuotesOldSide(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "t-deleted"
	m := NewManager()
	defer m.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	if err := m.SetDiffPatch(tid, tab.ID, deletedFilePatch); err != nil {
		t.Fatalf("SetDiffPatch: %v", err)
	}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		m.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
	t.Cleanup(tt.Close)
	tt.Frame()

	if err := tt.Click("Comment"); err != nil {
		t.Fatalf("click Comment: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Comment on gone.go:1") {
		t.Fatalf("comment box not open on the old side; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add to chat"); err != nil {
		t.Fatalf("click Add to chat: %v", err)
	}
	if got := st.TakeChatQuotes(tid); len(got) != 1 || got[0].Text != "gone.go:L1\n```\npackage gone\n```" {
		t.Fatalf("quotes = %+v", got)
	}
}

// The two loads of one file: in the second the hunk that is commented on has
// another one before it, and the view's lines move.
const (
	movedBefore = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -100,3 +100,4 @@\n line 100\n+line 101\n line 102\n line 103\n"
	movedAfter  = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n one\n+two\n three\n@@ -100,3 +101,4 @@\n line 100\n+line 101\n line 102\n line 103\n"
)

// Comments keep the file's lines when the diff is loaded again with others
// around them (259).
func TestDiffCommentsKeepTheirLines(t *testing.T) {
	m := NewManager()
	defer m.Close()
	if err := m.SetDiffPatch("t", "d", movedBefore); err != nil {
		t.Fatal(err)
	}
	ds := m.diffsStateFor(paneKey("t", "d"))
	on := editor.DiffLineRange{Side: editor.DiffNew, Start: 2, End: 2} // "line 102", line 102
	lines := ds.fileRanges("a.go", on)
	ds.queuedComments = []diffCommentItem{{ID: "q", Path: "a.go", Side: editor.DiffNew, StartLine: 2, EndLine: 2, FileLines: lines, Body: "Why?"}}
	m.StartDiffComment("t", "d", "a.go", on)
	if err := m.SetDiffPatch("t", "d", movedAfter); err != nil {
		t.Fatal(err)
	}
	ds.syncAnnotations("a.go")
	for _, a := range ds.fileDiffs["a.go"].Annotations {
		// Line 102 of the file is the fifth of the view now: 1 2 3 101 102.
		if a.Line != 4 {
			t.Errorf("%v shows below line %d of the view", a.Key, a.Line)
		}
	}
	if got := diffSelectionQuote("a.go", ds.commentSpans); !strings.HasPrefix(got, "a.go:L102\n") || !strings.Contains(got, "line 102") {
		t.Errorf("the draft is about %q", got)
	}
	// Where the new diff doesn't have them, the comment is at the top.
	if err := m.SetDiffPatch("t", "d", strings.ReplaceAll(movedBefore, "100,", "500,")); err != nil {
		t.Fatal(err)
	}
	if got := ds.anchorOf(ds.queuedComments[0]); got != 0 {
		t.Errorf("a comment without its lines shows at %d", got)
	}
}

// In a narrow pane a comment has room to be written and finished, and its
// field takes the keyboard by itself (297).
func TestDiffCommentHasRoomInANarrowPane(t *testing.T) {
	for _, width := range []float32{460, 600, 1200} {
		st := state.NewAppState(nil)
		m := NewManager()
		tab := state.PaneTab{ID: "d", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
		if err := m.SetDiffPatch("t", tab.ID, movedBefore); err != nil {
			t.Fatal(err)
		}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			m.RenderPane(st, "t", tab, "side", true)
		}, width, 760)
		t.Cleanup(tt.Close)
		tt.Frame()
		m.StartDiffComment("t", tab.ID, "a.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 0, End: 0})
		for range 4 {
			tt.Frame()
		}
		if !tt.Focused("Review comment") {
			t.Errorf("%v wide: the field doesn't have the keyboard", width)
		}
		for _, name := range []string{"Review comment", "Queue", "Send", "Cancel"} {
			a, ok := tt.AccessNamed(name)
			if !ok || a.Bounds.X+a.Bounds.W > width || a.Bounds.W < 20 {
				t.Errorf("%v wide: %s is at %+v, %v", width, name, a.Bounds, ok)
			}
		}
		tt.Type("Why?")
		if err := tt.Click("Queue"); err != nil {
			t.Errorf("%v wide: %v", width, err)
		}
		if n := len(m.diffsStateFor(paneKey("t", tab.ID)).queuedComments); n != 1 {
			t.Errorf("%v wide: %d comments queued", width, n)
		}
		m.Close()
	}
}
