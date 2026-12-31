package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderArchivedBanner says above the composer that the thread is archived.
func renderArchivedBanner(st *state.AppState, threadID string) {
	chat.ArchivedNotice(st, threadID, func() {
		ui.Row().Key("archived-banner-"+threadID).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space8), s.Radius(theme.CardRadius), s.Align(s.Center),
				s.Background(func() s.Color { return theme.Current().Tone(theme.ToneNeutral).Soft })).
			Children(func() {
				theme.Icon("tray.full", theme.IconControl, s.Palette.TextMuted).Style(s.NoShrink(true))
				theme.Body.Apply(ui.Text(chat.ArchivedTitle)).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0),
					s.TextColor(func() s.Color { return theme.Current().Tone(theme.ToneNeutral).Ink }))
				ui.DynamicOn(func() bool { return st.BringingBack(threadID) }, func(busy bool) {
					theme.Button("archived-banner-back-"+threadID, theme.ButtonSpec{
						Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: chat.Unarchive, Loading: busy, Disabled: busy,
					}).OnClick(func() { st.BringBack(threadID) })
				})
				theme.Button("archived-banner-delete-"+threadID, theme.ButtonSpec{
					Variant: theme.ButtonDanger, Size: theme.SizeCompact, Label: chat.Delete,
				}).OnClick(func() {
					th, _ := st.KnownThread(threadID)
					chat.ConfirmDelete(st, th, func(how protocol.ThreadDeleteParams) { deleteThread(st, th, threadID, how) })
				})
			})
	})
}
