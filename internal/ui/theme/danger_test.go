package theme_test

import (
	"image"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

func chargedButtonTester(clicks *int) *ui.Tester {
	return ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		ui.Box().Style(s.Padding(40)).Children(func() {
			if theme.Button("interrupt", theme.ButtonSpec{
				Variant: theme.ButtonDangerCharged,
				Size:    theme.SizeCompact,
				Icon:    "bolt",
				Label:   "Interrupt now",
			}).Clicked() {
				*clicks++
			}
		})
	}, 320, 140)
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
		tt := chargedButtonTester(&clicks)
		tt.SetDark(dark)
		tt.Advance(time.Second)
		if tt.FramePending() {
			t.Fatalf("dark=%v: idle button asks for frames", dark)
		}
		r, ok := tt.Find("Interrupt now")
		if !ok {
			t.Fatal("no Interrupt now button")
		}
		area := image.Rect(0, 0, 320, 140)
		idleRed := redPixels(tt.Image(), area)

		tt.Move(r.X+r.W/2, r.Y+r.H/2)
		tt.Advance(16 * time.Millisecond)
		if !tt.FramePending() {
			t.Fatalf("dark=%v: hover charge is not animating", dark)
		}
		tt.Advance(time.Second)
		if tt.FramePending() {
			t.Fatalf("dark=%v: hovered button still asks for frames after the charge settled", dark)
		}
		if hot := redPixels(tt.Image(), area); hot <= idleRed {
			t.Fatalf("dark=%v: hovered button not red: %d red pixels, idle %d", dark, hot, idleRed)
		}

		tt.Press(r.X+r.W/2, r.Y+r.H/2)
		tt.Advance(16 * time.Millisecond)
		if !tt.FramePending() {
			t.Fatalf("dark=%v: press strike is not animating", dark)
		}
		tt.Advance(time.Second)
		if tt.FramePending() {
			t.Fatalf("dark=%v: held button still asks for frames after the strike settled", dark)
		}
		tt.Release(r.X+r.W/2, r.Y+r.H/2)
		tt.Advance(time.Second)
		if clicks != 1 {
			t.Fatalf("dark=%v: clicks = %d, want 1", dark, clicks)
		}
		if tt.FramePending() {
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
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(40 * time.Millisecond)
	if !tt.FramePending() {
		t.Fatal("hover charge is not animating")
	}
	tt.Move(300, 130)
	tt.Advance(time.Second)
	if tt.FramePending() {
		t.Fatal("button still asks for frames after the charge faded out")
	}
}

// Under reduced motion the press strike does not run: holding the button
// asks for no frames beyond the color fade.
func TestDangerChargedReduceMotionSkipsStrike(t *testing.T) {
	clicks := 0
	tt := chargedButtonTester(&clicks)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Advance(time.Second)
	r, _ := tt.Find("Interrupt now")
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(time.Second)
	tt.Press(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(theme.MotionFast + 20*time.Millisecond) // past the press color fade, short of a strike
	if tt.FramePending() {
		t.Fatal("reduced motion: held button still asks for frames")
	}
}

func TestDangerChargedHoverSettlesWithinSingleFade(t *testing.T) {
	clicks := 0
	tt := chargedButtonTester(&clicks)
	tt.SetDark(true)
	tt.Advance(time.Second)
	r, _ := tt.Find("Interrupt now")
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(theme.MotionFast + 40*time.Millisecond)
	if tt.FramePending() {
		t.Fatal("hover did not settle within single MotionFast pass (double-animation reset)")
	}
}
