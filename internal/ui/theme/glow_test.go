package theme

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestWorkingGlowTurnsWithoutRebuildingView guards #87: the running glow must
// animate by repainting, not by rebuilding the whole window every frame.
func TestWorkingGlowTurnsWithoutRebuildingView(t *testing.T) {
	was := gpuAccelerated.Load()
	gpuAccelerated.Store(true)
	t.Cleanup(func() { gpuAccelerated.Store(was) })

	builds := 0
	tester := ui.NewTester(func() {
		builds++
		card := ui.Box().Style(s.Width(200), s.Height(80))
		card.Children(func() {
			WorkingGlow(card, true, 12, s.Color{})
		})
	}, 300, 200)

	tester.Advance(time.Second) // let the fade-in finish
	before := builds
	tester.Advance(500 * time.Millisecond)

	if !tester.FrameRequested() {
		t.Fatal("working glow stopped asking for frames; it should keep turning")
	}
	if got := builds - before; got != 0 {
		t.Fatalf("view rebuilt %d times in 500ms while only the glow turned; want 0", got)
	}
}

func TestRoundedRectPathInsetsAndClampsRadius(t *testing.T) {
	b := roundedRectPath(ui.Rect{X: 10, Y: 20, W: 100, H: 40}, 50, 2).Bounds()
	if b.X != 12 || b.Y != 22 || b.W != 96 || b.H != 36 {
		t.Fatalf("bounds = %+v, want inset by 2 on every side", b)
	}
	for _, r := range []ui.Rect{{}, {X: 5, Y: 5, W: 2, H: 20}, {X: 5, Y: 5, W: 20, H: 4}} {
		if db := roundedRectPath(r, 10, 2).Bounds(); db != (ui.Rect{}) {
			t.Fatalf("degenerate rect %+v bounds = %+v, want zero rect", r, db)
		}
	}
}
