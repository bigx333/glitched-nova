package visuals_test

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

func TestImageCacheAsyncFetchAndLRUCap(t *testing.T) {
	fetcher := newStubFetcher()
	pngA := makeTestPNG(t, 16, 12, color.RGBA{R: 139, G: 124, B: 246, A: 255})
	pngB := makeTestPNG(t, 20, 10, color.RGBA{R: 20, G: 184, B: 166, A: 255})
	pngC := makeTestPNG(t, 10, 10, color.RGBA{R: 245, G: 158, B: 11, A: 255})
	fetcher.set("img-a", pngA, "image/png")
	fetcher.set("img-b", pngB, "image/png")
	fetcher.set("img-c", pngC, "image/png")

	cache := visuals.NewImageCache(fetcher, nil, 2)
	defer cache.Close()

	waitCached := func(id string) visuals.CachedImage {
		t.Helper()
		item := visuals.ImageItem{ID: id, Version: 1}
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if c, ok := cache.Lookup(item); ok {
				return c
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s to decode", id)
		return visuals.CachedImage{}
	}

	ca := waitCached("img-a")
	if !ca.Valid() || ca.Width != 16 || ca.Height != 12 {
		t.Fatalf("unexpected decoded img-a: %+v", ca)
	}
	_ = waitCached("img-b")
	_ = waitCached("img-c")
	if cache.Len() != 2 {
		t.Fatalf("cache Len = %d, want LRU cap 2", cache.Len())
	}
}

func TestImageViewSingleAndGalleryLayout(t *testing.T) {
	bmp1, err := ui.DecodeBitmap(makeTestPNG(t, 400, 240, color.RGBA{R: 139, G: 124, B: 246, A: 255}))
	if err != nil {
		t.Fatalf("decode bmp1: %v", err)
	}
	bmp2, err := ui.DecodeBitmap(makeTestPNG(t, 300, 300, color.RGBA{R: 20, G: 184, B: 166, A: 255}))
	if err != nil {
		t.Fatalf("decode bmp2: %v", err)
	}
	bmp3, err := ui.DecodeBitmap(makeTestPNG(t, 240, 320, color.RGBA{R: 245, G: 158, B: 11, A: 255}))
	if err != nil {
		t.Fatalf("decode bmp3: %v", err)
	}

	cache := visuals.NewImageCache(nil, nil, 8)
	defer cache.Close()
	cache.Put("img-1", 1, bmp1)
	cache.Put("img-2", 1, bmp2)
	cache.Put("img-3", 1, bmp3)

	pal := theme.DarkPalette(style.Color{})
	openedIdx := -1
	items := []visuals.ImageItem{
		{ID: "img-1", Version: 1, Title: "Architecture Diagram", Description: "Overview", Width: 400, Height: 240},
		{ID: "img-2", Version: 1, Title: "Latency Heatmap", Width: 300, Height: 300},
		{ID: "img-3", Version: 1, Title: "Flamegraph", Width: 240, Height: 320},
	}

	// Single image click opens lightbox at index 0.
	tSingle := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderImageGroup("single", items[:1], cache, pal, func(idx int) { openedIdx = idx })
	}, 760, 520)
	if !tSingle.HasText("Architecture Diagram") || !tSingle.HasText("Overview") {
		t.Fatalf("expected single image caption, texts=%v", tSingle.Texts())
	}
	if err := tSingle.Click("Architecture Diagram"); err != nil {
		t.Fatalf("click single image: %v", err)
	}
	if openedIdx != 0 {
		t.Fatalf("openedIdx = %d, want 0", openedIdx)
	}
	assertCleanTester(t, tSingle)

	// Multi-image gallery tray opens lightbox at clicked tile index.
	openedIdx = -1
	tGallery := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderImageGroup("gallery", items, cache, pal, func(idx int) { openedIdx = idx })
	}, 760, 520)
	if err := tGallery.Click("Flamegraph"); err != nil {
		t.Fatalf("click third gallery tile: %v", err)
	}
	if openedIdx != 2 {
		t.Fatalf("openedIdx = %d, want 2", openedIdx)
	}
	assertCleanTester(t, tGallery)
}

