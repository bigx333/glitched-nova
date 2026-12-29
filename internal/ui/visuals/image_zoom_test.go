package visuals_test

import (
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// detailAt colors a pixel so that each of a 2880x1800 screenshot's can be told
// from its neighbours, and so be seen only at the image's own size.
func detailAt(x, y int) color.RGBA {
	if (x+y)%2 == 0 {
		return color.RGBA{R: uint8(x / 12), G: uint8(y / 8), B: 255, A: 255}
	}
	return color.RGBA{A: 255}
}

func openScreenshot(t *testing.T) (*ui.Tester, *visuals.LightboxState) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2880, 1800))
	for y := range 1800 {
		for x := range 2880 {
			img.SetRGBA(x, y, detailAt(x, y))
		}
	}
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		rt.RenderLightbox()
	}, 1200, 800)
	rt.Images.Put("shot", 1, ui.NewBitmap(img))
	rt.OpenImages([]visuals.ImageItem{{ID: "shot", Title: "crew.png"}}, 0)
	tt.Frame()
	tt.Frame()
	return tt, rt.Lightbox
}

// shown is the box of the image in the window, with what the stage cuts off.
func shown(t *testing.T, tt *ui.Tester, lb *visuals.LightboxState) ui.Rect {
	t.Helper()
	tt.Frame()
	a, ok := tt.AccessByRole(ui.RoleImage, "crew.png")
	if !ok {
		t.Fatalf("no labeled image; texts=%q", tt.Texts())
	}
	r, zoom := a.Bounds, float32(lb.ZoomPercent.Peek())/100 // Bounds has only what shows
	if lb.Pan().MaxX() > 0 {
		r.X, r.W = r.X-lb.Pan().X(), 2880*zoom
	}
	if lb.Pan().MaxY() > 0 {
		r.Y, r.H = r.Y-lb.Pan().Y(), 1800*zoom
	}
	return r
}

func near(r ui.Rect, x, y float32) bool { return max(r.X-x, x-r.X, r.Y-y, y-r.Y) < 0.5 }

func center(r ui.Rect) ui.Point { return ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2} }

func TestLightboxShowsLargeScreenshotWholeThenAtFullDetail(t *testing.T) {
	tt, lb := openScreenshot(t)

	r := shown(t, tt, lb)
	if r.X < 0 || r.Y < 0 || r.X+r.W > 1200 || r.Y+r.H > 800 || r.W < 900 {
		t.Fatalf("the whole image should fill the lightbox, got %+v", r)
	}
	fit := lb.ZoomPercent.Peek()

	// A click shows the image at its own size around what was clicked.
	tt.ClickAt(center(r))
	r = shown(t, tt, lb)
	if lb.ZoomPercent.Peek() != 100 || r.W != 2880 || r.H != 1800 {
		t.Fatalf("after a click zoom=%d image=%+v", lb.ZoomPercent.Peek(), r)
	}
	frame := tt.Image()
	for _, p := range []image.Point{{600, 400}, {601, 400}, {600, 401}, {403, 300}} {
		want := detailAt(p.X-int(r.X), p.Y-int(r.Y))
		if got := frame.RGBAAt(p.X, p.Y); got != want {
			t.Errorf("pixel at %v = %v, want the image's own %v", p, got, want)
		}
	}

	// A drag moves it, and does not count as a click.
	tt.Drag(ui.Point{X: 600, Y: 400}, ui.Point{X: 500, Y: 340})
	if m := shown(t, tt, lb); !near(m, r.X-100, r.Y-60) || lb.ZoomPercent.Peek() != 100 {
		t.Fatalf("after a drag image=%+v from %+v zoom=%d", m, r, lb.ZoomPercent.Peek())
	}
	tt.ClickAt(ui.Point{X: 600, Y: 400})
	if shown(t, tt, lb); lb.ZoomPercent.Peek() != fit {
		t.Fatalf("a second click should fit the image: zoom=%d, want %d", lb.ZoomPercent.Peek(), fit)
	}
	assertCleanTester(t, tt)
}

