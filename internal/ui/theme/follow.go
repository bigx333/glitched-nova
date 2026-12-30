package theme

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// inks are the colors of a Palette for text. Its solid hues aren't here: some are
// the same as an ink in one appearance only, so what they are can't be told.
var inks = []func(Palette) style.Color{
	func(p Palette) style.Color { return p.Text },
	func(p Palette) style.Color { return p.TextSecondary },
	func(p Palette) style.Color { return p.TextMuted },
	func(p Palette) style.Color { return p.TextFaint },
	func(p Palette) style.Color { return p.AccentInk },
	func(p Palette) style.Color { return p.AccentText },
	func(p Palette) style.Color { return p.SuccessInk },
	func(p Palette) style.Color { return p.WarningInk },
	func(p Palette) style.Color { return p.DangerInk },
	func(p Palette) style.Color { return p.InfoInk },
	func(p Palette) style.Color { return p.TextLink },
	func(p Palette) style.Color { return p.DiffAdd },
	func(p Palette) style.Color { return p.DiffDel },
}

// Follow returns a binding that keeps col, a text color read from a Palette, to
// the theme: it is that color of the palette there is. The one it was read from
// may be of the other appearance. Any other color stays as it is.
func Follow(col style.Color) func() style.Color {
	c := ui.Current()
	now := ui.Untrack(func() Palette { return PaletteFromContext(c) })
	ink := inkOf(col, now)
	if ink == nil {
		ink = inkOf(col, paletteOf(themeColors{dark: !now.Dark, accent: now.Accent}))
	}
	if ink == nil {
		return func() style.Color { return col }
	}
	return func() style.Color { return ink(PaletteFromContext(c)) }
}

// inkOf returns which of p's inks col is, or nil.
func inkOf(col style.Color, p Palette) func(Palette) style.Color {
	for _, ink := range inks {
		if ink(p) == col {
			return ink
		}
	}
	return nil
}
