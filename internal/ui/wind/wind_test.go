package wind_test

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/wind"
)

func TestTextureLifecycleAndHeadlessDraw(t *testing.T) {
	var queued []func()
	tex := wind.New(42, func(fn func()) {
		queued = append(queued, fn)
	})
	if tex == nil {
		t.Fatal("wind.New returned nil")
	}

	look1, seed1 := tex.Look()
	if look1 == "" || seed1 != 42 {
		t.Fatalf("Look() = (%q, %d), want non-empty look and seed 42", look1, seed1)
	}

	// Pointer interactions and wake should be safe before any frame.
	if calm := tex.Move(120, 80); calm {
		t.Fatal("expected freshly created texture not to be calm")
	}
	tex.Move(160, 100)
	tex.Tap(200, 140)
	tex.Tap(210, 150)
	tex.Tap(220, 160) // third tap forms a heart ripple
	tex.Wake()

	// SetStill toggles reduced-motion mode safely.
	tex.SetStill(true)
	tex.Move(240, 180)
	tex.Tap(260, 200)
	tex.SetStill(false)

	// Reseed picks a fresh look not recently shown.
	tex.Reseed(99)
	look2, seed2 := tex.Look()
	if seed2 != 99 {
		t.Fatalf("after Reseed(99), seed = %d, want 99", seed2)
	}
	if look2 == "" || look2 == look1 {
		t.Fatalf("after Reseed(99), look = %q, want a different look than %q", look2, look1)
	}

	// SetLater swaps the deferred atlas runner safely.
	tex.SetLater(func(fn func()) { queued = append(queued, fn) })

	// Headless software Draw must be a safe no-op without panicking in both themes.
	dark := false
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Hex("#111113"))).Draw(func(p *ui.Painter, r ui.Rect) {
			tex.Draw(p, r, dark)
		})
	}, 480, 320)
	if tt.Image() == nil {
		t.Fatal("expected rendered frame in light mode")
	}

	dark = true
	tt.SetDark(true)
	tt.Frame()
	if tt.Image() == nil {
		t.Fatal("expected rendered frame in dark mode")
	}

	tex.SetStill(true)
	tt.Frame()
	if tt.Image() == nil {
		t.Fatal("expected rendered frame in still mode")
	}
}
