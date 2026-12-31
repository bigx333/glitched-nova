package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// ButtonVariant is the closed set of button looks. A view has one
	// ButtonPrimary; everything else is secondary or ghost.
)

type ButtonVariant uint8

const (
	// ButtonSecondary is a card-filled button with a surface edge.
	ButtonSecondary ButtonVariant = iota
	// ButtonPrimary is the accent-filled main action of a view.
	ButtonPrimary
	// ButtonGhost has no face until hovered. Toolbars and row actions.
	ButtonGhost
	// ButtonDanger is a ghost button with danger text.
	ButtonDanger
	// ButtonDangerFilled is the final confirm of a destructive action.
	ButtonDangerFilled
	// ButtonDangerCharged is a secondary button for an action that stops
	// something live, such as interrupting a running agent. It charges red
	// with a glitch flicker on hover and fires a strike on press.
	ButtonDangerCharged
)

// ButtonSpec describes a standard button: an optional icon, a label, and an
// optional trailing shortcut hint. With no Label it is a square icon button.
type ButtonSpec struct {
	Variant  ButtonVariant
	Size     Size
	Icon     string   // SF Symbol name
	Label    string   // also the accessible name
	Keys     []string // trailing shortcut hint, as "⌘", "↵"
	Tooltip  string
	Active   bool // a ghost button that is toggled on
	Loading  bool // a spinner takes the icon's place
	Disabled bool
}

// buttonFace holds the fills and label colors of one button.
type buttonFace struct {
	bg, hover, pressed                 s.Color
	fg, fgHover, fgPressed, fgDisabled s.Color
}

func buttonFaceOf(p Palette, v ButtonVariant, active bool, surface s.Color) buttonFace {
	f := buttonFace{bg: p.Card, hover: p.CardHover, pressed: Over(p.SurfacePressed, p.Card)}
	ink, hoverInk := p.Text, p.Text
	switch v {
	case ButtonPrimary:
		f.bg, f.hover, f.pressed = p.Accent, p.AccentHover, p.AccentPressed
		ink, hoverInk = p.AccentText, p.AccentText
	case ButtonGhost:
		f.bg, ink = s.Transparent, p.TextSecondary
	case ButtonDanger, ButtonDangerCharged:
		f.hover, hoverInk = p.DangerSoft, p.DangerInk
		if v == ButtonDanger {
			f.bg, ink, f.pressed = s.Transparent, p.DangerInk, p.Danger.Alpha(0.20)
		} else {
			f.pressed = p.Danger.Alpha(0.22)
		}
	case ButtonDangerFilled:
		white := s.Hex("#ffffff")
		f.bg = p.DangerDeep
		f.hover = ensureContrast(p.DangerDeep.Mix(white, 0.10), white, ContrastText)
		f.pressed = p.DangerDeep.Mix(s.Hex("#000000"), 0.12)
		ink, hoverInk = white, white
	}
	if active {
		f.bg, ink = p.Active, p.Text
	}
	f.fg = InkOn(ink, f.bg, surface)
	f.fgHover = InkOn(hoverInk, f.hover, surface)
	f.fgPressed = InkOn(hoverInk, f.pressed, surface)
	f.fgDisabled = InkOn(p.TextMuted, p.Hover, surface)
	return f
}

