package thread

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// composerCardRadius is the composer card's corner, shared by Home and threads.
const composerCardRadius = theme.ModalRadius

// composerCardShadows returns the composer card's drop shadow + drag-over
// ring. While the composer holds focus (k fades it in), a soft accent glow
// lies under it, as its spectral edge thickens.
func composerCardShadows(pal func() theme.Palette, k func() float32, dragOver func() bool) []s.BoxShadow {
	p := pal()
	sh := []s.BoxShadow{
		{Y: 5, Blur: 15, Color: p.CardShadow},
		{Y: 1, Inset: true, Color: p.Text.Alpha(0.035)},
	}
	kv := k()
	if kv > 0.01 {
		sh = append(sh,
			s.BoxShadow{Y: 8, Blur: 30, Color: p.Accent.Alpha(0.18 * kv)},
		)
	} else if p.PanelShadow.A > 0 {
		sh = append(sh, s.BoxShadow{Y: 1, Blur: 2, Color: p.PanelShadow})
	}
	if dragOver != nil && dragOver() {
		sh = append(sh, s.BoxShadow{Spread: 2, Color: p.Accent.Alpha(0.5)})
	}
	return sh
}

// composerContour is the composer card's outline: the card steps in around
// the send button, which sits in its bottom right corner.
var composerContour = theme.NotchedContour(composerCardRadius, theme.Notch{
	Width:  composerNotchSize,
	Height: composerNotchSize,
	Radius: composerSendSize/2 + composerSendGap,
})

// renderComposerSurface paints the composer's card surface and edge along
// composerContour, with shadows.
func renderComposerSurface(pal func() theme.Palette, shadows func() []s.BoxShadow) {
	theme.ContourSurface(theme.ContourSpec{
		Outline: composerContour,
		Fill:    func() s.Color { return pal().Card },
		Border:  func() s.Color { p := pal(); return p.Border.Mix(p.TextMuted.Alpha(0.48), 0.3) },
		Shadows: shadows,
	})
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

const (
	composerSendGap   = theme.Space8                       // from the button to the card's edge around it
	composerSendInset = theme.HairlineWidth + theme.Space6 // from the button to the corner of the card's box
	composerNotchSize = composerSendSize + composerSendGap + composerSendInset
	// composerNotchRoom keeps the toolbar's last control clear of the notch,
	// measured inside the card's edge.
	composerNotchRoom = composerNotchSize - theme.HairlineWidth + theme.Space6
)

// composerStopGuard is how long after a click on Send the Stop that takes its
// place takes none.
const composerStopGuard = 700 * time.Millisecond

var composerSendAnim = ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut}
