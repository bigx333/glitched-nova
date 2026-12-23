package theme

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

func TestWaveProgramAndBounds(t *testing.T) {
	if _, err := shader.Compile("package main\n" + waveSource); err != nil {
		t.Fatal(err)
	}
	for _, size := range []ui.Rect{{W: 320, H: 80}, {W: 960, H: 200}, {W: 3840, H: 900}} {
		w := wave{}
		w.sample(size, spectrum(true, DefaultDarkAccent), 0.4, 0.5, true)
		if len(w.dots.Rects) == 0 || len(w.dots.Rects) > shader.MaxInstances || len(w.dots.Data) != 4*len(w.dots.Rects) {
			t.Fatalf("invalid sample count at %v", size)
		}
	}
}

func TestWaveReducedMotion(t *testing.T) {
	seq := ui.NewSignal("")
	tt := ui.NewTesterWith(func() {
		ApplyTheme(true, s.Color{})
		Wave("wave", seq.Get, func() bool { return true }).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 110, ui.TesterOptions{ReduceMotion: true})
	first := tt.Image()
	tt.MoveTo(ui.Point{X: 80, Y: 50})
	seq.Set("prompt")
	tt.Advance(250 * time.Millisecond)
	second := tt.Image()
	if string(first.Pix) != string(second.Pix) {
		t.Fatal("wave moved in response to pointer or editing with reduced motion")
	}
}

func TestWaveContinuesPastIdle(t *testing.T) {
	tt := ui.NewTester(func() {
		ApplyTheme(true, s.Color{})
		Wave("wave", nil, nil).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 110)

	// Advance well past the previous 14s idle cutoff without any interaction.
	tt.Advance(20 * time.Second)
	afterIdle := append([]byte(nil), tt.Image().Pix...)
	tt.Advance(500 * time.Millisecond)
	later := tt.Image().Pix
	if string(afterIdle) == string(later) {
		t.Fatal("wave stopped animating while idle instead of continuing")
	}
}
