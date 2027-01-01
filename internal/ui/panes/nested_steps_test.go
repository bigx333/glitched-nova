package panes_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/chat/stepstest"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A nested chat loads the steps it lacks as the reader scrolls up to them. The
// steps in view stay there, and a failed load can be tried again.
func TestNestedEarlierSteps(t *testing.T) {
	const tid = "task-1"
	hub := stepstest.New(tid, 1, 400)
	st := state.NewAppState(hub)
	hub.Open(st, tid)
	hub.Fail = true
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "parent", state.PaneTab{ID: "tab", Kind: state.PaneTask, Title: "Task", ResourceID: tid}, "side", true)
	}, 600, 700)
	defer tt.Close()
	hub.Settle(t, tt, 50, 700, "Question", "Answer", "Step")
	if len(hub.Reads) != 0 || !tt.HasText("Question 0.") || !tt.HasText("272 earlier steps") {
		t.Fatalf("%d reads on opening: %q", len(hub.Reads), tt.Texts())
	}
	for range 30 {
		if tt.Scroll(ui.Point{X: 300, Y: 300}, 0, 10); len(hub.Reads) == 0 {
			tt.Frame()
		}
	}
	tt.Frame()
	if len(hub.Reads) != 1 || !tt.HasText("Earlier steps couldn't be loaded.") {
		t.Fatalf("%d reads: %q", len(hub.Reads), tt.Texts())
	}
	tt.Scroll(ui.Point{X: 300, Y: 300}, 0, -3000)
	tt.Frame()
	hub.Fail = false
	if err := tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	hub.Settle(t, tt, 100, 600, "Step")
	for range 60 {
		if len(st.EarlierSteps[tid]) == 0 {
			break
		}
		tt.Scroll(ui.Point{X: 300, Y: 300}, 0, -500)
		tt.Frame()
		hub.Settle(t, tt, 100, 600, "Step")
	}
	if len(st.EarlierSteps[tid]) != 0 || len(st.TurnItemsFor(tid)) != 400 {
		t.Fatalf("gaps %+v after %d reads: %q", st.EarlierSteps[tid], len(hub.Reads), tt.Texts())
	}
}
