package thread

import (
	"fmt"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/theme"
)

// renderAnswersCard renders the questions that it asked, each with what the user
// answered.
func renderAnswersCard(key string, it protocol.TurnItem) {
	asked, _ := it.AskedCall()
	theme.CardSurface(ui.Column().Key(key), theme.Palette{}).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12, theme.Space16), mygostyle.Gap(theme.Space12)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("text.bubble", theme.IconRow, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
				theme.Label(theme.SmallStrong, chat.AnswersTitle(asked), theme.Roles.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.Grow(1))
				if status, tone := chat.AnswersStatus(asked); status != "" {
					theme.TonalChip(tone, status)
				}
			})
			for i, q := range asked.Asked {
				ui.Column().Key(fmt.Sprintf("%s-q%d", key, i)).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.Body, q.Question, theme.Roles.TextMuted)
					if text, ok := chat.AnswerText(q); ok {
						theme.Label(theme.BodyStrong, text, theme.Roles.Text)
					} else if !asked.Dismissed {
						theme.Label(theme.Body, text, theme.Roles.TextMuted)
					}
				})
			}
			if asked.Note != "" {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.Body, chat.AnswersNote, theme.Roles.TextMuted)
					theme.Label(theme.Body, asked.Note, theme.Roles.Text)
				})
			}
		})
}
