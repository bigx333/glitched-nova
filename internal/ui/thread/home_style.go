package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// composerCardRadius is the composer card's corner, shared by Home and threads.
const composerCardRadius = theme.ModalRadius

// styleComposerCard gives the composer its card surface and edge. While the
// composer holds focus (k fades it in), the edge turns into an accent ring
// with a soft accent glow under it.
func styleComposerCard(el ui.Element, p theme.Palette, k float32) ui.Element {
	el.Radius(composerCardRadius).Background(p.Card).Border(theme.HairlineWidth, p.Border)
	if k > 0.01 {
		el.Shadow(0, 0, 0, 1, p.Accent.Alpha(0.6*k)).Shadow(0, 8, 30, 0, p.Accent.Alpha(0.14*k))
	} else if p.PanelShadow.A > 0 {
		el.Shadow(0, 1, 2, 0, p.PanelShadow)
	}
	return el
}

// popoverPanel styles an attached picker panel: the popover surface with the
// pop entrance, scaled from the trigger.
func popoverPanel(panel ui.Element, p theme.Palette) ui.Element {
	return theme.PopoverSurface(panel, p).Clip().AttachedOrigin().Transition(theme.Enter(theme.EnterPop))
}

// envControl builds a quiet ghost control for the row under the composer:
// Small text in TextMuted that lights to Text on hover. With menu false it
// is a read-only display without hover or chevron.
func envControl(iconName, text, label, tooltip string, menu bool) ui.Element {
	p := theme.Current()
	var el ui.Element
	if menu {
		// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
		el = ui.ButtonBase().Style(s.Cursor(s.CursorPointer)).Transition(theme.HoverFade)
	} else {
		el = ui.Row().Role(ui.RoleGroup)
	}
	el.Height(theme.SizeCompact.Height()).
		Padding(0, theme.Space6).
		Radius(theme.ControlRadius).
		AlignItems(s.Center).
		Gap(theme.Space4).
		Shrink(1).
		MinWidth(0).
		Label(label)
	if tooltip != "" {
		el.Tooltip(tooltip)
	}
	fg := p.TextMuted
	switch {
	case menu && el.Pressed():
		el.Background(p.Active)
		fg = p.Text
	case menu && el.Hovered():
		el.Background(p.Hover)
		fg = p.Text
	default:
		el.Background(s.Transparent)
	}
	return el.Children(func() {
		theme.Icon(iconName, 12, fg)
		theme.Label(theme.Small, text, fg).SingleLine().Shrink(1).MinWidth(0)
		if menu {
			theme.Icon("chevron.down", 9, p.TextFaint)
		}
	})
}

// The send and stop buttons are 30px circles; their color and press settle
// on the fast motion token.
const composerSendSize float32 = 30

var composerSendAnim = ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut}
