package theme

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Workspace canvas background effect identifiers.
const (
	BgEffectTide   = "tide"
	BgEffectColor  = "color"
	BgEffectNone   = "none"
	BgEffectWind   = "wind"
	BgEffectAurora = "aurora"
	BgEffectDots   = "dots"
	BgEffectStars  = "stars"
	BgEffectImage  = "image"

	// DefaultBgEffect is Glitched Nova's default workspace canvas background effect.
	DefaultBgEffect = BgEffectTide
)

// BackgroundEffectSpec describes a selectable workspace canvas background effect.
type BackgroundEffectSpec struct {
	ID          string
	Label       string
	Description string
}

var backgroundEffectCatalog = []BackgroundEffectSpec{
	{ID: BgEffectTide, Label: "Tide", Description: "A ribbon of light on Home that responds to typing"},
	{
		ID:          BgEffectWind,
		Label:       "Wind",
		Description: "Drifting character gusts that warm under your pointer",
	},
	{
		ID:          BgEffectColor,
		Label:       "Color",
		Description: "Clean solid theme canvas with zero visual distraction",
	},
	{
		ID:          BgEffectAurora,
		Label:       "Aurora",
		Description: "Northern-lights GPU aurora curtains with emerald, blue, and violet rays",
	},
	{
		ID:          BgEffectDots,
		Label:       "Dots",
		Description: "Subtle architectural dot matrix that brightens near your pointer",
	},
	{
		ID:          BgEffectStars,
		Label:       "Stars",
		Description: "Quiet twinkling starfield in dark mode and soft dust motes in light mode",
	},
	{
		ID:          BgEffectImage,
		Label:       "Image",
		Description: "Custom wallpaper image behind a readable canvas scrim",
	},
}

// BackgroundEffects returns the ordered catalog of selectable workspace canvas
// background effects.
func BackgroundEffects() []BackgroundEffectSpec {
	out := make([]BackgroundEffectSpec, len(backgroundEffectCatalog))
	copy(out, backgroundEffectCatalog)
	return out
}

// NormalizeBackgroundEffect resolves an effect string (case-insensitive) into a
// canonical background mode ID. BgEffectNone aliases cleanly to BgEffectColor,
// and empty or unrecognized values default to DefaultBgEffect.
func NormalizeBackgroundEffect(effect string) string {
	switch strings.ToLower(strings.TrimSpace(effect)) {
	case BgEffectTide:
		return BgEffectTide
	case BgEffectColor, BgEffectNone:
		return BgEffectColor
	case BgEffectWind:
		return BgEffectWind
	case BgEffectAurora:
		return BgEffectAurora
	case BgEffectDots:
		return BgEffectDots
	case BgEffectStars:
		return BgEffectStars
	case BgEffectImage:
		return BgEffectImage
	default:
		return DefaultBgEffect
	}
}

const (
	bgStaticPhaseSeconds float32 = 12.0
	bgEffectFPS          float32 = 30
	dotBaseSpacing       float32 = 28
	dotPointerRadius     float32 = 150
	dotMaxCount                  = 6000
	bgOpacityMin         float32 = 0.05
	bgOpacityMax         float32 = 0.85
)

var bgEpoch = time.Now()

// DrawBackgroundEffect paints one frame of the requested procedural canvas
// background effect (aurora, dots, or stars) into r using p. pointerX and
// pointerY are pointer coordinates in DIPs relative to r (pass negative values
// such as -1, -1 when the pointer is outside r).
//
// When reduceMotion is true (or the painter reports system ReduceMotion), a
// crisp static frame is drawn with no animation frames scheduled and false is
// returned. Non-procedural effects (color, none, wind, image) are no-ops
// returning false.
func DrawBackgroundEffect(p *ui.Painter, r ui.Rect, effect string, pal Palette, reduceMotion bool, pointerX, pointerY float32) (animating bool) {
	if p == nil || r.W <= 0 || r.H <= 0 {
		return false
	}

	kind := strings.ToLower(strings.TrimSpace(effect))
	switch kind {
	case BgEffectAurora, BgEffectDots, BgEffectStars:
	default:
		return false
	}

	pal = ensureBgPalette(pal)
	still := reduceMotion || p.Preferences().ReduceMotion
	t := bgStaticPhaseSeconds
	if !still {
		t = float32(p.Now().Sub(bgEpoch).Seconds())
	}

	p.Clip(r, 0, func() {
		switch kind {
		case BgEffectAurora:
			drawAuroraEffect(p, r, pal, t, still, pointerX, pointerY)
			animating = !still
		case BgEffectDots:
			drawDotsEffect(p, r, pal, pointerX, pointerY)
			animating = false
		case BgEffectStars:
			drawStarsEffect(p, r, pal, t)
			animating = !still
		}
	})

	if animating {
		p.AnimationFrameRate(bgEffectFPS)
	}
	return animating
}

