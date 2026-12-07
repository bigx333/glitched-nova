package theme_test

import (
	"image"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

func chargedButtonTester(clicks *int, opts ...ui.TesterOptions) *ui.Tester {
	view := func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ui.Box().Style(s.Padding(40)).Children(func() {
			theme.Button("interrupt", theme.ButtonSpec{
				Variant: theme.ButtonDangerCharged,
				Size:    theme.SizeCompact,
				Icon:    "bolt",
				Label:   "Interrupt now",
			}).OnClick(func() {
				*clicks++
			})
		})
	}
	if len(opts) > 0 {
		return ui.NewTesterWith(view, 320, 140, opts[0])
	}
	return ui.NewTester(view, 320, 140)
}

// redPixels counts strongly red pixels in r (device pixels).
func redPixels(img *image.RGBA, r image.Rectangle) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if int(c.R) > int(c.G)+60 && int(c.R) > int(c.B)+60 {
				n++
			}
		}
	}
	return n
}

// The charged danger button animates its hover and press, then stops asking
// for frames once each settles, so a hovered or held button costs no idle
// repaint (#150).
func TestDangerChargedSettlesAndStopsFrames(t *testing.T) {
	for _, dark := range []bool{true, false} {
		clicks := 0
		tt := chargedButtonTester(&clicks, ui.TesterOptions{Dark: dark})
		tt.Advance(time.Second)
		if tt.FrameRequested() {
			t.Fatalf("dark=%v: idle button asks for frames", dark)
		}
		r, ok := tt.Find("Interrupt now")
		if !ok {
			t.Fatal("no Interrupt now button")
		}
		area := image.Rect(0, 0, 320, 140)
		idleRed := redPixels(tt.Image(), area)
		center := r.Center()

		tt.MoveTo(center)
		tt.Advance(16 * time.Millisecond)
		if !tt.FrameRequested() {
			t.Fatalf("dark=%v: hover charge is not animating", dark)
		}
		tt.Advance(time.Second)
		if tt.FrameRequested() {
			t.Fatalf("dark=%v: hovered button still asks for frames after the charge settled", dark)
		}
		if hot := redPixels(tt.Image(), area); hot <= idleRed {
			t.Fatalf("dark=%v: hovered button not red: %d red pixels, idle %d", dark, hot, idleRed)
		}

		tt.Press(center, 0)
		tt.Advance(16 * time.Millisecond)
		if !tt.FrameRequested() {
			t.Fatalf("dark=%v: press strike is not animating", dark)
		}
		tt.Advance(time.Second)
		if tt.FrameRequested() {
			t.Fatalf("dark=%v: held button still asks for frames after the strike settled", dark)
		}
		tt.Release(center)
		tt.Advance(time.Second)
		if clicks != 1 {
			t.Fatalf("dark=%v: clicks = %d, want 1", dark, clicks)
		}
		if tt.FrameRequested() {
			t.Fatalf("dark=%v: button still asks for frames after release", dark)
		}
	}
}

// Leaving the button mid-charge stops asking for frames once the button
// settles back to rest.
func TestDangerChargedSettlesWhenPointerLeavesMidCharge(t *testing.T) {
	clicks := 0
	tt := chargedButtonTester(&clicks)
	tt.Advance(time.Second)
	r, _ := tt.Find("Interrupt now")
	tt.MoveTo(r.Center())
	tt.Advance(40 * time.Millisecond)
	if !tt.FrameRequested() {
		t.Fatal("hover charge is not animating")
	}
	tt.MoveTo(ui.Point{X: 300, Y: 130})
	tt.Advance(time.Second)
	if tt.FrameRequested() {
		t.Fatal("button still asks for frames after the charge faded out")
	}
}

// Under reduced motion the press strike does not run: holding the button
// asks for no frames beyond the color fade.
func TestDangerChargedReduceMotionSkipsStrike(t *testing.T) {
	clicks := 0
	tt := chargedButtonTester(&clicks, ui.TesterOptions{ReduceMotion: true})
	tt.Advance(time.Second)
	r, _ := tt.Find("Interrupt now")
	center := r.Center()
	tt.MoveTo(center)
	tt.Advance(time.Second)
	tt.Press(center, 0)
	tt.Advance(theme.MotionFast + 20*time.Millisecond) // past the press color fade, short of a strike
	if tt.FrameRequested() {
		t.Fatal("reduced motion: held button still asks for frames")
	}
}

func TestDangerChargedHoverSettlesWithinSingleFade(t *testing.T) {
	clicks := 0
	tt := chargedButtonTester(&clicks, ui.TesterOptions{Dark: true})
	tt.Advance(time.Second)
	r, _ := tt.Find("Interrupt now")
	tt.MoveTo(r.Center())
	tt.Advance(theme.MotionFast + 40*time.Millisecond)
	if tt.FrameRequested() {
		t.Fatal("hover did not settle within single MotionFast pass (double-animation reset)")
	}
}
