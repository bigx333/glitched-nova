package visuals_test

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

const testSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 60" width="120" height="60"><rect width="120" height="60" fill="#5b7bd5"/></svg>`

func TestImageCachePutSVG(t *testing.T) {
	svg := ui.MustParseSVG([]byte(testSVG))
	cache := visuals.NewImageCache(nil, nil, 4)
	defer cache.Close()
	rev := cache.Rev().Peek()

	cache.PutSVG("diagram", 0, svg)
	if cache.Rev().Peek() == rev {
		t.Fatal("PutSVG must bump the revision")
	}
	got, ok := cache.Lookup(visuals.ImageItem{ID: "diagram", Version: 1})
	if !ok || !got.Valid() || got.SVG != svg || got.Bitmap != nil || got.Width != 120 || got.Height != 60 {
		t.Fatalf("Lookup = %+v, %v", got, ok)
	}
}

func TestRuntimeOpenSVGLightboxShowsGallery(t *testing.T) {
	svg := ui.MustParseSVG([]byte(testSVG))
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	defer rt.Close()

	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		rt.RenderLightbox()
	}, 960, 720)

	rt.OpenSVGLightbox(svg, "Mermaid flowchart")
	tt.Frame()
	lb := rt.Lightbox
	if !lb.Open.Peek() || lb.Mode.Peek() != visuals.LightboxImageGallery {
		t.Fatalf("lightbox open=%v mode=%v", lb.Open.Peek(), lb.Mode.Peek())
	}
	if !tt.HasText("Mermaid flowchart") || !tt.HasText("100%") {
		t.Fatalf("lightbox chrome missing; texts=%q", tt.Texts())
	}
	if tt.HasText("Unable to load image") {
		t.Fatalf("SVG did not load in the lightbox; texts=%q", tt.Texts())
	}
	if err := tt.Click("Zoom in"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("125%") {
		t.Fatalf("zoom did not apply; texts=%q", tt.Texts())
	}
	assertCleanTester(t, tt)
}
