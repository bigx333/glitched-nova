package theme

import (
	"bytes"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestWorkingGlowFollowsDraftEdits(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
	draft := ui.NewSignal("restored")
	tt := ui.NewTester(func() {
		card := ui.Box().Style(s.Width(200), s.Height(80))
		WorkingGlow(card, false, 12, s.Color{}, draft.Get)
	}, 200, 80)
	rest := tt.Image().Pix
	tt.Advance(64 * time.Millisecond)
	if tt.FrameRequested() || !bytes.Equal(rest, tt.Image().Pix) {
		t.Fatal("restoring a draft triggered a pulse")
	}

	draft.Set("restored!")
	tt.Advance(64 * time.Millisecond)
	if bytes.Equal(rest, tt.Image().Pix) {
		t.Fatal("first edit did not light the composer")
	}
	tt.Advance(rippleDuration)
	if tt.FrameRequested() || !bytes.Equal(rest, tt.Image().Pix) {
		t.Fatal("composer glow did not settle after the last edit")
	}

	tt.SetReduceMotion(true)
	draft.Set("restored")
	tt.Advance(64 * time.Millisecond)
	if tt.FrameRequested() || !bytes.Equal(rest, tt.Image().Pix) {
		t.Fatal("draft edit animated with reduced motion")
	}
}

// TestWorkingGlowTurnsWithoutRebuildingView guards #87: the running glow must
// animate by repainting, not by rebuilding the whole window every frame.
func TestWorkingGlowTurnsWithoutRebuildingView(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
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

// A constant working flag has nothing to follow: the glow must make no
// Watch or animation for it, and still show while true.
func TestWorkingGlowWithPlainBoolMakesNoStaticWatch(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
	was := gpuAccelerated.Load()
	gpuAccelerated.Store(true)
	t.Cleanup(func() { gpuAccelerated.Store(was) })

	for _, working := range []bool{true, false} {
		tester := ui.NewTester(func() {
			card := ui.Box().Style(s.Width(200), s.Height(80))
			card.Children(func() {
				WorkingGlow(card, working, 12, s.Color{})
			})
		}, 300, 200)
		tester.Advance(500 * time.Millisecond)
		if se := tester.StaticEffects(); len(se) > 0 {
			t.Fatalf("working=%v: static watches %v", working, se)
		}
		if u := tester.Untracked(); len(u) > 0 {
			t.Fatalf("working=%v: untracked reads %v", working, u)
		}
		if tester.FrameRequested() != working {
			t.Fatalf("working=%v: frame requested = %v, want the glow turning only while working", working, !working)
		}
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
