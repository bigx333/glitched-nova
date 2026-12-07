package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// PanelSurface styles el as the content panel: one step above the chrome,
	// radius 12, a quiet edge, and a top highlight in dark or a soft shadow in
	// light.
)

func PanelSurface(el ui.Element, p Palette) ui.Element {
	el.Background(p.Panel).Radius(PanelRadius).Border(HairlineWidth, p.PanelBorder)
	if p.PanelHighlight.A > 0 {
		el.InsetShadow(0, 1, 0, 0, p.PanelHighlight)
	}
	if p.PanelShadow.A > 0 {
		el.Shadow(0, 1, 2, 0, p.PanelShadow)
	}
	return el
}

// CardSurface styles el as a card: card fill, radius 10, surface edge.
func CardSurface(el ui.Element, p Palette) ui.Element {
	return el.Background(p.Card).Radius(CardRadius).Border(HairlineWidth, p.Border)
}

// Card builds a column styled as a card. Add padding and children.
func Card() ui.Element {
	return CardSurface(ui.Column(), Current())
}

// CardButton builds a clickable card that lifts to CardHover under the
// pointer. Ask Clicked on the result. A nil key keeps the positional identity.
func CardButton(key any) ui.Element {
	c := ui.Current()
	p := Current()
	if key != nil {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		c = c.Key(key)
	}
	b := ui.ButtonBase().
		Style(s.Align(s.Stretch), s.Justify(s.Start), s.Cursor(s.CursorPointer))
	CardSurface(b, p)
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case b.Pressed():
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(Over(p.SurfacePressed, p.Card))
	case b.Hovered():
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(p.CardHover).BorderColor(p.BorderStrong)
	}
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	return b.Transition(HoverFade)
}

// PopoverSurface styles el as a floating surface: menus, pickers, the
// "jump to latest" pill. Pair it with Enter(c, EnterPop).
func PopoverSurface(el ui.Element, p Palette) ui.Element {
	return floating(el, p, CardRadius)
}

// ModalSurface styles el as a modal or the command palette. Put p.Scrim
// behind it and pair it with Enter(c, EnterPop).
func ModalSurface(el ui.Element, p Palette) ui.Element {
	return floating(el, p, ModalRadius)
}

func floating(el ui.Element, p Palette, radius float32) ui.Element {
	el.Background(p.Popover).Radius(radius).Border(HairlineWidth, p.PopoverBorder)
	if p.Dark {
		return el.Shadow(0, 18, 50, 0, p.ShadowAmbient).Shadow(0, 2, 6, 0, p.ShadowKey)
	}
	return el.Shadow(0, 16, 40, 0, p.ShadowAmbient).Shadow(0, 2, 6, 0, p.ShadowKey)
}

// FocusRing gives a focusable element the accent ring: 1.5 wide, 70% accent,
// 1 outside its edge. Controls built on ButtonBase, Segmented and Field
// already have it from the theme; call this for a custom Focusable element,
// or with inset true for one inside a container that clips.
func FocusRing(el ui.Element, p Palette, inset bool) ui.Element {
	el.FocusRingColor(p.FocusRing)
	if inset {
		el.FocusRingOffset(-2)
	}
	return el
}
