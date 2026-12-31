package chat

import (
	"math"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// An expanded desktop cluster is one tall list row. Scroll into it while
// the request is in flight, then insert steps above the call being read.
func TestEarlierStepsHoldWithinCluster(t *testing.T) {
	st := state.NewAppState(nil)
	p := &Place{Thread: "t", Keys: func() []string { return []string{"cluster"} }}
	var button ui.Element
	var list *ui.ListElement[string, string]
	more := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		list = ui.List(p.Keys, func(k string) string { return k }, func(k string, _ ui.ListRow) {
			p.Row(k, func() {
				button = ui.Button("Earlier")
				ui.Show(more.Get, func() { ui.Box().Style(style.Height(240)) })
				ui.Box().Style(style.Height(280))
				ui.Text("Reading here")
				ui.Box().Style(style.Height(800))
			})
		}).FollowEnd()
		list.Style(style.Height(400), style.Width(style.Fill))
		WatchPlace(st, p, list)
	}, 500, 400)
	defer tt.Close()
	tt.Frame()
	list.ScrollTo(0, style.Start)
	tt.Frame()
	list.ScrollBy(180)
	tt.Frame()
	tt.Frame()
	before, ok := tt.Find("Reading here")
	if !ok || before.Y < 0 || before.Y > 300 || button.LayoutBounds().Y >= 0 {
		t.Fatalf("initial position: %+v, button %+v", before, button.LayoutBounds())
	}
	p.HoldInsertion("cluster", button)
	more.Set(true)
	tt.Frame()
	tt.Frame()
	if after, ok := tt.Find("Reading here"); !ok || math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Fatalf("call moved from %v to %v", before.Y, after.Y)
	}
}
