package theme_test

import (
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

func countDiffPixels(a, b *image.RGBA) int {
	if a == nil || b == nil {
		return 0
	}
	ab := a.Bounds()
	bb := b.Bounds()
	w := min(ab.Dx(), bb.Dx())
	h := min(ab.Dy(), bb.Dy())
	diff := 0
	for y := range h {
		for x := range w {
			if a.RGBAAt(ab.Min.X+x, ab.Min.Y+y) != b.RGBAAt(bb.Min.X+x, bb.Min.Y+y) {
				diff++
			}
		}
	}
	return diff
}

func writeTestPNG(t *testing.T, path string, w, h int, col color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := col
			// Add gentle gradient variation so rendered output is visibly rich.
			c.G = uint8(min(int(c.G)+x%32, 255))
			img.SetRGBA(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test png: %v", err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatalf("encode test png: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test png: %v", err)
	}
}

func writeTestJPEG(t *testing.T, path string, w, h int, col color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, col)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test jpeg: %v", err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		_ = f.Close()
		t.Fatalf("encode test jpeg: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test jpeg: %v", err)
	}
}

func TestBackgroundEffectCatalogAndNormalization(t *testing.T) {
	if theme.DefaultBgEffect != theme.BgEffectWind {
		t.Fatalf("DefaultBgEffect = %q, want %q", theme.DefaultBgEffect, theme.BgEffectWind)
	}
	if theme.BgEffectColor != "color" ||
		theme.BgEffectNone != "none" ||
		theme.BgEffectWind != "wind" ||
		theme.BgEffectAurora != "aurora" ||
		theme.BgEffectDots != "dots" ||
		theme.BgEffectStars != "stars" ||
		theme.BgEffectImage != "image" {
		t.Fatal("unexpected background effect constant values")
	}

	specs := theme.BackgroundEffects()
	if len(specs) != 6 {
		t.Fatalf("len(BackgroundEffects()) = %d, want 6", len(specs))
	}
	if specs[0].ID != theme.BgEffectWind {
		t.Fatalf("first background effect = %q, want default %q", specs[0].ID, theme.BgEffectWind)
	}
	seen := map[string]bool{}
	for _, s := range specs {
		if s.ID == "" || s.Label == "" || s.Description == "" {
			t.Fatalf("incomplete BackgroundEffectSpec: %+v", s)
		}
		if seen[s.ID] {
			t.Fatalf("duplicate BackgroundEffectSpec ID %q", s.ID)
		}
		seen[s.ID] = true
	}
	for _, want := range []string{
		theme.BgEffectWind,
		theme.BgEffectColor,
		theme.BgEffectAurora,
		theme.BgEffectDots,
		theme.BgEffectStars,
		theme.BgEffectImage,
	} {
		if !seen[want] {
			t.Fatalf("BackgroundEffects() missing %q", want)
		}
	}

	// Mutating the returned slice must not affect subsequent calls.
	specs[0].ID = "mutated"
	if again := theme.BackgroundEffects(); again[0].ID != theme.BgEffectWind {
		t.Fatalf("BackgroundEffects() returned aliased slice: got %q", again[0].ID)
	}

	normCases := map[string]string{
		"":        theme.BgEffectWind,
		"   ":     theme.BgEffectWind,
		"unknown": theme.BgEffectWind,
		"none":    theme.BgEffectColor,
		"NONE":    theme.BgEffectColor,
		"color":   theme.BgEffectColor,
		"wind":    theme.BgEffectWind,
		"Aurora":  theme.BgEffectAurora,
		"  dots ": theme.BgEffectDots,
		"STARS":   theme.BgEffectStars,
		"image":   theme.BgEffectImage,
	}
	for in, want := range normCases {
		if got := theme.NormalizeBackgroundEffect(in); got != want {
			t.Fatalf("NormalizeBackgroundEffect(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDrawBackgroundEffectsAndReduceMotion(t *testing.T) {
	renderCanvas := func(dark bool, effect string, reduceMotion bool, px, py float32) (*image.RGBA, bool) {
		var animating bool
		tt := ui.NewTester(func() {
			pal := theme.ApplyTheme(dark, theme.AccentByName("Violet"))
			// TODO(mygo 1.0): .Background(pal.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(pal.Canvas)).Draw(func(p *ui.Painter, r ui.Rect) {
				animating = theme.DrawBackgroundEffect(p, r, effect, pal, reduceMotion, px, py)
			})
		}, 360, 240)
		return tt.Image(), animating
	}

	for _, dark := range []bool{true, false} {
		mode := "light"
		if dark {
			mode = "dark"
		}
		baseline, baseAnim := renderCanvas(dark, theme.BgEffectColor, false, -1, -1)
		if baseAnim {
			t.Fatalf("%s color effect reported animating=true", mode)
		}

		// Non-procedural effects must be clean no-ops returning false.
		for _, noop := range []string{theme.BgEffectNone, theme.BgEffectWind, theme.BgEffectImage, "unknown"} {
			img, anim := renderCanvas(dark, noop, false, 120, 90)
			if anim {
				t.Fatalf("%s %q reported animating=true", mode, noop)
			}
			if diff := countDiffPixels(baseline, img); diff != 0 {
				t.Fatalf("%s %q drew %d unexpected pixels", mode, noop, diff)
			}
		}

		// Aurora: animates when !reduceMotion, static visible frame when reduceMotion.
		auroraLive, anim := renderCanvas(dark, theme.BgEffectAurora, false, 160, 110)
		if !anim {
			t.Fatalf("%s aurora expected animating=true when reduceMotion=false", mode)
		}
		if diff := countDiffPixels(baseline, auroraLive); diff == 0 {
			t.Fatalf("%s aurora produced no visible pixels over baseline canvas", mode)
		}

		auroraStill, anim := renderCanvas(dark, theme.BgEffectAurora, true, 160, 110)
		if anim {
			t.Fatalf("%s aurora expected animating=false when reduceMotion=true", mode)
		}
		if diff := countDiffPixels(baseline, auroraStill); diff == 0 {
			t.Fatalf("%s aurora static frame produced no visible pixels", mode)
		}

		// Dots: crisp architectural grid + radial pointer brightening.
		dotsNoPtr, anim := renderCanvas(dark, theme.BgEffectDots, false, -1, -1)
		if anim {
			t.Fatalf("%s dots expected animating=false (pointer-reactive only)", mode)
		}
		if diff := countDiffPixels(baseline, dotsNoPtr); diff == 0 {
			t.Fatalf("%s dots produced no visible pixels", mode)
		}

		dotsWithPtr, anim := renderCanvas(dark, theme.BgEffectDots, false, 180, 120)
		if anim {
			t.Fatalf("%s dots with pointer expected animating=false", mode)
		}
		if diff := countDiffPixels(dotsNoPtr, dotsWithPtr); diff == 0 {
			t.Fatalf("%s dots pointer did not produce radial brightening", mode)
		}

		dotsStill, anim := renderCanvas(dark, theme.BgEffectDots, true, 180, 120)
		if anim {
			t.Fatalf("%s dots reduceMotion expected animating=false", mode)
		}
		if diff := countDiffPixels(baseline, dotsStill); diff == 0 {
			t.Fatalf("%s dots reduceMotion produced no visible pixels", mode)
		}

		// Stars: twinkling starfield in dark mode, soft dust motes in light mode.
		starsLive, anim := renderCanvas(dark, theme.BgEffectStars, false, -1, -1)
		if !anim {
			t.Fatalf("%s stars expected animating=true when reduceMotion=false", mode)
		}
		if diff := countDiffPixels(baseline, starsLive); diff == 0 {
			t.Fatalf("%s stars produced no visible pixels", mode)
		}

		starsStill, anim := renderCanvas(dark, theme.BgEffectStars, true, -1, -1)
		if anim {
			t.Fatalf("%s stars expected animating=false when reduceMotion=true", mode)
		}
		if diff := countDiffPixels(baseline, starsStill); diff == 0 {
			t.Fatalf("%s stars static frame produced no visible pixels", mode)
		}
	}

	// Nil painter / zero rect / NaN pointer safety.
	if theme.DrawBackgroundEffect(nil, ui.Rect{W: 100, H: 100}, theme.BgEffectAurora, theme.DarkPalette(style.Color{}), false, 0, 0) {
		t.Fatal("nil painter must return false")
	}
	tt := ui.NewTester(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Draw(func(p *ui.Painter, _ ui.Rect) {
			if theme.DrawBackgroundEffect(p, ui.Rect{}, theme.BgEffectAurora, theme.Palette{}, false, float32(math.NaN()), float32(math.Inf(1))) {
				t.Error("zero rect must return false")
			}
			// NaN pointer on valid rect must not panic.
			theme.DrawBackgroundEffect(p, ui.Rect{W: 120, H: 80}, theme.BgEffectDots, theme.Palette{Dark: true}, true, float32(math.NaN()), float32(math.Inf(-1)))
		})
	}, 160, 120)
	_ = tt.Image()
}

