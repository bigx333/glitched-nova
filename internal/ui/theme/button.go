package theme

import "github.com/egoist/mygo/ui"

// ButtonVariant is the closed set of button looks. A view has one
// ButtonPrimary; everything else is secondary or ghost.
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
	bg, hover, pressed ui.Color
	fg, fgHover        ui.Color
	border             ui.Color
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
		white := ui.Hex("#ffffff")
		return buttonFace{bg: p.DangerDeep, hover: p.DangerDeep.Mix(white, 0.10), pressed: p.DangerDeep.Mix(ui.Hex("#000000"), 0.12), fg: white, fgHover: white, raised: true}
	case ButtonDangerCharged:
		return buttonFace{bg: p.Card, hover: Over(p.DangerSoft, p.Card), pressed: Over(p.Danger.Alpha(0.22), p.Card), fg: p.Text, fgHover: p.DangerInk, border: p.Border}
	}
	return buttonFace{bg: p.Card, hover: p.CardHover, pressed: Over(p.SurfacePressed, p.Card), fg: p.Text, fgHover: p.Text, border: p.Border}
}

// ButtonFrame builds a button of the given variant and size with no content,
// for a caller that lays out its own children. Children inherit the text
// style and color; ask Clicked on the result. A nil key keeps the positional
// identity.
func ButtonFrame(c *ui.Context, key any, variant ButtonVariant, size Size, active bool) ui.Element {
	b, _ := buttonFrame(c, key, variant, size, active)
	return b
}

func buttonFrame(c *ui.Context, key any, variant ButtonVariant, size Size, active bool) (ui.Element, ui.Color) {
	p := Current(c)
	sz := sizeTable[size]
	face := buttonFaceOf(p, variant)
	if key != nil {
		c = c.Key(key)
	}
	b := ui.ButtonBase(c).
		Height(sz.height).
		Padding(0, sz.padX).
		Gap(sz.gap).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Radius(ControlRadius).
		Cursor(ui.CursorPointer).
		Shrink(0)
	sz.text.Apply(b)

	bg, fg := face.bg, face.fg
	pressed, hovered := b.Pressed(), b.Hovered()
	switch {
	case pressed:
		bg, fg = face.pressed, face.fgHover
	case hovered:
		bg, fg = face.hover, face.fgHover
	case active:
		bg, fg = p.Active, p.Text
	}
	b.Background(bg).TextColor(fg)
	if face.border.A > 0 {
		b.Border(HairlineWidth, face.border)
	}
	if face.raised {
		b.InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.18))
		if hovered && !pressed && variant == ButtonPrimary {
			b.Shadow(0, 4, 14, 0, p.AccentGlow)
		}
		pressScale(c, b, pressed)
	}
	if variant == ButtonDangerCharged {
		dangerCharge(c, b, p, face, hovered, pressed)
	}
	b.Transition(PressFade)
	return b, fg
}

// Button builds a standard button from spec. Ask Clicked on the result.
func Button(c *ui.Context, key any, spec ButtonSpec) ui.Element {
	sz := sizeTable[spec.Size]
	b, fg := buttonFrame(c, key, spec.Variant, spec.Size, spec.Active)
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
			Spinner(c, sz.icon, fg)
		case spec.Icon != "":
			Icon(c, spec.Icon, sz.icon, fg)
		}
		if spec.Label != "" {
			ui.Text(c, spec.Label).SingleLine()
		}
		if len(spec.Keys) > 0 {
			hint := ""
			for _, k := range spec.Keys {
				hint += k
			}
			Caption.Apply(ui.Text(c, hint)).TextColor(fg.Alpha(0.7)).SingleLine()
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
func IconButton(c *ui.Context, sfName, tooltip string, active bool) ui.Element {
	return Button(c, nil, ButtonSpec{Variant: ButtonGhost, Icon: sfName, Tooltip: tooltip, Active: active})
}

// GhostButton builds a ghost button frame with free-form content, kept for
// existing callers. New code uses Button or ButtonFrame.
func GhostButton(c *ui.Context, key any, p Palette, active bool) ui.Element {
	if p.Text == (ui.Color{}) {
		p = Current(c)
	}
	b := ui.ButtonBase(c.Key(key)).
		Gap(Space6).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Padding(5, Space8).
		Radius(ControlRadius).
		TextColor(p.TextSecondary).
		Background(ui.Transparent).
		Cursor(ui.CursorPointer).
		Transition(HoverFade)
	switch {
	case active:
		b.Background(p.Active).TextColor(p.Text)
	case b.Pressed():
		b.Background(p.SurfacePressed).TextColor(p.Text)
	case b.Hovered():
		b.Background(p.Hover).TextColor(p.Text)
	}
	return b
}
