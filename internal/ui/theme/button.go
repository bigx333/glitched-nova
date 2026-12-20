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

// buttonFace is the resolved look of a variant in one palette.
type buttonFace struct {
	bg, hover, pressed s.Color
	fg, fgHover        s.Color
	border             s.Color
	raised             bool // top highlight, hover glow and press scale
}

func buttonFaceOf(p Palette, v ButtonVariant) buttonFace {
	switch v {
	case ButtonPrimary:
		return buttonFace{bg: p.Accent, hover: p.AccentHover, pressed: p.AccentPressed, fg: p.AccentText, fgHover: p.AccentText, raised: true}
	case ButtonGhost:
		return buttonFace{hover: p.Hover, pressed: p.SurfacePressed, fg: p.TextSecondary, fgHover: p.Text}
	case ButtonDanger:
		return buttonFace{hover: p.DangerSoft, pressed: p.Danger.Alpha(0.2), fg: p.DangerInk, fgHover: p.DangerInk}
	case ButtonDangerFilled:
		white := s.Hex("#ffffff")
		return buttonFace{bg: p.DangerDeep, hover: p.DangerDeep.Mix(white, 0.10), pressed: p.DangerDeep.Mix(s.Hex("#000000"), 0.12), fg: white, fgHover: white, raised: true}
	case ButtonDangerCharged:
		return buttonFace{bg: p.Card, hover: Over(p.DangerSoft, p.Card), pressed: Over(p.Danger.Alpha(0.22), p.Card), fg: p.Text, fgHover: p.DangerInk, border: p.Border}
	}
	return buttonFace{bg: p.Card, hover: p.CardHover, pressed: Over(p.SurfacePressed, p.Card), fg: p.Text, fgHover: p.Text, border: p.Border}
}

// ButtonFrame builds a button of the given variant and size with no content,
// for a caller that lays out its own children. Children inherit the text
// style and color; attach OnClick on the result. A nil key keeps the positional
// identity.
func ButtonFrame(key any, variant ButtonVariant, size Size, active bool) ui.Element {
	b, _ := buttonFrame(key, variant, size, active)
	return b
}

func buttonFrame(key any, variant ButtonVariant, size Size, active bool) (ui.Element, s.Color) {
	sz := sizeTable[size]
	b := ui.ButtonBase()
	if key != nil {
		b.Key(key)
	}

	bgFn := func() s.Color {
		p := Current()
		if active {
			return p.Active
		}
		return buttonFaceOf(p, variant).bg
	}
	fgFn := func() s.Color {
		p := Current()
		if active {
			return p.Text
		}
		return buttonFaceOf(p, variant).fg
	}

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
		PressFade,
	}
	if hasBorder {
		attrs = append(attrs, s.BorderWidth(HairlineWidth), s.BorderColor(s.Palette.Border))
	}
	if raised {
		attrs = append(attrs, s.Radius(RowRadius), s.Shadow(s.BoxShadow{Y: 1, Color: s.RGBA(255, 255, 255, .42), Inset: true}, s.BoxShadow{Y: -1, Blur: 3, Color: s.RGBA(20, 17, 53, .13), Inset: true}))
		b.Draw(func(p *ui.Painter, r ui.Rect) {
			p.FillGradient(r, ui.LinearGradient{Angle: 155, From: s.RGBA(255, 255, 255, .20), To: s.RGBA(255, 255, 255, 0)}, RowRadius)
		})
	}

	// State attributes cannot take closures; use palette tokens so mounted
	// buttons follow Light/Dark and custom theme switches.
	var hoverBg, pressedBg, hoverFg, fgToken s.Color
	switch variant {
	case ButtonPrimary:
		hoverBg, pressedBg, hoverFg, fgToken = s.Palette.AccentHover, s.Palette.AccentPressed, s.Palette.AccentText, s.Palette.AccentText
	case ButtonGhost:
		hoverBg, pressedBg, hoverFg, fgToken = s.Palette.SurfaceHover, s.Palette.SurfacePressed, s.Palette.Text, s.Palette.TextMuted
	case ButtonDanger:
		hoverBg, pressedBg, hoverFg, fgToken = s.Palette.Danger.Alpha(0.12), s.Palette.Danger.Alpha(0.20), s.Palette.Danger, s.Palette.Danger
	case ButtonDangerFilled:
		white := s.Hex("#ffffff")
		p := ui.Untrack(Current)
		f := buttonFaceOf(p, variant)
		hoverBg, pressedBg, hoverFg, fgToken = f.hover, f.pressed, white, white
	case ButtonDangerCharged:
		hoverBg, pressedBg, hoverFg, fgToken = s.Palette.Danger.Alpha(0.12), s.Palette.Danger.Alpha(0.22), s.Palette.Danger, s.Palette.Text
	default:
		hoverBg, pressedBg, hoverFg, fgToken = s.Palette.SurfaceHover, s.Palette.SurfacePressed, s.Palette.Text, s.Palette.Text
	}
	if active {
		fgToken = s.Palette.Text
	}

	hoverAttrs := []s.Attr{s.Background(hoverBg), s.TextColor(hoverFg)}
	if raised && variant == ButtonPrimary {
		hoverAttrs = append(hoverAttrs, s.Shadow(
			s.BoxShadow{Y: 1, Color: s.RGBA(255, 255, 255, 0.18), Inset: true},
			s.BoxShadow{Y: 4, Blur: 14, Color: s.Palette.Accent.Alpha(0.32)},
		))
	}
	pressedAttrs := []s.Attr{s.Background(pressedBg), s.TextColor(hoverFg)}
	if raised && !ReduceMotion() {
		pressedAttrs = append(pressedAttrs, s.Scale(0.97))
	}
	attrs = append(attrs, s.Hover(hoverAttrs...), s.Pressed(pressedAttrs...))
	b.Style(attrs...)

	if variant == ButtonDangerCharged {
		dangerCharge(b, ui.Untrack(Current))
	}
	return b, fgToken
}

// Button builds a standard button from spec. Attach OnClick on the result.
func Button(key any, spec ButtonSpec) ui.Element {
	sz := sizeTable[spec.Size]
	b, fg := buttonFrame(key, spec.Variant, spec.Size, spec.Active)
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
		case spec.Icon == "matrix-allow" || spec.Icon == "matrix-deny":
			MatrixKey(spec.Icon[len("matrix-"):])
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
			Caption.Apply(ui.Text(hint)).Style(s.TextColor(fg.Alpha(0.7)), s.SingleLine(true))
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
