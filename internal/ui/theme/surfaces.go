package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// PanelSurface styles el as the content panel: one step above the chrome,
	// radius 12, a quiet edge, and a top highlight in dark or a soft shadow in
	// light.
)

// PanelSurface styles el as the content panel: one step above the chrome,
// radius 12, a quiet edge, and a top highlight in dark or a soft shadow in
// light.
func PanelSurface(el ui.Element, p Palette) ui.Element {
	live := p == (Palette{}) || p == ui.Untrack(Current)
	panelShadows := func(pal Palette) []s.BoxShadow {
		var sh []s.BoxShadow
		if pal.PanelHighlight.A > 0 {
			sh = append(sh, s.BoxShadow{X: 0, Y: 1, Blur: 0, Spread: 0, Color: pal.PanelHighlight, Inset: true})
		}
		if pal.PanelShadow.A > 0 {
			sh = append(sh, s.BoxShadow{X: 0, Y: 1, Blur: 2, Spread: 0, Color: pal.PanelShadow})
		}
		return sh
	}
	if live {
		return el.Style(
			s.Background(func() s.Color { return Current().Panel }),
			s.Radius(PanelRadius),
			s.BorderWidth(HairlineWidth),
			s.BorderColor(func() s.Color { return Current().PanelBorder }),
			s.Shadow(func() []s.BoxShadow { return panelShadows(Current()) }),
		)
	}
	return el.Style(
		s.Background(p.Panel),
		s.Radius(PanelRadius),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(p.PanelBorder),
		s.Shadow(panelShadows(p)),
	)
}

// CardSurface styles el as a card: card fill, radius 10, surface edge.
func CardSurface(el ui.Element, p Palette) ui.Element {
	if p == (Palette{}) || p == ui.Untrack(Current) {
		return el.Style(
			s.Dynamic(func() s.Attr {
				p := Current()
				return ui.GradientFill(ui.LinearGradient{Angle: 158, From: p.Card.Mix(p.Text, .024), To: p.Card})
			}),
			s.Radius(CardRadius),
			s.BorderWidth(HairlineWidth),
			s.BorderColor(func() s.Color { return Current().Border }),
		)
	}
	return el.Style(s.Background(p.Card), s.Radius(CardRadius), s.BorderWidth(HairlineWidth), s.BorderColor(p.Border))
}

// Card builds a column styled as a card. Add padding and children.
func Card() ui.Element {
	return CardSurface(ui.Column(), Palette{})
}

// CardButton builds a clickable card that lifts to CardHover under the
// pointer. Use OnClick on the result. A nil key keeps the positional identity.
func CardButton(key any) ui.Element {
	b := ui.ButtonBase()
	if key != nil {
		b.Key(key)
	}
	return b.Style(
		s.Align(s.Stretch),
		s.Justify(s.Start),
		s.Cursor(s.CursorPointer),
		s.Background(s.Palette.Surface),
		s.Radius(CardRadius),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(s.Palette.Border),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.BorderColor(s.Palette.BorderStrong)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
		HoverFade,
	)
}

// PopoverSurface styles el as a floating surface: menus, pickers, the
// "jump to latest" pill. Pair it with Enter(EnterPop).
func PopoverSurface(el ui.Element, p Palette) ui.Element {
	return floating(el, p, CardRadius+Space4)
}

// ModalSurface styles el as a modal or the command palette. Put p.Scrim
// behind it and pair it with Enter(EnterPop).
func ModalSurface(el ui.Element, p Palette) ui.Element {
	return floating(el, p, ModalRadius)
}

func floating(el ui.Element, p Palette, radius float32) ui.Element {
	floatingShadows := func(pal Palette) []s.BoxShadow {
		ambientBlur := float32(40)
		if pal.Dark {
			ambientBlur = 50
		}
		return []s.BoxShadow{
			{Inset: true, Y: 1, Color: pal.Text.Alpha(.09)},
			{X: 0, Y: 14, Blur: ambientBlur, Spread: 0, Color: pal.ShadowAmbient},
			{X: 0, Y: 2, Blur: 6, Spread: 0, Color: pal.ShadowKey},
		}
	}
	if p == (Palette{}) || p == ui.Untrack(Current) {
		return el.Material(overlayGlass{}).Style(
			s.Radius(radius),
			s.BorderWidth(HairlineWidth),
			s.BorderColor(func() s.Color { return Current().PopoverBorder }),
			s.Shadow(func() []s.BoxShadow { return floatingShadows(Current()) }),
		)
	}
	return el.Style(
		s.Background(p.Popover),
		s.Radius(radius),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(p.PopoverBorder),
		s.Shadow(floatingShadows(p)),
	)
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