// ButtonFrame builds a button of the given variant and size with no content,
// for a caller that lays out its own children. Children inherit the text
// style and color; attach OnClick on the result. A nil key keeps the positional
// identity.
func ButtonFrame(key any, variant ButtonVariant, size Size, active bool) ui.Element {
	sz := sizeTable[size]
	b := ui.ButtonBase().DimDisabled(false)
	if key != nil {
		b.Key(key)
	}

	surface := ButtonSurface()
	face := func(p Palette) buttonFace { return buttonFaceOf(p, variant, active, surface(p)) }
	bgFn := func() s.Color { return face(Current()).bg }
	fgFn := func() s.Color { return face(Current()).fg }

	hasBorder := variant == ButtonSecondary || variant == ButtonDangerCharged
	raised := variant == ButtonPrimary || variant == ButtonDangerFilled

	attrs := []s.Attr{
		s.Height(sz.height),
		s.Padding(0, sz.padX),
		s.Gap(sz.gap),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ControlRadius),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		sz.text.StyleAttr(),
		s.Background(bgFn),
		s.TextColor(fgFn),
		// State attributes need concrete colors, resolved together on theme changes.
		s.Dynamic(func() s.Attr {
			p := Current()
			f := face(p)
			return s.Of(
				s.Hover(s.Background(f.hover), s.TextColor(f.fgHover)),
				s.Pressed(s.Background(f.pressed), s.TextColor(f.fgPressed)),
				s.Disabled(s.Background(p.Hover), s.TextColor(f.fgDisabled)),
			)
		}),
		PressFade,
	}
	if hasBorder {
		attrs = append(attrs, s.BorderWidth(HairlineWidth), s.BorderColor(s.Palette.Border))
	}
	if raised {
		attrs = append(attrs, s.Shadow(s.BoxShadow{Y: 1, Color: s.RGBA(255, 255, 255, 0.18), Inset: true}))
	}

	if variant == ButtonPrimary {
		attrs = append(attrs, s.Hover(s.Shadow(
			s.BoxShadow{Y: 1, Color: s.RGBA(255, 255, 255, 0.18), Inset: true},
			s.BoxShadow{Y: 4, Blur: 14, Color: s.Palette.Accent.Alpha(0.32)},
		)))
	}
	if raised && !ReduceMotion() {
		attrs = append(attrs, s.Pressed(s.Scale(0.97)))
	}
	b.Style(attrs...)

	if variant == ButtonDangerCharged {
		dangerCharge(b, ui.Untrack(Current))
	}
	return b
}

// Button builds a standard button from spec. Attach OnClick on the result.
func Button(key any, spec ButtonSpec) ui.Element {
	sz := sizeTable[spec.Size]
	b := ButtonFrame(key, spec.Variant, spec.Size, spec.Active)
	surface := ButtonSurface()
	var fg Role = func(p Palette) s.Color {
		f := buttonFaceOf(p, spec.Variant, spec.Active, surface(p))
		if spec.Disabled {
			return f.fgDisabled
		}
		return f.fg
	}
	if spec.Label == "" {
		b.Style(s.Width(sz.height), s.Padding(0))
	}
	if name := firstNonEmpty(spec.Label, spec.Tooltip); name != "" {
		b.Label(name)
	}
	if spec.Tooltip != "" {
		b.Tooltip(spec.Tooltip)
	}
	if spec.Disabled {
		b.Disabled(true)
	}
	b.Children(func() {
		switch {
		case spec.Loading:
			Spinner(sz.icon, fg)
		case spec.Icon != "":
			Icon(spec.Icon, sz.icon, fg)
		}
		if spec.Label != "" {
			ui.Text(spec.Label).Style(s.SingleLine(true))
		}
		if len(spec.Keys) > 0 {
			hint := ""
			for _, k := range spec.Keys {
				hint += k
			}
			Caption.Apply(ui.Text(hint)).Style(s.SingleLine(true))
		}
	})
	return b
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// IconButton builds a 28x28 ghost icon button with a tooltip and an active
// state, for toolbars and row actions.
func IconButton(sfName, tooltip string, active bool) ui.Element {
	return Button(nil, ButtonSpec{Variant: ButtonGhost, Icon: sfName, Tooltip: tooltip, Active: active})
}

// GhostButton builds a ghost button frame with free-form content, kept for
// existing callers. New code uses Button or ButtonFrame.
func GhostButton(key any, _ Palette, active bool) ui.Element {
	b := ui.ButtonBase()
	if key != nil {
		b.Key(key)
	}
	attrs := []s.Attr{
		s.Gap(Space6),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Padding(5, Space8),
		s.Radius(ControlRadius),
		s.Cursor(s.CursorPointer),
		HoverFade,
	}
	if active {
		attrs = append(attrs,
			s.Background(func() s.Color { return Current().Active }),
			s.TextColor(func() s.Color { return Current().Text }),
		)
	} else {
		attrs = append(attrs,
			s.Background(s.Transparent),
			s.TextColor(func() s.Color { return Current().TextSecondary }),
			s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
			s.Pressed(s.Background(s.Palette.SurfacePressed), s.TextColor(s.Palette.Text)),
		)
	}
	return b.Style(attrs...)
}
