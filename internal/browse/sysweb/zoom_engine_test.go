package sysweb

import (
	"bytes"
	"context"
	"image/png"
	"testing"
	"time"

	"glitched-nova/internal/browse"
)

// TestZoomLaysOutWider pins what the floating browser relies on
// (panes.floatZoom): a page zoomed below 1 lays out 1/zoom as wide as its
// view, so it shows its desktop layout scaled down, and still captures the
// whole view; zoomed back to 1 it lays out at the view's width again.
func TestZoomLaysOutWider(t *testing.T) {
	if !engine {
		t.Skip("NOVA_ENGINE_TESTS is not 1: the test opens a window")
	}
	var p browse.Page
	var err error
	do(func() {
		p, err = Opener(win)(`data:text/html,<body style="margin:0;background:rgb(255,0,0)"></body>`, browse.Events{})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { do(func() { shown.Set(nil); p.Close() }) })
	do(func() { shown.Set(p) })
	time.Sleep(800 * time.Millisecond)
	width := func() float64 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v, err := p.EvalContext(ctx, `return window.innerWidth`)
		if err != nil {
			t.Fatal(err)
		}
		return v.(float64)
	}
	at1 := width()
	do(func() { p.(browse.Zoomer).SetZoomFactor(0.4) })
	time.Sleep(500 * time.Millisecond)
	if at04 := width(); at04 < at1*2.4 || at04 > at1*2.6 {
		t.Fatalf("zoomed to 0.4, the page lays out %v wide; want 2.5 times its %v at 1", at04, at1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := p.(browse.Capturer).CapturePage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if w := float64(img.Bounds().Dx()); w < at1 {
		t.Fatalf("the zoomed page captures %v px wide, under its %v-point view", w, at1)
	}
	do(func() { p.(browse.Zoomer).SetZoomFactor(1) })
	time.Sleep(500 * time.Millisecond)
	if back := width(); back != at1 {
		t.Fatalf("zoomed back to 1, the page lays out %v wide, want %v", back, at1)
	}
}
