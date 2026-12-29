package shell_test

import (
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// A working thread's row swaps its spinner for quick actions while hovered and
// is rebuilt by every thread update. The spinner that comes back turns on from
// where it would have been: each window, disturbed or not, shows the same
// pixels at the same time.
func TestWorkingRowSpinnerSurvivesHoverAndUpdates(t *testing.T) {
	const w, h = 1440, 900
	open := func() (*state.AppState, *ui.Tester) {
		st := state.NewAppState(nil)
		st.Sound.SetMuted(true)
		st.Sidebar.Mode = state.SidebarModeActivity
		st.Threads = []protocol.Thread{{
			ID: "th-busy", Kind: protocol.ThreadKindThread, Title: "Busy thread",
			Status: protocol.ThreadStatusWorking, UpdatedAt: time.Unix(1_000_000, 0),
		}}
		tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, w, h)
		t.Cleanup(tt.Close)
		tt.Advance(time.Second)
		return st, tt
	}
	_, still := open()
	st, busy := open()

	row, ok := still.Find("Busy thread")
	if !ok {
		t.Fatalf("no row for the working thread; texts=%q", still.Texts())
	}
	// The row's right end, where the spinner is.
	mark := image.Rect(int(row.X+row.W), int(row.Y), int(row.X+row.W)+24, int(row.Y+row.H))
	crop := func(tt *ui.Tester) *image.RGBA { return tt.Image().SubImage(mark).(*image.RGBA) }
	differ := func(a, b *image.RGBA) int {
		n := 0
		for y := mark.Min.Y; y < mark.Max.Y; y++ {
			for x := mark.Min.X; x < mark.Max.X; x++ {
				p, q := a.RGBAAt(x, y), b.RGBAAt(x, y)
				if math.Abs(float64(p.R)-float64(q.R))+math.Abs(float64(p.G)-float64(q.G))+math.Abs(float64(p.B)-float64(q.B)) > 24 {
					n++
				}
			}
		}
		return n
	}
	step := func(d time.Duration) { still.Advance(d); busy.Advance(d) }

	before := crop(still)
	step(200 * time.Millisecond)
	if differ(before, crop(still)) == 0 {
		t.Fatal("the spinner is not in the part of the row compared, or does not turn")
	}

	at := ui.Point{X: row.X + 20, Y: row.Y + row.H/2}
	off := ui.Point{X: w / 2, Y: h - 5}
	for i := range 6 {
		busy.MoveTo(at)
		still.MoveTo(off)
		step(150 * time.Millisecond)
		if differ(crop(still), crop(busy)) == 0 {
			t.Fatal("hovering the row did not swap its spinner for the quick actions")
		}
		busy.MoveTo(off)
		still.MoveTo(off)
		step(300 * time.Millisecond)
		if n := differ(crop(still), crop(busy)); n > 0 {
			t.Fatalf("hover %d: %d pixels of the spinner differ from one never hovered", i, n)
		}
	}
	for i := range 10 {
		st.Touch(state.DomainThreads)
		step(50 * time.Millisecond)
		if n := differ(crop(still), crop(busy)); n > 0 {
			t.Fatalf("update %d: %d pixels of the spinner differ from one never rebuilt", i, n)
		}
	}
}
