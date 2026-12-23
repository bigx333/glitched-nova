package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// composerCardRadius is the composer card's corner, shared by Home and threads.
const composerCardRadius = theme.ModalRadius

// composerCardShadows returns the composer card's focus ring + drop shadow + drag-over ring.
func composerCardShadows(pal func() theme.Palette, k func() float32, dragOver func() bool) []s.BoxShadow {
	p := pal()
	sh := []s.BoxShadow{
		{Y: 5, Blur: 15, Color: p.CardShadow},
		{Y: 1, Inset: true, Color: p.Text.Alpha(0.035)},
	}
	kv := k()
	if kv > 0.01 {
		sh = append(sh,
			s.BoxShadow{Spread: 1, Color: p.Accent.Alpha(0.64 * kv)},
			s.BoxShadow{Y: 8, Blur: 30, Color: p.Accent.Alpha(0.11 * kv)},
		)
	} else if p.PanelShadow.A > 0 {
		sh = append(sh, s.BoxShadow{Y: 1, Blur: 2, Color: p.PanelShadow})
	}
	if dragOver != nil && dragOver() {
		sh = append(sh, s.BoxShadow{Spread: 2, Color: p.Accent.Alpha(0.5)})
	}
	return sh
}

// styleComposerCard gives the composer its card surface and edge. While the
// composer holds focus (k fades it in), the edge turns into an accent ring
// with a soft accent glow under it.
func styleComposerCard(el ui.Element, pal func() theme.Palette, k func() float32, dragOver func() bool) ui.Element {
	return el.Style(
		s.Radius(composerCardRadius),
		s.BorderWidth(theme.HairlineWidth),
		s.Background(func() s.Color { return pal().Card }),
		s.BorderColor(func() s.Color { p := pal(); return p.Border.Mix(p.TextMuted.Alpha(0.48), 0.3) }),
		s.Shadow(func() []s.BoxShadow { return composerCardShadows(pal, k, dragOver) }),
	)
}

// popoverPanel styles an attached picker panel: the popover surface with the
// pop entrance, scaled from the trigger.
func popoverPanel(panel ui.Element, p theme.Palette) ui.Element {
	return theme.PopoverSurface(panel, p).Style(s.Overflow(s.Clip), theme.Enter(theme.EnterPop))
}

// envControl builds a quiet ghost control for the row under the composer:
// Small text in TextMuted that lights to Text on hover. With menu false it
// is a read-only display without hover or chevron.
func envControl(key, iconName string, text func() string, label func() string, tooltip func() string, menu bool) ui.Element {
	c := ui.Current()
	var el ui.Element
	hovered := ui.NewSignal(false)
	pressed := ui.NewSignal(false)
	if menu {
		el = ui.ButtonBase().Key(key).Style(
			s.Cursor(s.CursorPointer),
			s.Background(s.Transparent),
			s.Dynamic(func() s.Attr {
				p := theme.PaletteFromContext(c)
				return s.Of(s.Hover(s.Background(p.Hover)), s.Pressed(s.Background(p.Active)))
			}),
			theme.HoverFade,
		).OnHover(hovered.Set).OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				pressed.Set(true)
			case ui.PointerRelease, ui.PointerCancel:
				pressed.Set(false)
			}
		})
	} else {
		el = ui.Row().Key(key).Role(ui.RoleGroup)
	}
	el.Style(
		s.Height(theme.SizeCompact.Height()),
		s.Padding(0, theme.Space6),
		s.Radius(theme.ControlRadius),
		s.Align(s.Center),
		s.Gap(theme.Space4),
		s.Shrink(1),
		s.MinWidth(0),
	)
	if label != nil {
		el.Label(label)
	}
	if tooltip != nil {
		el.Tooltip(tooltip)
	}
	fg := func() s.Color {
		p := theme.PaletteFromContext(c)
		if menu && (pressed.Get() || hovered.Get()) {
			return p.Text
		}
		return p.TextMuted
	}
	return el.Children(func() {
		ui.DynamicOn(func() bool { return menu && (pressed.Get() || hovered.Get()) }, func(lit bool) {
			col := s.Palette.TextMuted
			if lit {
				col = s.Palette.Text
			}
			theme.Icon(iconName, 12, col)
		})
		theme.Small.Apply(ui.Text(text)).Style(s.TextColor(fg), s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
		if menu {
			ui.Dynamic(func() {
				theme.Icon("chevron.down", 9, theme.PaletteFromContext(c).TextFaint)
			})
		}
	})
}

// The send and stop buttons are 30px circles; their color and press settle
// on the fast motion token.
const composerSendSize float32 = 30

var composerSendAnim = ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut}
