package theme

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Role is a color of the theme by what it is for. What takes one, as Icon does,
// keeps to the theme as it changes. A style.Color read from a Palette stays that
// of the theme there was.
type Role func(Palette) style.Color

// Roles are the colors of a Palette for text, icons and what is behind them,
// under its names.
var Roles = struct {
	Text, TextSecondary, TextMuted, TextFaint, TextLink Role
	AccentInk, AccentText, DangerInk, DiffAdd, DiffDel  Role
	Accent, Hover                                       Role
	Chrome, Panel, Card, Popover                        Role
}{
	Text:          func(p Palette) style.Color { return p.Text },
	TextSecondary: func(p Palette) style.Color { return p.TextSecondary },
	TextMuted:     func(p Palette) style.Color { return p.TextMuted },
	TextFaint:     func(p Palette) style.Color { return p.TextFaint },
	TextLink:      func(p Palette) style.Color { return p.TextLink },
	AccentInk:     func(p Palette) style.Color { return p.AccentInk },
	AccentText:    func(p Palette) style.Color { return p.AccentText },
	DangerInk:     func(p Palette) style.Color { return p.DangerInk },
	DiffAdd:       func(p Palette) style.Color { return p.DiffAdd },
	DiffDel:       func(p Palette) style.Color { return p.DiffDel },
	Accent:        func(p Palette) style.Color { return p.Accent },
	Hover:         func(p Palette) style.Color { return p.Hover },
	Chrome:        func(p Palette) style.Color { return p.Chrome },
	Panel:         func(p Palette) style.Color { return p.Panel },
	Card:          func(p Palette) style.Color { return p.Card },
	Popover:       func(p Palette) style.Color { return p.Popover },
}

// OnPopover keeps a text role legible on the current popover surface.
func OnPopover(ink Role) Role {
	return func(p Palette) style.Color {
		return ensureContrast(ink(p), p.Popover, ContrastText)
	}
}

// ToneInk is the ink of a tone, and ToneSolid its solid color.
func ToneInk(t Tone) Role   { return func(p Palette) style.Color { return p.Tone(t).Ink } }
func ToneSolid(t Tone) Role { return func(p Palette) style.Color { return p.Tone(t).Solid } }

// ColorOrRole is a fixed color, one of style.Palette, or a Role.
type ColorOrRole interface{ style.Color | Role }

// Follow returns a binding of col to the theme, or nil and col if it is a
// style.Color.
func Follow[C ColorOrRole](col C) (func() style.Color, style.Color) {
	switch col := any(col).(type) {
	case Role:
		if col != nil {
			c := ui.Current()
			return func() style.Color { return col(PaletteFromContext(c)) }, style.Color{}
		}
	case style.Color:
		return nil, col
	}
	return nil, style.Color{}
}