func ensureBgPalette(pal Palette) Palette {
	if pal.Canvas == (s.Color{}) && pal.Text == (s.Color{}) && pal.Accent == (s.Color{}) {
		if pal.Dark {
			return DarkPalette(s.Color{})
		}
		return LightPalette(s.Color{})
	}
	if pal.Accent == (s.Color{}) {
		if pal.Dark {
			pal.Accent = DefaultDarkAccent
		} else {
			pal.Accent = DefaultLightAccent
		}
	}
	if pal.Text == (s.Color{}) {
		if pal.Dark {
			pal.Text = s.Hex("#ececf0")
		} else {
			pal.Text = s.Hex("#18181b")
		}
	}
	if pal.TextMuted == (s.Color{}) {
		if pal.Dark {
			pal.TextMuted = s.Hex("#8e8e98")
		} else {
			pal.TextMuted = s.Hex("#64646d")
		}
	}
	if pal.Canvas == (s.Color{}) {
		if pal.Dark {
			pal.Canvas = s.Hex("#0c0c0e")
		} else {
			pal.Canvas = s.Hex("#ffffff")
		}
	}
	return pal
}

func isValidPointer(px, py float32, r ui.Rect) bool {
	if math.IsNaN(float64(px)) || math.IsNaN(float64(py)) ||
		math.IsInf(float64(px), 0) || math.IsInf(float64(py), 0) {
		return false
	}
	return px >= 0 && py >= 0 && px <= r.W && py <= r.H
}

// drawAuroraEffect paints Rune-inspired GPU aurora curtains (with a software
// fallback on non-accelerated painters).
func drawAuroraEffect(p *ui.Painter, r ui.Rect, pal Palette, t float32, still bool, pointerX, pointerY float32) {
	drawRuneAuroraEffect(p, r, pal, t, still, pointerX, pointerY)
}

// drawDotsEffect paints a subtle architectural dot matrix with gentle radial
// brightening and accent tinting near the pointer.
func drawDotsEffect(p *ui.Painter, r ui.Rect, pal Palette, pointerX, pointerY float32) {
	spacing := dotBaseSpacing
	cols := max(int(r.W/spacing), 1)
	rows := max(int(r.H/spacing), 1)
	if cols*rows > dotMaxCount {
		scale := float32(math.Sqrt(float64(cols*rows) / float64(dotMaxCount)))
		spacing *= scale
		cols = max(int(r.W/spacing), 1)
		rows = max(int(r.H/spacing), 1)
	}

	startX := r.X + (r.W-float32(cols-1)*spacing)/2
	startY := r.Y + (r.H-float32(rows-1)*spacing)/2

	hasPtr := isValidPointer(pointerX, pointerY, r)
	var ptrX, ptrY float32
	if hasPtr {
		ptrX = r.X + pointerX
		ptrY = r.Y + pointerY
		haloAlpha := float32(0.055)
		if pal.Dark {
			haloAlpha = 0.075
		}
		DrawGlowDot(p, ptrX, ptrY, 130, pal.Accent, haloAlpha)
	}

	baseAlpha := float32(0.12)
	peakAlpha := float32(0.30)
	if pal.Dark {
		baseAlpha = 0.11
		peakAlpha = 0.34
	}
	baseColor := pal.Text.Alpha(baseAlpha)
	const baseSize float32 = 1.6

	vis := p.Visible()
	useVis := vis.W > 0 && vis.H > 0

	for row := range rows {
		y := startY + float32(row)*spacing
		if useVis && (y+3 < vis.Y || y-3 > vis.Y+vis.H) {
			continue
		}
		for col := range cols {
			x := startX + float32(col)*spacing
			if useVis && (x+3 < vis.X || x-3 > vis.X+vis.W) {
				continue
			}

			size := baseSize
			dotCol := baseColor
			if hasPtr {
				dx := x - ptrX
				dy := y - ptrY
				dist2 := dx*dx + dy*dy
				if dist2 < dotPointerRadius*dotPointerRadius {
					dist := float32(math.Sqrt(float64(dist2)))
					k := 1 - fxSmoothstep(0, dotPointerRadius, dist)
					size = baseSize + 0.75*k
					alpha := baseAlpha + (peakAlpha-baseAlpha)*k
					dotCol = pal.Text.Mix(pal.Accent, 0.75*k).Alpha(alpha)
				}
			}

			p.Fill(ui.Rect{
				X: x - size/2,
				Y: y - size/2,
				W: size,
				H: size,
			}, dotCol, size/2)
		}
	}
}

