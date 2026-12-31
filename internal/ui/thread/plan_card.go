package thread

import (
	"strings"
	"time"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"glitched-nova/internal/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderPlanCard renders the plan that the call itemID handed in, whole, with
// what answers it while it waits and what the user said to it afterwards.
func renderPlanCard(st *state.AppState, ts *chatViewState, threadID, key, itemID string) {
	card := ui.NewMemoFunc(func() state.PlanCard {
		st.Track(state.DomainThreads, state.DomainData)
		st.TrackThreadMessages(threadID)
		c, _ := st.PlanCard(threadID, itemID)
		return c
	}, func(a, b state.PlanCard) bool {
		return a.PlanCall == b.PlanCall && a.Waits == b.Waits && a.Request.ID == b.Request.ID
	})
	cardEl := ui.Column().Key(key)
	theme.CardSurface(cardEl, theme.Palette{}).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space16), mygostyle.Gap(theme.Space12)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("doc.text", theme.IconRow, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				theme.Label(theme.Title, chat.PlanTitle, mygostyle.Color{}).Style(mygostyle.SingleLine(true), mygostyle.Grow(1))
				ui.Dynamic(func() {
					label, tone := chat.PlanStatus(card.Get())
					theme.TonalChip(tone, label)
				})
			})
			chatMarkdown(ts, false, func(o *markdown.Options) {
				ts.mark(markdown.View(func() string { return card.Get().Plan }, o).Key(key+"-md").Style(mygostyle.Width(mygostyle.Fill)), itemID, chat.FindText)
			})
			ui.DynamicOn(func() string { return card.Get().Note }, func(note string) {
				if note == "" {
					return
				}
				ui.Column().Key(key+"-note").
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space4), mygostyle.Padding(theme.Space8, theme.Space12), mygostyle.Radius(theme.ControlRadius),
						mygostyle.Background(func() mygostyle.Color { return theme.Current().Hover })).
					Children(func() {
						theme.Label(theme.Small, chat.PlanYouAsked, mygostyle.Palette.TextMuted)
						ts.mark(theme.Label(theme.Body, note, mygostyle.Palette.Text), itemID, chat.FindNote)
					})
			})
			ui.DynamicOn(func() string { return card.Get().Request.ID }, func(id string) {
				if id != "" {
					guard := chat.NewCardGuard()
					guard.Answered = func(now time.Time) { st.CardAnswered(threadID, now, ui.Untrack(cardEl.FocusWithin)) }
					guard.Show(id)
					renderPlanAnswer(st, guard, ui.Untrack(card.Get).Request)
				}
			})
		})
}

// renderPlanAnswer renders the field for changes and the button that sends them
// or has the plan carried out.
func renderPlanAnswer(st *state.AppState, guard *chat.CardGuard, req protocol.RuntimeRequest) {
	key, changes := req.Key(), chat.PlanChanges(st, req)
	ui.Column().Key("plan-answer-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).Children(func() {
		area := ui.TextArea(changes).Lines(2, 8).Placeholder(chat.PlanChangesHint)
		field := area.Label(chat.PlanChangesName)
		// The key that sends a message asks for changes. Without any it does
		// nothing: only the button carries out the plan.
		field.OnKey(func(k ui.KeyEvent) bool {
			sends := k.Mods == 0 && !enterNewLine(st) || k.Mods == ui.Shift && enterNewLine(st)
			if k.Key != ui.KeyEnter || !sends || area.Composing() {
				return false
			}
			if strings.TrimSpace(changes.Peek()) != "" {
				st.AnswerPlan(req, changes.Peek())
			}
			return true
		})
		theme.Body.Apply(theme.FieldFrame(field.Key("plan-changes-"+key), theme.Palette{}, theme.SizeDefault)).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Auto), mygostyle.Padding(theme.Space8, theme.Space12))
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End)).Children(func() {
			ui.DynamicOn(func() string { return chat.PlanAction(changes, area) }, func(action string) {
				guard.Button(theme.Button("plan-go-"+key, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: action}),
					func() { chat.SubmitPlanAnswer(st, req, area, action) })
			})
		})
	})
}

// renderPlanTakeover renders the plan of a crew thread in its Captain's chat.
func renderPlanTakeover(st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	c := ui.Current()
	takeoverCard(st, "plan-card-"+req.Key(), threadID, req, func() {
		takeoverHeader(ts, req.Key(), "doc.text", chat.PlanTitle, nil)
		takeoverBody(st, threadID, "plan-scroll-"+req.Key(), 60, func() {
			ui.DynamicOn(func() theme.Palette { return threadPaletteCtx(c, st) }, func(p theme.Palette) {
				markdown.View(req.Plan(), buildMarkdownOptions(st, req.ThreadID, p, c, false)).
					Key("plan-md-" + req.Key()).Style(mygostyle.Width(mygostyle.Fill))
			})
		})
		renderPlanAnswer(st, ts.Guard, req)
	})
}
