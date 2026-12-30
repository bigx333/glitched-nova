package theme

import (
	"bytes"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestNotchedContourStepsAroundItsCorner(t *testing.T) {
	r := ui.Rect{X: 10, Y: 20, W: 300, H: 120}
	outline := NotchedContour(14, Notch{Width: 45, Height: 45, Radius: 23})
	for _, in := range []float32{-2, -0.5, 0, 0.5} {
		path := outline(r, in)
		if b := path.Bounds(); b != (ui.Rect{X: r.X + in, Y: r.Y + in, W: r.W - 2*in, H: r.H - 2*in}) {
			t.Fatalf("inset %v: bounds %+v", in, b)
		}
		for _, p := range []struct {
			name   string
			x, y   float32
			inside bool
		}{
			{"center", r.X + r.W/2, r.Y + r.H/2, true},
			{"above the notch", r.X + r.W - 4, r.Y + r.H - 60, true},
			{"left of the notch", r.X + r.W - 60, r.Y + r.H - 4, true},
			{"just inside the notch's edge", r.X + r.W - 45 - in - 0.5, r.Y + r.H - 17, true},
			{"just outside the notch's edge", r.X + r.W - 45 - in + 0.5, r.Y + r.H - 17, false},
			{"the notch's center", r.X + r.W - 22, r.Y + r.H - 22, false},
			{"the box's corner", r.X + r.W - 1, r.Y + r.H - 1, false},
		} {
			if got := path.Contains(p.x, p.y); got != p.inside {
				t.Errorf("inset %v: %s inside = %v, want %v", in, p.name, got, p.inside)
			}
		}
	}
}

func TestNotchedContourStaysWholeWhenTooSmall(t *testing.T) {
	outline := NotchedContour(14, Notch{Width: 45, Height: 45, Radius: 23})
	for _, r := range []ui.Rect{{W: 60, H: 200}, {W: 200, H: 60}} {
		if !outline(r, 0).Contains(r.W-20, r.H-20) {
			t.Errorf("%+v has a notch it has no room for", r)
		}
	}
	if b := outline(ui.Rect{}, 0.5).Bounds(); b != (ui.Rect{}) {
		t.Errorf("empty box outlines %+v", b)
	}
}

// The edge stays lit without a run. Its light travels only while it is told
// to, and otherwise holds its place without asking for frames.
func TestContourEdgeMovesOnlyWhenTold(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
	moving, focus := ui.NewSignal(false), ui.NewSignal(float32(0))
	outline := NotchedContour(14, Notch{Width: 45, Height: 45, Radius: 23})
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(280), s.Height(120)).Children(func() {
			ContourEdge(false, outline, SpectralEdge{Moving: moving.Get, Focus: focus.Get}, s.Hex("#8b7cf6"))
		})
	}, 300, 140)
	shot := func() []byte { return bytes.Clone(tt.Image().Pix) }
	step := func() []byte {
		for range 10 {
			tt.Advance(50 * time.Millisecond)
		}
		return shot()
	}

	rest := shot()
	lit := 0
	for i := 0; i < len(rest); i += 4 {
		if r, g, b := int(rest[i]), int(rest[i+1]), int(rest[i+2]); max(r, g, b)-min(r, g, b) > 40 {
			lit++
		}
	}
	if lit < 200 {
		t.Fatalf("only %d colored pixels on the edge at rest", lit)
	}
	if tt.FrameRequested() || tt.Timers() > 0 || !bytes.Equal(rest, step()) {
		t.Fatal("the edge moves at rest")
	}

	moving.Set(true)
	tt.Frame()
	a, b := step(), step()
	if bytes.Equal(rest, a) || bytes.Equal(a, b) {
		t.Fatal("the edge holds still while told to move")
	}

	// Stopped, it stays where it was, rather than jump back.
	moving.Set(false)
	tt.Frame()
	held := shot()
	if bytes.Equal(held, rest) {
		t.Fatal("the edge jumped back as it stopped")
	}
	if !bytes.Equal(held, step()) {
		t.Fatal("the edge moves on after it stopped")
	}

	focus.Set(1)
	tt.Frame()
	if bytes.Equal(held, shot()) {
		t.Fatal("focus doesn't thicken the edge")
	}

	moving.Set(true)
	tt.SetReduceMotion(true)
	tt.Frame()
	still := shot()
	if !bytes.Equal(still, step()) {
		t.Fatal("the edge moves with reduced motion")
	}
}