// drawStarsEffect paints a quiet deep-space twinkling starfield in dark mode
// and softly drifting sunlit dust motes in light mode.
func drawStarsEffect(p *ui.Painter, r ui.Rect, pal Palette, t float32) {
	area := r.W * r.H
	if pal.Dark {
		count := min(max(int(area/8500), 36), 140)
		coolWhite := s.Hex("#e2e8f0")
		accentTint := pal.Accent.Mix(s.Hex("#ffffff"), 0.55)
		warmWhite := s.Hex("#f5f0e6")

		for i := range count {
			u := fxHash(i, 1, 17)
			v := fxHash(i, 2, 17)
			tier := fxHash(i, 3, 17)
			freq := 0.35 + 0.65*fxHash(i, 4, 17)
			phase := fxHash(i, 5, 17) * 2 * math.Pi

			x := r.X + (0.02+0.96*u)*r.W
			y := r.Y + (0.02+0.96*v)*r.H

			tw := 0.5 + 0.5*float32(math.Sin(float64(t*freq+phase)))
			twMod := 0.45 + 0.55*tw

			var size, baseAlpha float32
			var col s.Color
			switch {
			case tier > 0.90:
				size = 2.0 + 0.5*fxHash(i, 6, 17)
				baseAlpha = 0.34
				col = accentTint
				haloR := 6.0 + 4.5*fxHash(i, 7, 17)
				DrawGlowDot(p, x, y, haloR, pal.Accent, 0.085*twMod+0.04)
			case tier > 0.65:
				size = 1.5 + 0.45*fxHash(i, 6, 17)
				baseAlpha = 0.28
				if i%2 == 0 {
					col = coolWhite
				} else {
					col = warmWhite
				}
			default:
				size = 1.0 + 0.4*fxHash(i, 6, 17)
				baseAlpha = 0.18
				col = coolWhite
			}

			alpha := baseAlpha * twMod
			p.Fill(ui.Rect{
				X: x - size/2,
				Y: y - size/2,
				W: size,
				H: size,
			}, col.Alpha(alpha), size/2)
		}
		return
	}

	// Light mode: quiet floating daylight dust motes.
	count := min(max(int(area/12000), 28), 90)
	moteNeutral := pal.TextMuted.Mix(pal.Accent, 0.25)
	moteAccent := pal.Accent.Mix(pal.TextMuted, 0.45)

	for i := range count {
		u := fxHash(i, 1, 31)
		v := fxHash(i, 2, 31)
		tier := fxHash(i, 3, 31)
		freq := 0.25 + 0.45*fxHash(i, 4, 31)
		phase := fxHash(i, 5, 31) * 2 * math.Pi

		// Gentle upward-diagonal drift wrapping cleanly inside r.
		driftX := (1.4 + 2.6*fxHash(i, 6, 31)) * t
		driftY := -(1.2 + 2.2*fxHash(i, 7, 31)) * t
		x := r.X + wrapFloat32(u*r.W+driftX, r.W)
		y := r.Y + wrapFloat32(v*r.H+driftY, r.H)

		breath := 0.55 + 0.45*float32(math.Sin(float64(t*freq+phase)))
		size := 1.7 + 1.3*tier
		baseAlpha := 0.10 + 0.09*tier
		col := moteNeutral
		if i%3 == 0 {
			col = moteAccent
		}

		if tier > 0.72 {
			haloR := 5.5 + 3.5*fxHash(i, 8, 31)
			DrawGlowDot(p, x, y, haloR, col, 0.055*breath+0.035)
		}
		p.Fill(ui.Rect{
			X: x - size/2,
			Y: y - size/2,
			W: size,
			H: size,
		}, col.Alpha(baseAlpha*breath), size/2)
	}
}

func wrapFloat32(v, span float32) float32 {
	if span <= 0 {
		return 0
	}
	m := float32(math.Mod(float64(v), float64(span)))
	if m < 0 {
		m += span
	}
	return m
}

const (
	maxBackgroundImageBytes        = 64 << 20 // 64 MiB safety ceiling
	maxBackgroundImageSide         = 2560     // cap huge photos cleanly without enlarging smaller images
	maxBackgroundImageCacheEntries = 8
)

