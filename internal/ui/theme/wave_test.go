package theme

import (
	"strings"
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
	var pulse editPulse
	start := time.Unix(1, 0)
	pulse.trigger(start)
	frame := pulse.at(start.Add(250 * time.Millisecond))
	for _, size := range []ui.Rect{{W: 320, H: 80}, {W: 960, H: 200}, {W: 3840, H: 900}} {
		w := wave{}
		w.sample(size, spectrum(true, DefaultDarkAccent), frame, true)
		if len(w.dots.Rects) == 0 || len(w.dots.Rects) > shader.MaxInstances || len(w.dots.Data) != 4*len(w.dots.Rects) {
			t.Fatalf("invalid sample count at %v", size)
		}
	}
}

func TestEditPulseFollowsTyping(t *testing.T) {
	var pulse editPulse
	start := time.Unix(1, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	centre := func(ms int) float32 { return pulse.at(at(ms)).light(0, 0.025) }

	pulse.trigger(start)
	if !pulse.at(start).active || centre(0) != 0 || centre(64) < 0.9 {
		t.Fatal("first edit should request frames and brighten quickly from rest")
	}
	for _, ms := range []int{90, 180, 270} {
		if pulse.trigger(at(ms)) {
			t.Fatalf("edit at %dms restarted the ripple mid-sweep", ms)
		}
	}
	if centre(270) != 0 {
		t.Fatal("rapid edits pinned the ripple to the centre")
	}

	// The next edit can light the centre while the first ripple travels out.
	outgoing := pulse.at(at(424)).light(0.36, 0.025)
	pulse.trigger(at(360))
	if got := pulse.at(at(424)).light(0.36, 0.025); outgoing == 0 || got != outgoing {
		t.Fatalf("second edit changed the outgoing ripple from %v to %v", outgoing, got)
	}
	if echo := centre(424); echo < 0.3 || echo > 0.7 {
		t.Fatalf("expected a softer echo during continuous typing, got %v", echo)
	}
	pulse.trigger(at(800))
	if centre(864) < 0.9 {
		t.Fatal("typing after a pause should restore the full pulse")
	}
	if pulse.at(at(800).Add(rippleDuration)).active {
		t.Fatal("pulse kept requesting frames after typing stopped")
	}
}

// Without a GPU the wave is drawn once, and then neither time, the pointer nor
// typing draws it again: each frame would hold up the window.
func TestWaveStandsStillWithoutGPU(t *testing.T) {
	seq := ui.NewSignal("")
	tt := ui.NewTester(func() {
		ApplyTheme(true, s.Color{})
		Wave("wave", seq.Get, nil).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 110)
	t.Cleanup(tt.Close)
	tt.Advance(time.Second)
	first, painted := string(tt.Image().Pix), tt.Stats().Painted
	if strings.Count(first, first[:4]) == len(first)/4 {
		t.Fatal("no wave is drawn")
	}
	tt.Advance(time.Second)
	tt.MoveTo(ui.Point{X: 80, Y: 50})
	tt.Advance(time.Second)
	seq.Set("prompt")
	tt.Advance(time.Second)
	tt.MoveTo(ui.Point{X: 500, Y: 500})
	tt.Advance(time.Second)
	if n := tt.Stats().Painted - painted; n != 0 {
		t.Errorf("painted %d times more", n)
	}
	if string(tt.Image().Pix) != first {
		t.Error("the wave moved")
	}
}

// The glow of a composer is lit without a GPU, but its light doesn't travel.
func TestGlowStandsStillWithoutGPU(t *testing.T) {
	draft := ui.NewSignal("")
	tt := ui.NewTester(func() {
		ApplyTheme(true, s.Color{})
		card := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		WorkingGlow(card, true, 8, DefaultDarkAccent, draft.Get)
	}, 320, 110)
	t.Cleanup(tt.Close)
	tt.Advance(time.Second)
	first, painted := string(tt.Image().Pix), tt.Stats().Painted
	if strings.Count(first, first[:4]) == len(first)/4 {
		t.Fatal("no glow is drawn")
	}
	draft.Set("prompt")
	tt.Advance(time.Second)
	if n := tt.Stats().Painted - painted; n != 0 || tt.FrameRequested() {
		t.Errorf("painted %d times more, asks for another frame: %v", n, tt.FrameRequested())
	}
	if string(tt.Image().Pix) != first {
		t.Error("the glow moved")
	}
}

// A window that lost its GPU keeps painting now and then, for MyGo to find the
// GPU again, and stops once it is back. One that never had a GPU stays quiet.
func TestLostGPUIsLookedFor(t *testing.T) {
	was := gpuAccelerated.Load()
	t.Cleanup(func() { gpuAccelerated.Store(was) })
	var root ui.Element
	gpu, painted := false, 0
	tt := ui.NewTester(func() {
		root = ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		noteGPU(root, func(*ui.Painter) bool {
			painted++
			return gpu
		})
	}, 320, 110)
	t.Cleanup(tt.Close)
	tt.Frame()
	// MyGo paints the whole window as the GPU goes or comes back.
	change := func(on bool) {
		gpu = on
		root.Repaint()
		tt.Frame()
		if gpuAccelerated.Load() != on {
			t.Fatalf("the change to %v isn't noted", on)
		}
	}
	paints := func(d time.Duration) int {
		before := painted
		tt.Advance(d)
		return painted - before
	}
	if n := paints(time.Minute); n != 0 {
		t.Errorf("without a GPU ever: painted %d times in a minute", n)
	}
	change(true)
	if n := paints(time.Minute); n != 0 {
		t.Errorf("with a GPU: painted %d times in a minute", n)
	}
	change(false)
	if n, want := paints(time.Minute), int(time.Minute/gpuRetry); n < want-1 || n > want {
		t.Errorf("after losing the GPU: painted %d times in a minute, want about %d", n, want)
	}
	change(true)
	paints(gpuRetry) // the frame asked for before
	if n := paints(time.Minute); n != 0 {
		t.Errorf("with the GPU back: painted %d times in a minute", n)
	}
}

func TestWaveReducedMotion(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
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
	t.Cleanup(MoveLightOnCPUForTest())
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

// Behind another app the ribbon asks for no frames, and goes on from where it
// stood (225).
func TestWaveRestsBehindAnotherApp(t *testing.T) {
	t.Cleanup(MoveLightOnCPUForTest())
	tt := ui.NewTester(func() {
		ApplyTheme(true, s.Color{})
		Wave("wave", nil, nil).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 110)
	moves := func() bool {
		tt.Advance(100 * time.Millisecond)
		before := string(tt.Image().Pix)
		tt.Advance(500 * time.Millisecond)
		return string(tt.Image().Pix) != before
	}
	if !moves() {
		t.Fatal("the ribbon doesn't move in front")
	}
	tt.SetWindowActive(false)
	if moves() {
		t.Fatal("the ribbon moves behind another app")
	}
	tt.SetWindowActive(true)
	if !moves() {
		t.Fatal("the ribbon doesn't go on")
	}
}
