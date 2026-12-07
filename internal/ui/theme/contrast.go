package theme

import (
	"math"

	"github.com/egoist/mygo/style"
)

// WCAG 2.x contrast thresholds the palette guarantees for its text ranks.
const (
	ContrastText  = 4.5 // Text, TextSecondary, TextMuted and every tone ink
	ContrastFaint = 3.0 // TextFaint
)

func linearChannel(v uint8) float64 {
	s := float64(v) / 255
	if s <= 0.04045 {
		return s / 12.92
	}
	return math.Pow((s+0.055)/1.055, 2.4)
}

// Luminance returns the WCAG relative luminance of col, ignoring its alpha.
func Luminance(col style.Color) float64 {
	return 0.2126*linearChannel(col.R) + 0.7152*linearChannel(col.G) + 0.0722*linearChannel(col.B)
}

// ContrastRatio returns the WCAG contrast ratio between two opaque colors,
// from 1 (identical) to 21 (black on white).
func ContrastRatio(a, b style.Color) float64 {
	la, lb := Luminance(a), Luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// Over composites a translucent color over an opaque base.
func Over(top, base style.Color) style.Color {
	a := float32(top.A) / 255
	mix := func(t, b uint8) uint8 { return uint8(float32(t)*a + float32(b)*(1-a) + 0.5) }
	return style.RGB(mix(top.R, base.R), mix(top.G, base.G), mix(top.B, base.B))
}

// ensureContrast walks fg toward the far pole (white on dark surfaces, black
// on light ones) until it reaches ratio against bg.
func ensureContrast(fg, bg style.Color, ratio float64) style.Color {
	pole := style.Hex("#000000")
	if Luminance(bg) < 0.18 {
		pole = style.Hex("#ffffff")
	}
	fg = opaque(fg)
	out := fg
	for step := 1; step <= 25 && ContrastRatio(out, bg) < ratio; step++ {
		out = fg.Mix(pole, float32(step)*0.04)
	}
	return out
}

func opaque(col style.Color) style.Color { return style.RGB(col.R, col.G, col.B) }

// chromatic reports whether col carries a hue, as opposed to a neutral gray.
func chromatic(col style.Color) bool {
	hi := max(col.R, col.G, col.B)
	lo := min(col.R, col.G, col.B)
	return int(hi)-int(lo) >= 28
}
