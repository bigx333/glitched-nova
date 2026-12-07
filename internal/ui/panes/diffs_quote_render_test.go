package panes

import (
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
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
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		m.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)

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
	if len(quotes) != 1 || !strings.HasPrefix(quotes[0], "a.go:L102-L103\n") || !strings.Contains(quotes[0], "\n\na.go:L201-L202\n") {
		t.Fatalf("quotes = %q", quotes)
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
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		m.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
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
	if got := st.TakeChatQuotes(tid); len(got) != 1 || got[0] != "gone.go:L1\n```\npackage gone\n```" {
		t.Fatalf("quotes = %q", got)
	}
}
