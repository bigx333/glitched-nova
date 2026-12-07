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
// style and color; ask Clicked on the result. A nil key keeps the positional
// identity.
func ButtonFrame(key any, variant ButtonVariant, size Size, active bool) ui.Element {
	b, _ := buttonFrame(key, variant, size, active)
	return b
}

func buttonFrame(key any, variant ButtonVariant, size Size, active bool) (ui.Element, s.Color) {
	c := ui.Current()
	p := Current()
	sz := sizeTable[size]
	face := buttonFaceOf(p, variant)
	if key != nil {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		c = c.Key(key)
	}
	// TODO(mygo 1.0): .Height(sz.height) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Padding(sz.padX) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Gap(sz.gap) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Gap(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	b := ui.ButtonBase().
		Style(s.Height(sz.height), s.Padding(0, sz.padX), s.Gap(sz.gap), s.Align(s.Center), s.Justify(s.Center), s.Radius(ControlRadius), s.Cursor(s.CursorPointer), s.NoShrink(true))
	sz.text.Apply(b)

	bg, fg := face.bg, face.fg
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	pressed, hovered := b.Pressed(), b.Hovered()
	switch {
	case pressed:
		bg, fg = face.pressed, face.fgHover
	case hovered:
		bg, fg = face.hover, face.fgHover
	case active:
		bg, fg = p.Active, p.Text
	}
	// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	b.Background(bg).TextColor(fg)
	if face.border.A > 0 {
		// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
		b.Border(HairlineWidth, face.border)
	}
	if face.raised {
		// TODO(mygo 1.0): .InsetShadow is an attribute now: put s.InsetShadow(…) in the element's Style, given a signal or a function of the state
		b.InsetShadow(0, 1, 0, 0, s.RGBA(255, 255, 255, 0.18))
		if hovered && !pressed && variant == ButtonPrimary {
			// TODO(mygo 1.0): .Shadow is an attribute now: put s.Shadow(…) in the element's Style, given a signal or a function of the state
			b.Shadow(0, 4, 14, 0, p.AccentGlow)
		}
		pressScale(b, pressed)
	}
	if variant == ButtonDangerCharged {
		dangerCharge(b, p, face, hovered, pressed)
	}
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	b.Transition(PressFade)
	return b, fg
}

// Button builds a standard button from spec. Ask Clicked on the result.
func Button(key any, spec ButtonSpec) ui.Element {
	sz := sizeTable[spec.Size]
	b, fg := buttonFrame(key, spec.Variant, spec.Size, spec.Active)
	if spec.Label == "" {
		b.Width(sz.height).Padding(0)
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
			// TODO(mygo 1.0): .TextColor(fg.Alpha(0.7)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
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
func GhostButton(key any, p Palette, active bool) ui.Element {
	if p.Text == (s.Color{}) {
		p = Current()
	}
	// TODO(mygo 1.0): .TextColor(p.TextSecondary) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	b := ui.ButtonBase().Key(key).
		Style(s.Gap(Space6), s.Align(s.Center), s.Justify(s.Start), s.Padding(5, Space8), s.Radius(ControlRadius), s.TextColor(p.TextSecondary), s.Background(s.Transparent), s.Cursor(s.CursorPointer)).
		Transition(HoverFade)
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case active:
		// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(p.Active).TextColor(p.Text)
	case b.Pressed():
		// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(p.SurfacePressed).TextColor(p.Text)
	case b.Hovered():
		// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(p.Hover).TextColor(p.Text)
	}
	return b
}
