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

// Outside Tide mode the send key's metal holds still: it asks for no
// frames while idle, and only a running pulse wakes it. In Tide it drifts.
func TestTideKeyMotion(t *testing.T) {
	var l TideLight
	now := time.Unix(100, 0)
	if tm, fronts, frames := l.motion(now, false, false); tm != 0 || fronts != [4]float32{} || frames {
		t.Fatalf("idle Color key: t=%v fronts=%v frames=%v, want still", tm, fronts, frames)
	}
	if tm, _, frames := l.motion(now, true, false); tm == 0 || !frames {
		t.Fatalf("Tide key: t=%v frames=%v, want drifting", tm, frames)
	}
	if _, _, frames := l.motion(now, true, true); frames {
		t.Fatal("Reduce Motion still asked for frames")
	}
	l.Pulse(now)
	if _, _, frames := l.motion(now.Add(tideDuration/2), false, false); !frames {
		t.Fatal("a running pulse asked for no frames")
	}
	if _, _, frames := l.motion(now.Add(2*tideDuration), false, false); frames {
		t.Fatal("a finished pulse kept asking for frames")
	}
}

func TestWindowGlassContrast(t *testing.T) {
	for _, p := range []Palette{DarkPalette(s.Color{}), LightPalette(s.Color{})} {
		tint := WindowTint(p, true, ui.Preferences{})
		ink := glassInk(p, tint)
		for _, under := range []s.Color{s.RGB(0, 0, 0), s.RGB(255, 255, 255)} {
			bg := Over(p.Active, Over(tint, under))
			for _, text := range []s.Color{ink.Text, ink.TextSecondary, ink.TextMuted} {
				if ContrastRatio(text, bg) < ContrastText {
					t.Errorf("text %v on %v falls below AA", text, bg)
				}
			}
			if ContrastRatio(ink.TextFaint, bg) < ContrastFaint {
				t.Errorf("faint text on %v falls below minimum", bg)
			}
		}
	}
}
