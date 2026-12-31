package mobile

import (
	"fmt"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/theme"
)

// renderAnswersCard draws the questions that it asked, each with what the user
// answered.
func renderAnswersCard(key string, it protocol.TurnItem) {
	asked, _ := it.AskedCall()
	box := ui.Column().Key("m-answers-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14), mygostyle.Gap(12), mygostyle.Radius(RadiusGroup))
	CardFill(box, theme.Palette{}).Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			theme.Icon("text.bubble", 18, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
			Label(MetaStrong, chat.AnswersTitle(asked), theme.Roles.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			if status, tone := chat.AnswersStatus(asked); status != "" {
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Label: status})
			}
		})
		for i, q := range asked.Asked {
			ui.Column().Key(fmt.Sprintf("m-answers-%s-q%d", key, i)).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
				Label(Body, q.Question, theme.Roles.TextMuted)
				if text, ok := chat.AnswerText(q); ok {
					Label(RowTitle, text, theme.Roles.Text)
				} else if !asked.Dismissed {
					Label(Body, text, theme.Roles.TextMuted)
				}
			})
		}
		if asked.Note != "" {
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
				Label(Body, chat.AnswersNote, theme.Roles.TextMuted)
				Label(Body, asked.Note, theme.Roles.Text)
			})
		}
	})
}
