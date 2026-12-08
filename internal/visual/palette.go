package visual

import "math"

// TokenNames lists every semantic tone token accepted by declarative widgets.
var TokenNames = []string{
	"default",
	"text",
	"muted",
	"faint",
	"accent",
	"success",
	"warning",
	"danger",
	"chart1",
	"chart2",
	"chart3",
	"chart4",
	"chart5",
	"chart6",
}

var validToneSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(TokenNames))
	for _, name := range TokenNames {
		m[name] = struct{}{}
	}
	return m
}()

// ValidTone reports whether tone is a recognized semantic tone token.
func ValidTone(tone string) bool {
	_, ok := validToneSet[tone]
	return ok
}

// Curated 6-hue chart series pools in order: teal, amber, rose, violet, emerald, sky.
var (
	curatedDarkChartColors = [6]RGB{
		{R: 0x2d, G: 0xd4, B: 0xbf}, // teal
		{R: 0xfb, G: 0xbf, B: 0x24}, // amber
		{R: 0xfb, G: 0x71, B: 0x85}, // rose
		{R: 0xa7, G: 0x8b, B: 0xfa}, // violet
		{R: 0x34, G: 0xd3, B: 0x99}, // emerald
		{R: 0x38, G: 0xbd, B: 0xf8}, // sky
	}
	curatedLightChartColors = [6]RGB{
		{R: 0x0d, G: 0x94, B: 0x88}, // teal
		{R: 0xd9, G: 0x77, B: 0x06}, // amber
		{R: 0xe1, G: 0x1d, B: 0x48}, // rose
		{R: 0x7c, G: 0x3a, B: 0xed}, // violet
		{R: 0x05, G: 0x96, B: 0x69}, // emerald
		{R: 0x02, G: 0x84, B: 0xc7}, // sky
	}
)

// ContrastRatio computes the WCAG 2.1 contrast ratio between two sRGB colors in [1, 21].
func ContrastRatio(a, b RGB) float64 {
	la := relativeLuminance(a)
	lb := relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// EnsureContrast nudges fg toward white on dark backgrounds or black on light
// backgrounds until its WCAG contrast ratio against bg is at least minRatio.
func EnsureContrast(fg, bg RGB, minRatio float64) RGB {
	if minRatio <= 1 || ContrastRatio(fg, bg) >= minRatio {
		return fg
	}
	// WCAG luminance midpoint where contrast with black equals contrast with white.
	const midpoint = 0.17912878474779204
	target := RGB{R: 0, G: 0, B: 0}
	if relativeLuminance(bg) < midpoint {
		target = RGB{R: 255, G: 255, B: 255}
	}
	if ContrastRatio(target, bg) < minRatio {
		return target
	}
	const steps = 255
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		cand := blendRGB(fg, target, t)
		if ContrastRatio(cand, bg) >= minRatio {
			return cand
		}
	}
	return target
}

// ChartPalette derives a 6-color accent-aware chart palette against bg.
// Slot 0 (chart1) is the contrast-adjusted accent; slots 1..5 (chart2..chart6)
// take 5 of 6 curated hues, dropping the hue closest in circular HSL angle to accent.
func ChartPalette(accent, bg RGB, dark bool) [6]RGB {
	const minChartContrast = 3.0
	var out [6]RGB
	out[0] = EnsureContrast(accent, bg, minChartContrast)

	pool := curatedLightChartColors
	if dark {
		pool = curatedDarkChartColors
	}

	accentHue := rgbHue(accent)
	dropIdx := 0
	bestDist := 361.0
	for i, c := range pool {
		d := circularHueDistance(accentHue, rgbHue(c))
		if d < bestDist {
			bestDist = d
			dropIdx = i
		}
	}

	slot := 1
	for i, c := range pool {
		if i == dropIdx {
			continue
		}
		out[slot] = EnsureContrast(c, bg, minChartContrast)
		slot++
	}
	return out
}

func relativeLuminance(c RGB) float64 {
	return 0.2126*linearizeChannel(c.R) +
		0.7152*linearizeChannel(c.G) +
		0.0722*linearizeChannel(c.B)
}

func linearizeChannel(v uint8) float64 {
	c := float64(v) / 255.0
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func blendRGB(a, b RGB, t float64) RGB {
	lerp := func(x, y uint8) uint8 {
		v := math.Round(float64(x) + (float64(y)-float64(x))*t)
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	return RGB{
		R: lerp(a.R, b.R),
		G: lerp(a.G, b.G),
		B: lerp(a.B, b.B),
	}
}

func rgbHue(c RGB) float64 {
	r := float64(c.R) / 255.0
	g := float64(c.G) / 255.0
	b := float64(c.B) / 255.0
	maxC := math.Max(r, math.Max(g, b))
	minC := math.Min(r, math.Min(g, b))
	delta := maxC - minC
	if delta == 0 {
		return 0
	}
	var h float64
	switch maxC {
	case r:
		h = math.Mod((g-b)/delta, 6)
	case g:
		h = (b-r)/delta + 2
	default:
		h = (r-g)/delta + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return h
}

func circularHueDistance(a, b float64) float64 {
	d := math.Abs(a - b)
	if d > 180 {
		return 360 - d
	}
	return d
}
