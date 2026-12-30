package mobile

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// renderContextButton shows how full the context of a thread is, below the
// composer. A tap opens the details.
func renderContextButton(st *state.AppState, s *Shell, threadID string) {
	meter := thread.ContextMeterOf(st, threadID, func() float32 { return 0 })
	btn := ui.Row().Key("mobile-context-btn").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true)).
		Role(ui.RoleButton).
		Label(func() string { return "Context " + meter().HeaderValue }).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.contextSheet.Set(true)
		})
	PressFill(btn, theme.Palette{}).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.NoShrink(true), style.Background(func() style.Color { return meter().Dot }))
		theme.Tabular(LabelBind(Meta, func() string { return meter().ShortLabel }, style.Color{})).
			Style(style.TextColor(func() style.Color { return meter().Ink }), style.SingleLine(true))
	})
}

// renderContextSheet shows what fills the context of the open chat, and lets
// the agent compact it.
func renderContextSheet(st *state.AppState, s *Shell) {
	size := ui.Current().Size()
	width := func() float32 { return max(size.Get().Width-2*ScreenMargin, 0) }
	Sheet(s.contextSheet, SheetSpec{Detents: []float32{0.78}, Title: "Context"}, func() {
		ui.DynamicOn(func() string {
			_ = s.track()
			_ = st.Track(state.DomainThreads)
			return s.currentChatThreadID(st)
		}, func(threadID string) {
			if threadID == "" {
				return
			}
			meter := thread.ContextMeterOf(st, threadID, width)
			ui.ScrollView().Key("mobile-context-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0)).Children(func() {
				sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin), style.Gap(12)).Children(func() {
					theme.Tabular(LabelBind(BodyStrong, func() string { return meter().HeaderValue }, style.Color{})).
						Style(style.TextColor(func() style.Color { return meter().Ink }))
					thread.ContextDetails(st, threadID, width, meter)
					Button("mobile-context-compact", ButtonSpec{Label: "Compact"}).Style(style.Width(style.Fill)).OnClick(func() {
						mygo.Haptics.Selection()
						s.contextSheet.Set(false)
						st.CompactThread(threadID, nil)
					})
				})
			})
		})
	})
}

// renderLimitNotice says above the composer that the thread's account is at a
// usage limit.
func renderLimitNotice(st *state.AppState, threadID string) {
	thread.LimitNotice(st, threadID, func(text string) {
		danger := theme.Current().Tone(theme.ToneDanger)
		ui.Column().Key("mobile-limit-"+threadID).Style(style.Width(style.Fill), style.Padding(4, 12, 2, 12), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(10, 12), style.Gap(8), style.Radius(RadiusControl), style.Align(style.Center), style.Background(danger.Soft)).
				Label(text).
				Children(func() {
					theme.Icon("exclamationmark.octagon", 16, danger.Solid).Style(style.NoShrink(true))
					Label(Body, text, danger.Ink).Style(style.Grow(1), style.Basis(0))
				})
		})
	})
}
