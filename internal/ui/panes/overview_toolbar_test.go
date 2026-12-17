package panes_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// At the default 71/29 split of a 900px window beside a 330px sidebar,
// Overview gets about 160 DIPs. Its toolbar must clip and overlap no
// button there, and every pane it opens stays one menu away.
func TestOverviewToolbarFitsNarrowPane(t *testing.T) {
	actions := []string{"Files", "Diffs", "Shell", "Preview", "Setup"}
	for _, width := range []float32{60, 90, 140, 160, 165, 420} {
		st := state.NewAppState(nil)
		tid := "th-ov-narrow"
		st.Projects = []protocol.Project{{ID: "p1", Name: "glitched-nova"}}
		st.Threads = []protocol.Thread{{ID: tid, ProjectID: "p1", Title: "Narrow", Status: protocol.ThreadStatusIdle}}
		mgr := panes.NewManager()
		tab := state.PaneTab{ID: "tab-ov", Kind: state.PaneOverview, Title: "Overview", Closable: true}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			mgr.RenderPane(st, tid, tab, "side", true)
		}, width, 600)
		tt.Frame()

		var shown []ui.Rect
		var hidden []string
		for _, name := range append(actions, "More panes") {
			r, ok := tt.Find(name)
			if !ok {
				if name != "More panes" {
					hidden = append(hidden, name)
				}
				continue
			}
			if r.Y > 40 {
				continue // a body control of the same name, below the toolbar
			}
			if r.X < 0 || r.X+r.W > width+0.5 {
				t.Fatalf("width %v: %q clipped at %+v", width, name, r)
			}
			for _, o := range shown {
				if r.X < o.X+o.W && o.X < r.X+r.W {
					t.Fatalf("width %v: %q at %+v overlaps %+v", width, name, r, o)
				}
			}
			shown = append(shown, r)
		}
		if width >= 400 {
			if len(hidden) != 0 {
				t.Fatalf("width %v: %v left the toolbar at a normal width", width, hidden)
			}
			mgr.Close()
			continue
		}
		if len(hidden) == 0 {
			t.Fatalf("width %v: all five actions inline, expected overflow", width)
		}
		if err := tt.Click("More panes"); err != nil {
			t.Fatalf("width %v: open More panes: %v", width, err)
		}
		for _, name := range hidden {
			if !tt.HasText(name) {
				t.Fatalf("width %v: %q neither inline nor in More panes; texts=%q", width, name, tt.Texts())
			}
		}
		if err := tt.Click("Setup"); err != nil {
			t.Fatalf("width %v: choose Setup: %v", width, err)
		}
		if leaf := st.LayoutForThread(tid).Root.FindLeafByActiveKind(state.PaneSetup); leaf == nil {
			t.Fatalf("width %v: Setup from More panes opened no Setup tab", width)
		}
		mgr.Close()
	}
}