func TestLightboxImageKeyboard(t *testing.T) {
	tt, lb := openScreenshot(t)
	fit := lb.ZoomPercent.Peek()

	tt.Key(0, ui.Key1)
	r := shown(t, tt, lb)
	if lb.ZoomPercent.Peek() != 100 {
		t.Fatalf("1 should show the actual size, zoom=%d", lb.ZoomPercent.Peek())
	}
	tt.Key(0, ui.KeyRight)
	tt.Key(0, ui.KeyDown)
	if m := shown(t, tt, lb); m.X >= r.X || m.Y >= r.Y {
		t.Fatalf("arrows did not move the image: %+v from %+v", m, r)
	}
	tt.Key(ui.Shift, ui.KeyEqual)
	if shown(t, tt, lb); lb.ZoomPercent.Peek() != 125 {
		t.Fatalf("+ gave %d%%", lb.ZoomPercent.Peek())
	}
	for range 20 {
		tt.Key(0, ui.KeyEqual)
	}
	if shown(t, tt, lb); lb.ZoomPercent.Peek() != 400 {
		t.Fatalf("zoom should stop at 400, got %d", lb.ZoomPercent.Peek())
	}
	for range 20 {
		tt.Key(0, ui.KeyMinus)
	}
	if shown(t, tt, lb); lb.ZoomPercent.Peek() != fit {
		t.Fatalf("- should stop at the whole image (%d), got %d", fit, lb.ZoomPercent.Peek())
	}
	tt.Key(0, ui.Key1)
	tt.Key(0, ui.Key0)
	if shown(t, tt, lb); lb.ZoomPercent.Peek() != fit {
		t.Fatalf("0 should fit the image, got %d", lb.ZoomPercent.Peek())
	}

	// While it fits, it follows the window.
	tt.Resize(800, 600)
	if r := shown(t, tt, lb); lb.ZoomPercent.Peek() >= fit || r.X < 0 || r.X+r.W > 800 {
		t.Fatalf("after a resize zoom=%d image=%+v", lb.ZoomPercent.Peek(), r)
	}
	// Escape closes it at once, also while a button shows its tip.
	if err := tt.Hover("Actual size"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasExactText("Actual size (1)") {
		t.Fatalf("no tip: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if lb.Open.Peek() {
		t.Fatal("Escape should close the lightbox")
	}
	assertCleanTester(t, tt)
}

func TestLightboxWheelAndPinchZoomAroundPointer(t *testing.T) {
	tt, lb := openScreenshot(t)
	p := ui.Point{X: 400, Y: 300}
	// under is the point of the image, in its own pixels, under p.
	under := func(r ui.Rect) ui.Point {
		z := float32(lb.ZoomPercent.Peek()) / 100
		return ui.Point{X: (p.X - r.X) / z, Y: (p.Y - r.Y) / z}
	}
	still := func(a, b ui.Point) bool { return max(a.X-b.X, b.X-a.X, a.Y-b.Y, b.Y-a.Y) < 6 }

	fit, before := lb.ZoomPercent.Peek(), under(shown(t, tt, lb))
	tt.Wheel(p, 0, -200, true, ui.Cmd)
	r := shown(t, tt, lb)
	if lb.ZoomPercent.Peek() <= fit || !still(before, under(r)) {
		t.Fatalf("Cmd+wheel: zoom %d from %d, under pointer %v from %v", lb.ZoomPercent.Peek(), fit, under(r), before)
	}
	zoomed := lb.ZoomPercent.Peek()
	tt.Pinch(p, 1.5)
	if r = shown(t, tt, lb); lb.ZoomPercent.Peek() <= zoomed || !still(before, under(r)) {
		t.Fatalf("pinch: zoom %d from %d, under pointer %v from %v", lb.ZoomPercent.Peek(), zoomed, under(r), before)
	}
	// Steps too small to show add up.
	zoomed = lb.ZoomPercent.Peek()
	for range 20 {
		tt.Pinch(p, 1.002)
	}
	if shown(t, tt, lb); lb.ZoomPercent.Peek() <= zoomed {
		t.Fatal("a slow pinch did not zoom")
	}
	// So do steps that come before the first is laid out.
	r = shown(t, tt, lb)
	before = under(r)
	onStage := ui.Point{X: p.X - r.X - lb.Pan().X(), Y: p.Y - r.Y - lb.Pan().Y()}
	for range 4 {
		lb.ZoomImageBy(1.1, onStage)
	}
	if r = shown(t, tt, lb); !still(before, under(r)) {
		t.Fatalf("fast pinch: under pointer %v from %v", under(r), before)
	}
	// The wheel alone scrolls.
	zoomed = lb.ZoomPercent.Peek()
	r = shown(t, tt, lb)
	tt.Wheel(p, 30, 40, true, 0)
	if m := shown(t, tt, lb); !near(m, r.X-30, r.Y-40) || lb.ZoomPercent.Peek() != zoomed {
		t.Fatalf("wheel: image %+v from %+v", m, r)
	}
}
