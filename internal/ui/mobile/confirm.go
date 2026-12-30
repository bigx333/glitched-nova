package mobile

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// renderConfirmSheet asks the question in st.Modal, which the desktop shows in
// its GlobalModal. The sheet is as high as the question, up to 90% of the
// screen; a longer one scrolls above the buttons.
func renderConfirmSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	open := ui.NewSignal(false)
	// asked stays while the sheet goes down.
	asked := ui.NewSignal[*state.ModalState](nil)
	height := ui.NewSignal[float32](0)
	// ready is false while the question takes no yes yet.
	ready := ui.NewSignal(true)
	var yes time.Time // when the last question got its yes

	Sheet(s, open, SheetSpec{
		DetentsFunc: func() []float32 {
			h := max(window.Get().Height, 1)
			return []float32{min(max((sheetGrabberHeight+height.Get()+safe.Get().Bottom)/h, 0.1), 0.9)}
		},
		Label: "Confirm",
	}, func() {
		ui.DynamicOn(asked.Get, func(m *state.ModalState) {
			if m == nil {
				return
			}
			// answer closes the question, unless it has been answered already.
			answer := func(then func()) {
				if st.Modal != m {
					return
				}
				st.Modal = nil
				st.Touch(state.DomainModal)
				if then != nil {
					yes = c.Now()
					then()
				}
			}
			var text, buttons ui.Element
			scroll := ui.ScrollView().Key("mobile-confirm-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0))
			fadeMoreBelow(scroll)
			scroll.Children(func() {
				text = ui.Column().Style(style.Width(style.Fill), style.Padding(4, ScreenMargin, 0, ScreenMargin), style.Gap(8), style.NoShrink(true))
				text.Children(func() {
					Label(SheetTitle, m.Title, style.Color{}).Role(ui.RoleHeading).Level(1)
					if m.Body != "" {
						Label(Body, m.Body, style.Color{})
					}
				})
			})
			buttons = ui.Column().Style(style.Width(style.Fill), style.Padding(16, ScreenMargin, 12, ScreenMargin), style.Gap(8), style.NoShrink(true))
			buttons.Children(func() {
				variant := ButtonPrimary
				if m.Danger {
					variant = ButtonDangerFilled
				}
				ui.DynamicOn(ready.Get, func(ready bool) {
					Button("mobile-confirm-ok", ButtonSpec{Variant: variant, Label: nonEmpty(m.ConfirmLabel, "Confirm"), Disabled: !ready}).
						Style(style.Width(style.Fill)).OnClick(func() { answer(m.OnConfirm) })
					if m.AltLabel != "" {
						Button("mobile-confirm-alt", ButtonSpec{Variant: ButtonTonal, Label: m.AltLabel, Disabled: !ready}).
							Style(style.Width(style.Fill)).OnClick(func() { answer(m.OnAlt) })
					}
				})
				Button("mobile-confirm-cancel", ButtonSpec{Variant: ButtonGhost, Label: nonEmpty(m.CancelLabel, "Cancel")}).
					Style(style.Width(style.Fill)).OnClick(func() { answer(nil) })
			})
			textSize, buttonsSize := text.Size(), buttons.Size()
			ui.Watch(func() float32 { return textSize.Get().Height + buttonsSize.Get().Height }, func(h, _ float32) { height.Set(h) })
		})
	})

	// A tap outside, a drag down and back close the sheet: that is a no to
	// the question on it, not to one that waits.
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if m := asked.Peek(); !isOpen && m != nil && st.Modal == m {
			st.Modal = nil
			st.Touch(state.DomainModal)
		}
	})
	stop := func() {}
	ui.OnCleanup(func() { stop() })
	ui.Watch(func() *state.ModalState {
		_ = st.Track(state.DomainModal)
		return st.Modal
	}, func(m, _ *state.ModalState) {
		if m != nil {
			stop()
			// More taps on the last question must not say yes to one that
			// follows it, whose buttons are in the same place.
			follows := c.Now().Sub(yes) < confirmGuard
			ready.Set(!follows)
			if follows {
				stop = c.After(confirmGuard, func() { ready.Set(true) })
			}
			asked.Set(m)
		}
		open.Set(m != nil)
	})
}

// confirmGuard is how long a question that follows a yes takes none itself.
const confirmGuard = time.Second

// fadeMoreBelow fades the bottom edge of scroll while there is more below it,
// so that text cut between two lines does not read as all there is.
func fadeMoreBelow(scroll ui.Element) {
	sc := ui.NewScrollState()
	scroll.TrackScroll(sc)
	ui.Effect(func() {
		if sc.Y() >= sc.MaxY()-0.5 {
			scroll.Mask()
			return
		}
		black := style.RGB(0, 0, 0)
		scroll.Mask(ui.Mask{Image: ui.LinearGradient{
			Angle: 180,
			Stops: []ui.GradientStop{{Color: black, At: 0}, {Color: black, At: 1 - 2*edgeFade}, {Color: style.Transparent, At: 1}},
		}})
	})
}
