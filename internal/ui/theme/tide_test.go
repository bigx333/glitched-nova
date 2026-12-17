package theme

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestTideShader(t *testing.T) {
	if _, err := tideProgram(); err != nil {
		t.Fatal(err)
	}
}

func TestTidePulse(t *testing.T) {
	var l TideLight
	now := time.Unix(1, 0)
	l.Pulse(now)
	l.Pulse(now.Add(50 * time.Millisecond))
	if l.launched[0] != now || !l.launched[1].IsZero() {
		t.Fatal("key repeat restarted wave")
	}
	l.Pulse(now.Add(tideDuration / 2))
	v := l.fronts(now.Add(tideDuration * 3 / 4))
	if v[0] >= v[2] || v[1] <= 0 || v[3] <= 0 {
		t.Fatalf("expected two distinct fronts, got %v", v)
	}
	if l.fronts(now.Add(2*tideDuration)) != [4]float32{} {
		t.Fatal("front failed to fade")
	}
}

func TestComposerRimFollowsPointerAcrossChildren(t *testing.T) {
	tt := ui.NewTester(func() {
		ComposerGlass(ui.Box()).Style(s.Width(600), s.Height(120), s.Radius(ComposerRadius)).Children(func() {
			ui.ButtonBase().Label("Editor").Style(s.Width(s.Fill), s.Height(s.Fill))
		})
	}, 600, 120)
	// Sample the top edge well outside the opposite reflection's falloff.
	sample := func(x, y float32) int {
		tt.MoveTo(ui.Point{X: x, Y: y})
		tt.Frame()
		im := tt.Image()
		scale := im.Bounds().Dx() / 600
		luma := func(at int) int {
			r, g, b, _ := im.At(at*scale, 0).RGBA()
			return int((r + g + b) >> 8)
		}
		return luma(120) - luma(480)
	}
	if left, right := sample(120, 16), sample(480, 96); left < 20 || right > -20 {
		t.Fatalf("rim did not cross the card: %d, %d", left, right)
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if left, right := sample(120, 16), sample(480, 96); left != right {
		t.Fatalf("rim moved with Reduce Motion: %d, %d", left, right)
	}
}