type bgImageCacheKey struct {
	path    string
	modNano int64
	size    int64
}

var (
	bgImageMu    sync.RWMutex
	bgImageCache = map[bgImageCacheKey]*ui.Bitmap{}
	bgImageOrder []bgImageCacheKey
)

// LoadBackgroundImage loads and caches a user wallpaper image from path (PNG,
// JPEG, WebP, GIF, or BMP). Cached entries are keyed by (path, mtime, size) so
// editing or replacing a wallpaper file on disk reloads it automatically.
func LoadBackgroundImage(path string) (*ui.Bitmap, error) {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return nil, errors.New("background image path is empty")
	}
	if strings.HasPrefix(clean, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			clean = filepath.Join(home, clean[2:])
		}
	}
	clean = filepath.Clean(clean)

	info, err := os.Stat(clean)
	if err != nil {
		return nil, fmt.Errorf("read background image %q: %w", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("background image %q is a directory", path)
	}
	if info.Size() <= 0 {
		return nil, fmt.Errorf("background image %q is empty", path)
	}
	if info.Size() > maxBackgroundImageBytes {
		return nil, fmt.Errorf("background image %q exceeds %d MiB limit", path, maxBackgroundImageBytes>>20)
	}

	key := bgImageCacheKey{
		path:    clean,
		modNano: info.ModTime().UnixNano(),
		size:    info.Size(),
	}

	bgImageMu.RLock()
	if cached := bgImageCache[key]; cached != nil {
		bgImageMu.RUnlock()
		return cached, nil
	}
	bgImageMu.RUnlock()

	data, err := os.ReadFile(clean)
	if err != nil {
		return nil, fmt.Errorf("read background image %q: %w", path, err)
	}

	bmp, err := decodeBackgroundBitmap(data)
	if err != nil {
		return nil, fmt.Errorf("decode background image %q: %w", path, err)
	}

	bgImageMu.Lock()
	defer bgImageMu.Unlock()
	if existing := bgImageCache[key]; existing != nil {
		return existing, nil
	}
	// Evict any stale entries for the same file path.
	for i := len(bgImageOrder) - 1; i >= 0; i-- {
		k := bgImageOrder[i]
		if k.path == key.path {
			delete(bgImageCache, k)
			bgImageOrder = append(bgImageOrder[:i], bgImageOrder[i+1:]...)
		}
	}
	for len(bgImageOrder) >= maxBackgroundImageCacheEntries {
		oldest := bgImageOrder[0]
		delete(bgImageCache, oldest)
		bgImageOrder = bgImageOrder[1:]
	}
	bgImageCache[key] = bmp
	bgImageOrder = append(bgImageOrder, key)
	return bmp, nil
}

func decodeBackgroundBitmap(data []byte) (*ui.Bitmap, error) {
	bmp, err := ui.DecodeBitmapScaled(data, maxBackgroundImageSide)
	if err == nil && bmp != nil {
		return bmp, nil
	}
	img, _, fallbackErr := image.Decode(bytes.NewReader(data))
	if fallbackErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, fallbackErr
	}
	return ui.NewBitmap(img), nil
}

func clampBgOpacity(opacity float32) float32 {
	if math.IsNaN(float64(opacity)) || math.IsInf(float64(opacity), 0) {
		return bgOpacityMin
	}
	return min(max(opacity, bgOpacityMin), bgOpacityMax)
}

// RenderBackgroundImage renders the custom wallpaper image at path cover-fitted
// behind the workspace (Absolute, Fill, PassThrough) under a dark/light canvas
// scrim of pal.Canvas.Alpha(1 - clamp(opacity, 0.05, 0.85)) so chat text and
// the composer remain legible. If path is empty or unreadable, it returns a
// zero-size non-interactive no-op element.
func RenderBackgroundImage(path string, opacity float32, pal Palette) ui.Element {
	bmp, err := LoadBackgroundImage(path)
	if err != nil || bmp == nil {
		return ui.Box().Style(s.Position(s.Absolute), s.Width(0), s.Height(0)).PassThrough(true)
	}
	clamped := clampBgOpacity(opacity)
	return ui.Box().
		Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill), s.Overflow(s.Clip)).
		PassThrough(true).
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			canvas := pal.Canvas
			if canvas == (s.Color{}) {
				canvas = Current().Canvas
			}
			scrim := canvas.Alpha(1 - clamped)
			p.Clip(r, 0, func() {
				p.Image(bmp, r, ui.Cover)
				p.Fill(r, scrim, 0)
			})
		})
}