func TestLoadBackgroundImageCacheAndErrors(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "wall.png")
	writeTestPNG(t, pngPath, 64, 48, color.RGBA{R: 40, G: 120, B: 220, A: 255})

	bmp1, err := theme.LoadBackgroundImage(pngPath)
	if err != nil {
		t.Fatalf("LoadBackgroundImage(png) failed: %v", err)
	}
	if bmp1 == nil {
		t.Fatal("LoadBackgroundImage(png) returned nil bitmap")
	}
	w, h := bmp1.Size()
	if w != 64 || h != 48 {
		t.Fatalf("bitmap size = %dx%d, want 64x48", w, h)
	}

	// Second load of unchanged file must hit cache and return identical bitmap.
	bmp2, err := theme.LoadBackgroundImage(pngPath)
	if err != nil {
		t.Fatalf("second LoadBackgroundImage failed: %v", err)
	}
	if bmp2 != bmp1 {
		t.Fatal("expected cache hit returning same *ui.Bitmap pointer")
	}

	// Modifying the file on disk must invalidate the cache entry.
	writeTestPNG(t, pngPath, 80, 60, color.RGBA{R: 220, G: 60, B: 90, A: 255})
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(pngPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	bmp3, err := theme.LoadBackgroundImage(pngPath)
	if err != nil {
		t.Fatalf("LoadBackgroundImage after modify failed: %v", err)
	}
	if bmp3 == bmp1 {
		t.Fatal("expected cache invalidation after file modification")
	}
	if w3, h3 := bmp3.Size(); w3 != 80 || h3 != 60 {
		t.Fatalf("reloaded bitmap size = %dx%d, want 80x60", w3, h3)
	}

	// JPEG decoding also works cleanly.
	jpgPath := filepath.Join(dir, "wall.jpg")
	writeTestJPEG(t, jpgPath, 72, 54, color.RGBA{R: 90, G: 180, B: 110, A: 255})
	jpgBmp, err := theme.LoadBackgroundImage(jpgPath)
	if err != nil {
		t.Fatalf("LoadBackgroundImage(jpeg) failed: %v", err)
	}
	if jw, jh := jpgBmp.Size(); jw != 72 || jh != 54 {
		t.Fatalf("jpeg bitmap size = %dx%d, want 72x54", jw, jh)
	}

	// Concurrent reads/loads must be race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			target := pngPath
			if idx%2 == 1 {
				target = jpgPath
			}
			b, err := theme.LoadBackgroundImage(target)
			if err != nil || b == nil {
				t.Errorf("concurrent LoadBackgroundImage(%q) failed: %v", target, err)
			}
		}(i)
	}
	wg.Wait()

	// Error cases must return clear non-nil errors.
	if _, err := theme.LoadBackgroundImage(""); err == nil {
		t.Fatal("expected error for empty path")
	}
	if _, err := theme.LoadBackgroundImage(filepath.Join(dir, "missing.png")); err == nil {
		t.Fatal("expected error for missing file")
	}
	if _, err := theme.LoadBackgroundImage(dir); err == nil {
		t.Fatal("expected error for directory path")
	}
	badPath := filepath.Join(dir, "corrupt.png")
	if err := os.WriteFile(badPath, []byte("not a valid image"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := theme.LoadBackgroundImage(badPath); err == nil {
		t.Fatal("expected error for corrupt image file")
	}
}

func TestRenderBackgroundImageScrimAndFallback(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "bright.png")
	// Vivid magenta wallpaper makes scrim blending easy to measure cleanly.
	writeTestPNG(t, pngPath, 64, 64, color.RGBA{R: 240, G: 40, B: 200, A: 255})

	renderWithOpacity := func(dark bool, path string, opacity float32) *image.RGBA {
		tt := ui.NewTester(func() {
			pal := theme.ApplyTheme(dark, theme.AccentByName("Violet"))
			// TODO(mygo 1.0): .Background(pal.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(pal.Canvas)).Children(func() {
				theme.RenderBackgroundImage(path, opacity, pal)
			})
		}, 160, 120)
		return tt.Image()
	}

	// Dark mode: higher opacity reveals more wallpaper red channel than lower opacity,
	// while still preserving a readable dark canvas scrim (max opacity clamped to 0.85).
	lowDark := renderWithOpacity(true, pngPath, 0.20)
	highDark := renderWithOpacity(true, pngPath, 0.85)
	overDark := renderWithOpacity(true, pngPath, 1.50)

	lowPx := lowDark.RGBAAt(80, 60)
	highPx := highDark.RGBAAt(80, 60)
	overPx := overDark.RGBAAt(80, 60)

	if lowPx.R <= 12 {
		t.Fatalf("expected low-opacity dark wallpaper to blend visibly into canvas, got %+v", lowPx)
	}
	if highPx.R <= lowPx.R+40 {
		t.Fatalf("expected high-opacity dark wallpaper (%+v) to be noticeably stronger than low-opacity (%+v)", highPx, lowPx)
	}
	if overPx != highPx {
		t.Fatalf("expected opacity > 0.85 to clamp identically to 0.85: over=%+v high=%+v", overPx, highPx)
	}

	// Light mode: scrim blends wallpaper toward pure white canvas.
	lowLight := renderWithOpacity(false, pngPath, 0.15)
	highLight := renderWithOpacity(false, pngPath, 0.75)
	if lowLight.RGBAAt(80, 60).G <= highLight.RGBAAt(80, 60).G {
		t.Fatalf("expected light scrim at lower opacity (%+v) to stay brighter/closer to white than higher opacity (%+v)",
			lowLight.RGBAAt(80, 60), highLight.RGBAAt(80, 60))
	}

	// Missing/empty path must degrade safely to pure canvas without crashing.
	missingDark := renderWithOpacity(true, filepath.Join(dir, "nope.png"), 0.5)
	wantCanvas := theme.DarkPalette(style.Color{}).Canvas
	gotCanvas := missingDark.RGBAAt(80, 60)
	if gotCanvas.R != wantCanvas.R || gotCanvas.G != wantCanvas.G || gotCanvas.B != wantCanvas.B {
		t.Fatalf("missing wallpaper pixel = %+v, want pure dark canvas %+v", gotCanvas, wantCanvas)
	}

	// Nil context must be a safe zero-element no-op.
	if el := theme.RenderBackgroundImage(nil, pngPath, 0.5, theme.DarkPalette(style.Color{})); el.Valid() {
		t.Fatal("expected invalid zero element when context is nil")
	}
}
