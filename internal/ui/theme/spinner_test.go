package theme

import (
	"bytes"
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/loading"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	spinnerBox   = 40
	spinnerFrame = 16 * time.Millisecond // a Tester's frame
)

var spinnerInk = s.RGB(255, 0, 0)

// spinnerHeading returns the direction, in degrees, of the middle of the red
// arc drawn in the first spinnerBox pixels of the window.
func spinnerHeading(t *testing.T, tt *ui.Tester) float64 {
	t.Helper()
	img := tt.Image()
	var x, y, ink float64
	for py := range spinnerBox {
		for px := range spinnerBox {
			c := img.RGBAAt(px, py)
			w := math.Max(0, float64(c.R)-float64(c.G))
			ink += w
			x += w * (float64(px) + 0.5 - spinnerBox/2)
			y += w * (float64(py) + 0.5 - spinnerBox/2)
		}
	}
	if ink == 0 {
		t.Fatal("no spinner drawn")
	}
	return math.Atan2(y, x) * 180 / math.Pi
}

// checkSpins steps the window frame by frame, running each before every one,
// and fails unless the spinner turns by the same angle in all of them.
func checkSpins(t *testing.T, tt *ui.Tester, frames int, each func(i int)) {
	t.Helper()
	at, was := tt.Now(), spinnerHeading(t, tt)
	for i := range frames {
		if each != nil {
			each(i)
		}
		if !tt.FrameRequested() {
			t.Fatalf("frame %d: the spinner asks for no next frame", i)
		}
		tt.Frame()
		now, is := tt.Now(), spinnerHeading(t, tt)
		want := float64(now.Sub(at)) / float64(800*time.Millisecond) * 360
		got := math.Mod(is-was+720, 360)
		if off := math.Abs(math.Mod(got-want+540, 360) - 180); off > 3 {
			t.Fatalf("frame %d: turned %.1f° in %v, want %.1f°", i, got, now.Sub(at), want)
		}
		at, was = now, is
	}
}

func spinnerTester(t *testing.T, view func()) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(view, 120, spinnerBox)
	t.Cleanup(tt.Close)
	return tt
}

// A spinner left alone turns at one speed for over ten seconds: it neither
// stops asking for frames nor lingers at the end of each turn.
func TestSpinnerTurnsWithoutPausing(t *testing.T) {
	tt := spinnerTester(t, func() { Spinner(spinnerBox, spinnerInk) })
	checkSpins(t, tt, int(10*time.Second/spinnerFrame)+1, nil)
}

// A parent rebuilt every few frames, as a row is while its thread streams,
// mounts a new spinner each time, which goes on where the last one was.
func TestSpinnerKeepsTurningAcrossRebuilds(t *testing.T) {
	builds := 0
	rev := ui.NewSignal(0)
	tt := spinnerTester(t, func() {
		ui.Dynamic(func() {
			_ = rev.Get()
			builds++
			Spinner(spinnerBox, spinnerInk)
		})
	})
	checkSpins(t, tt, 120, func(i int) {
		if i%4 == 0 {
			rev.Set(i + 1)
		}
	})
	if builds < 30 {
		t.Fatalf("the parent was built %d times, want one every 4 frames", builds)
	}
}

// Hovering a spinner's button on and off, which rebuilds what is in it, does
// not move the spinner.
func TestSpinnerKeepsTurningAcrossHover(t *testing.T) {
	enters := 0
	tt := spinnerTester(t, func() {
		hovered := ui.NewSignal(false)
		btn := ui.ButtonBase().Key("btn").Label("Busy").Style(s.Width(80), s.Height(spinnerBox), s.Padding(0), s.BorderWidth(0), s.Justify(s.Start), HoverFade, s.Hover(s.Background(s.RGB(0, 0, 60))))
		btn.OnHover(func(in bool) {
			if in {
				enters++
			}
			hovered.Set(in)
		})
		btn.Children(func() {
			ui.Dynamic(func() {
				_ = hovered.Get()
				Spinner(spinnerBox, spinnerInk)
			})
		})
	})
	checkSpins(t, tt, 120, func(i int) {
		switch i % 14 {
		case 3:
			tt.MoveTo(ui.Point{X: 20, Y: 20})
		case 10:
			tt.MoveTo(ui.Point{X: 110, Y: 20})
		}
	})
	if enters < 8 {
		t.Fatalf("the button was entered %d times, want every 14 frames", enters)
	}
}

// Asked for less motion, the spinner rests in plugins/loading's pose and asks
// for no frame; asked no more, it turns again. Unmounted, it asks for none.
func TestSpinnerRests(t *testing.T) {
	shown := ui.NewSignal(true)
	tt := spinnerTester(t, func() {
		ui.Show(shown.Get, func() { Spinner(spinnerBox, spinnerInk) })
	})
	arc := spinnerTester(t, func() { loading.Arc(loading.Options{Size: spinnerBox, Color: spinnerInk}) })
	for _, w := range []*ui.Tester{tt, arc} {
		w.SetReduceMotion(true)
		w.Advance(100 * time.Millisecond)
	}
	rest := tt.Image()
	if d := maxPixelDiff(rest, arc.Image()); d > 8 {
		t.Errorf("at rest, a pixel is %d off plugins/loading's arc", d)
	}
	if tt.FrameRequested() {
		t.Error("asked for less motion, the spinner asks for frames")
	}
	tt.Advance(300 * time.Millisecond)
	if !bytes.Equal(rest.Pix, tt.Image().Pix) {
		t.Error("asked for less motion, the spinner moved")
	}

	tt.SetReduceMotion(false)
	tt.Frame()
	checkSpins(t, tt, 20, nil)

	shown.Set(false)
	tt.Advance(100 * time.Millisecond)
	if tt.FrameRequested() {
		t.Error("with no spinner left, the window still asks for frames")
	}
}

// Asked for less motion, a PulseDot is a Dot and asks for no frame; asked no
// more, it fades.
func TestPulseDotRests(t *testing.T) {
	tt := spinnerTester(t, func() { PulseDot(spinnerInk) })
	dot := spinnerTester(t, func() { Dot(spinnerInk) })
	tt.SetReduceMotion(true)
	for range 5 {
		tt.Advance(300 * time.Millisecond)
		if d := maxPixelDiff(tt.Image(), dot.Image()); d > 2 {
			t.Fatalf("at rest, a pixel is %d off a Dot", d)
		}
	}
	if tt.FrameRequested() {
		t.Error("asked for less motion, the dot asks for frames")
	}

	tt.SetReduceMotion(false)
	most := 0
	for range 120 {
		tt.Frame()
		most = max(most, maxPixelDiff(tt.Image(), dot.Image()))
	}
	if most < 100 {
		t.Errorf("the dot fades by %d at most, want about 165", most)
	}
}

func maxPixelDiff(a, b *image.RGBA) int {
	if a.Rect != b.Rect {
		return 255
	}
	d := 0
	for i := range a.Pix {
		d = max(d, int(a.Pix[i])-int(b.Pix[i]), int(b.Pix[i])-int(a.Pix[i]))
	}
	return d
}
