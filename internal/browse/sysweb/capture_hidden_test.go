package sysweb

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"testing"
	"time"

	"glitched-nova/internal/browse"
)

// TestCaptureHiddenPage pins what the agent browser's screenshot relies on
// (panes.AgentBrowser.captureWarmed): a page shown once captures live
// while hidden, as a pane tab the user closed; a page never shown fails
// with browse.ErrNotLaidOut; and one placed unseen for a frame, at
// opacity 0 inside a one-pixel clip, captures whole from then on.
func TestCaptureHiddenPage(t *testing.T) {
	if !engine {
		t.Skip("NOVA_ENGINE_TESTS is not 1: the test opens a window")
	}
	const red = `data:text/html,<body style="margin:0;background:rgb(255,0,0)"></body>`
	open := func(t *testing.T) browse.Page {
		var p browse.Page
		var err error
		do(func() { p, err = Opener(win)(red, browse.Events{}) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { do(p.Close) })
		deadline := time.Now().Add(10 * time.Second)
		for {
			var loading bool
			do(func() { loading = p.IsLoading() })
			if !loading || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		return p
	}
	// paint turns the page green, which a stale frame wouldn't show.
	paint := func(t *testing.T, p browse.Page) {
		if _, err := p.EvalContext(context.Background(), `document.body.style.background="rgb(0,255,0)"; return 1`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	var width int
	center := func(t *testing.T, p browse.Page) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		data, err := p.(browse.Capturer).CapturePage(ctx)
		if err != nil {
			return "", err
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		b := img.Bounds()
		width = b.Dx()
		r, g, bl, _ := img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
		switch {
		case r>>8 > 200 && g>>8 < 60 && bl>>8 < 60:
			return "red", nil
		case g>>8 > 200 && r>>8 < 60 && bl>>8 < 60:
			return "green", nil
		}
		return "other", nil
	}

	t.Run("never shown", func(t *testing.T) {
		p := open(t)
		if _, err := center(t, p); !errors.Is(err, browse.ErrNotLaidOut) {
			t.Fatalf("capture of a page never shown: err=%v, want browse.ErrNotLaidOut", err)
		}
	})
	t.Run("shown then hidden", func(t *testing.T) {
		p := open(t)
		do(func() { shown.Set(p) })
		time.Sleep(500 * time.Millisecond)
		do(func() { shown.Set(nil) })
		time.Sleep(300 * time.Millisecond)
		paint(t, p)
		if got, err := center(t, p); err != nil || got != "green" {
			t.Fatalf("capture of a hidden page = %s, %v; want its live green", got, err)
		}
	})
	t.Run("placed unseen once", func(t *testing.T) {
		p := open(t)
		do(func() { warm.Set(p) })
		time.Sleep(300 * time.Millisecond)
		do(func() { warm.Set(nil) })
		time.Sleep(300 * time.Millisecond)
		paint(t, p)
		if got, err := center(t, p); err != nil || got != "green" {
			t.Fatalf("capture of a page placed unseen = %s, %v; want its live green", got, err)
		}
		if width < 800 {
			t.Fatalf("capture of a page placed unseen is %d px wide, want its whole 800-point layout", width)
		}
	})
}
