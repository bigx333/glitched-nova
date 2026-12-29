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

// openWorkingSidebar opens the app on the sidebar's activity list with one
// working thread.
func openWorkingSidebar(t *testing.T, w, h float32) (*state.AppState, *ui.Tester) {
	t.Helper()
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

// A working thread's row swaps its spinner for quick actions while hovered and
// is rebuilt by every thread update. The spinner that comes back turns on from
// where it would have been: each window, disturbed or not, shows the same
// pixels at the same time.
func TestWorkingRowSpinnerSurvivesHoverAndUpdates(t *testing.T) {
	const w, h = 1440, 900
	open := func() (*state.AppState, *ui.Tester) { return openWorkingSidebar(t, w, h) }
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
	// settled is how many pixels still differ once both windows have repainted.
	// The indicator repaints 24 times a second, so one put back between two
	// repaints is up to a few frames ahead of the other.
	settled := func() int {
		n := differ(crop(still), crop(busy))
		for i := 0; n > 0 && i < 4; i++ {
			still.Frame()
			busy.Frame()
			n = differ(crop(still), crop(busy))
		}
		return n
	}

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
		if n := settled(); n > 0 {
			t.Fatalf("hover %d: %d pixels of the spinner differ from one never hovered", i, n)
		}
	}
	for i := range 10 {
		st.Touch(state.DomainThreads)
		step(50 * time.Millisecond)
		if n := settled(); n > 0 {
			t.Fatalf("update %d: %d pixels of the spinner differ from one never rebuilt", i, n)
		}
	}
}

// The dot of the "Working" header is rebuilt by every thread update too. It
// goes on fading and coming back, as bright at any time as one never rebuilt.
func TestWorkingDotKeepsPulsingAcrossUpdates(t *testing.T) {
	_, still := openWorkingSidebar(t, 1440, 900)
	st, busy := openWorkingSidebar(t, 1440, 900)
	hdr, ok := still.Find("Working")
	if !ok {
		t.Fatalf("no header for the working threads; texts=%q", still.Texts())
	}
	// ink returns how strongly the blue dot, at the header's left end, shows.
	ink := func(tt *ui.Tester) int {
		img, most := tt.Image(), 0
		for y := int(hdr.Y); y < int(hdr.Y+hdr.H); y++ {
			for x := int(hdr.X); x < int(hdr.X)+18; x++ {
				c := img.RGBAAt(x, y)
				most = max(most, int(c.B)-int(c.R))
			}
		}
		return most
	}
	low, high := 255, 0
	for i := range 40 {
		st.Touch(state.DomainThreads)
		still.Advance(50 * time.Millisecond)
		busy.Advance(50 * time.Millisecond)
		want, got := ink(still), ink(busy)
		if d := got - want; d < -2 || d > 2 {
			t.Fatalf("update %d: the dot's strength is %d, want %d as in one never rebuilt", i, got, want)
		}
		low, high = min(low, want), max(high, want)
	}
	if low > high/2 {
		t.Fatalf("the dot's strength stays within %d and %d: it does not pulse", low, high)
	}
}