func TestVisualChromeSourceTogglePopoutAndLightbox(t *testing.T) {
	bmp1, _ := ui.DecodeBitmap(makeTestPNG(t, 320, 200, color.RGBA{R: 139, G: 124, B: 246, A: 255}))
	bmp2, _ := ui.DecodeBitmap(makeTestPNG(t, 320, 200, color.RGBA{R: 20, G: 184, B: 166, A: 255}))
	cache := visuals.NewImageCache(nil, nil, 8)
	defer cache.Close()
	cache.Put("lb-1", 1, bmp1)
	cache.Put("lb-2", 1, bmp2)

	galleryItems := []visuals.ImageItem{
		{ID: "lb-1", Version: 1, Title: "First Screenshot", Description: "Before", Width: 320, Height: 200},
		{ID: "lb-2", Version: 1, Title: "Second Screenshot", Description: "After", Width: 320, Height: 200},
	}

	var (
		copied    string
		poppedURL string
		poppedID  string
		htmlZoom  float64
	)
	actions := visuals.HostActions{
		CopyText: func(text string) { copied = text },
		OpenSidePane: func(_, visualID, _, rawURL string) {
			poppedID, poppedURL = visualID, rawURL
		},
	}
	cs := visuals.NewChromeState()
	lb := visuals.NewLightboxState()

	spec := visuals.VisualChromeSpec{
		VisualID:    "vis-html-2",
		ThreadID:    "thread-5",
		Kind:        visual.KindHTML,
		Version:     2,
		Title:       "Interactive Diff Explorer",
		Description: "Live benchmark view",
		SourceText:  "<html><body><h1>Raw Source</h1></body></html>",
		PopoutURL:   "novavisual://v/vis-html-2/index.html?v=2&t=tok",
		CanPopout:   true,
		CanSource:   true,
		CanExpand:   true,
	}

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderVisualChrome("chrome-test", spec, cs, actions, func() {
			lb.OpenImages(galleryItems, 0)
		}, func() {
			ui.Text("Live visual canvas")
		})
		visuals.RenderLightbox(lb, cache, func(z float64) {
			htmlZoom = z
			ui.Text("Expanded HTML")
		}, func() {
			ui.Text("Expanded Widget")
		})
	}, 960, 720)

	// Header shows title, description, v2 version badge, and live body.
	if !tester.HasText("Interactive Diff Explorer") || !tester.HasText("v2") || !tester.HasText("Live visual canvas") {
		t.Fatalf("unexpected initial chrome texts: %v", tester.Texts())
	}

	// Toggle source mode shows raw source + Copy source button, hiding live body.
	if err := tester.Click("View source"); err != nil {
		t.Fatalf("click View source: %v", err)
	}
	tester.Frame()
	if tester.HasText("Live visual canvas") || !tester.HasText("<h1>Raw Source</h1>") {
		t.Fatalf("expected raw source view, texts=%v", tester.Texts())
	}
	if err := tester.Click("Copy source"); err != nil {
		t.Fatalf("click Copy source: %v", err)
	}
	if copied != spec.SourceText {
		t.Fatalf("copied source = %q, want %q", copied, spec.SourceText)
	}

	// Toggle back to visual view.
	if err := tester.Click("View visual"); err != nil {
		t.Fatalf("click View visual: %v", err)
	}
	tester.Frame()
	if !tester.HasText("Live visual canvas") {
		t.Fatalf("expected live visual restored, texts=%v", tester.Texts())
	}

	// Pop out to side pane invokes HostActions.OpenSidePane.
	if err := tester.Click("Open in side pane"); err != nil {
		t.Fatalf("click Open in side pane: %v", err)
	}
	if poppedID != "vis-html-2" || poppedURL != spec.PopoutURL {
		t.Fatalf("OpenSidePane = (%q, %q), want (%q, %q)", poppedID, poppedURL, "vis-html-2", spec.PopoutURL)
	}

	// Expand fullscreen opens lightbox in gallery mode with zoom + next/prev + Escape close.
	if err := tester.Click("Expand fullscreen"); err != nil {
		t.Fatalf("click Expand fullscreen: %v", err)
	}
	tester.Frame()
	if !tester.HasText("First Screenshot") || !tester.HasText("1 / 2") || !tester.HasText("100%") {
		t.Fatalf("expected lightbox gallery at 1/2 and 100%%, texts=%v", tester.Texts())
	}

	if err := tester.Click("Zoom in"); err != nil {
		t.Fatalf("click Zoom in: %v", err)
	}
	tester.Frame()
	if !tester.HasText("125%") {
		t.Fatalf("expected 125%% after Zoom in, texts=%v", tester.Texts())
	}

	if err := tester.Click("Zoom out"); err != nil {
		t.Fatalf("click Zoom out: %v", err)
	}
	if err := tester.Click("Zoom out"); err != nil {
		t.Fatalf("click Zoom out twice: %v", err)
	}
	tester.Frame()
	if !tester.HasText("75%") {
		t.Fatalf("expected 75%% after two Zoom outs, texts=%v", tester.Texts())
	}

	if err := tester.Click("Reset zoom"); err != nil {
		t.Fatalf("click Reset zoom: %v", err)
	}
	tester.Frame()
	if !tester.HasText("100%") {
		t.Fatalf("expected 100%% after Reset zoom, texts=%v", tester.Texts())
	}

	if err := tester.Click("Next image"); err != nil {
		t.Fatalf("click Next image: %v", err)
	}
	tester.Frame()
	if !tester.HasText("Second Screenshot") || !tester.HasText("2 / 2") {
		t.Fatalf("expected second screenshot at 2/2, texts=%v", tester.Texts())
	}

	// Pressing Escape closes the lightbox cleanly.
	tester.Key(0, ui.KeyEscape)
	tester.Frame()
	if lb.Open.Peek() {
		t.Fatal("expected Escape key to close lightbox")
	}

	// HTML lightbox mode passes zoom factor cleanly.
	lb.OpenHTML("HTML Zoom Test", "")
	tester.Frame()
	if err := tester.Click("Zoom in"); err != nil {
		t.Fatalf("click Zoom in on HTML lightbox: %v", err)
	}
	tester.Frame()
	if htmlZoom != 1.25 {
		t.Fatalf("htmlZoom = %v, want 1.25", htmlZoom)
	}
	if err := tester.Click("Close lightbox"); err != nil {
		t.Fatalf("click Close lightbox: %v", err)
	}
	tester.Frame()
	if lb.Open.Peek() {
		t.Fatal("expected Close lightbox button to close modal")
	}

	assertCleanTester(t, tester)

	// Version 1 hides the version chip to keep chrome frameless.
	v1Spec := spec
	v1Spec.Version = 1
	tV1 := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderVisualChrome("chrome-v1", v1Spec, visuals.NewChromeState(), actions, nil, func() {
			ui.Text("Initial body")
		})
	}, 720, 320)
	if tV1.HasExactText("v1") {
		t.Fatalf("expected v1 version badge to be hidden, texts=%v", tV1.Texts())
	}
	assertCleanTester(t, tV1)
}
