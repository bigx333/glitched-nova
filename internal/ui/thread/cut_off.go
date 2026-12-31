package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderCutOffBanner says above the composer that a restart ended the last run.
func renderCutOffBanner(st *state.AppState, threadID string) {
	chat.CutOffNotice(st, threadID, func(text string, button bool) {
		ui.Row().Key("cut-off-banner-"+threadID).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space8), s.Radius(theme.CardRadius), s.Align(s.Center),
				s.Background(func() s.Color { return theme.Current().Tone(theme.ToneNeutral).Soft })).
			Children(func() {
				theme.Icon("arrow.clockwise", theme.IconControl, s.Palette.TextMuted).Style(s.NoShrink(true))
				theme.Body.Apply(ui.Text(text)).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0),
					s.TextColor(func() s.Color { return theme.Current().Tone(theme.ToneNeutral).Ink }))
				if !button {
					return
				}
				theme.Button("cut-off-continue-"+threadID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: chat.Continue}).
					OnClick(func() { chat.ContinueCutOff(st, st.RunBackend, threadID) })
			})
	})
}
