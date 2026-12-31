package mobile

import (
	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"glitched-nova/internal/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderPlanCard draws the plan that the call itemID handed in, whole, with what
// answers it while it waits and what the user said to it afterwards.
func renderPlanCard(st *state.AppState, s *Shell, threadID, key, itemID string) {
	card := ui.NewMemoFunc(func() state.PlanCard {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadMessages(threadID)
		c, _ := st.PlanCard(threadID, itemID)
		return c
	}, func(a, b state.PlanCard) bool {
		return a.PlanCall == b.PlanCall && a.Waits == b.Waits && a.Request.ID == b.Request.ID
	})
	box := ui.Column().Key("m-plan-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14), mygostyle.Gap(12), mygostyle.Radius(RadiusGroup))
	CardFill(box, theme.Palette{}).Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			theme.Icon("doc.text", 18, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
			Label(RowTitle, chat.PlanTitle, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			ui.Dynamic(func() {
				label, tone := chat.PlanStatus(card.Get())
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Label: label})
			})
		})
		s.markdownView(func(o *markdown.Options) {
			s.find.Mark(markdown.View(func() string { return card.Get().Plan }, o).Key("m-plan-md-"+key).Style(mygostyle.Width(mygostyle.Fill)), itemID, chat.FindText)
		})
		ui.DynamicOn(func() string { return card.Get().Note }, func(note string) {
			if note == "" {
				return
			}
			ui.Column().Key("m-plan-note-"+key).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4), mygostyle.Padding(10, 12), mygostyle.Radius(RadiusChip),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().Hover })).
				Children(func() {
					Label(Meta, chat.PlanYouAsked, theme.Roles.TextMuted)
					s.find.Mark(Label(Body, note, theme.Roles.Text), itemID, chat.FindNote)
				})
		})
		ui.DynamicOn(func() string { return card.Get().Request.ID }, func(id string) {
			if id != "" {
				guard := chat.NewCardGuard()
				guard.Show(id)
				renderPlanAnswer(st, guard, ui.Untrack(card.Get).Request)
			}
		})
	})
}

// renderPlanAnswer draws the field for changes and the button that sends them or
// has the plan carried out.
func renderPlanAnswer(st *state.AppState, guard *chat.CardGuard, req protocol.RuntimeRequest) {
	key, changes := req.Key(), chat.PlanChanges(st, req)
	ui.Column().Key("m-plan-answer-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10)).Children(func() {
		area := textBox("m-plan-changes-"+key, changes, chat.PlanChangesHint, chat.PlanChangesName, 2, 6)
		area.Style(mygostyle.Background(func() mygostyle.Color { return theme.Current().Panel }))
		ui.DynamicOn(func() string { return chat.PlanAction(changes, area) }, func(action string) {
			guard.Button(Button("m-plan-go-"+key, ButtonSpec{Variant: ButtonPrimary, Label: action}), func() {
				mygo.Haptics.Selection()
				chat.SubmitPlanAnswer(st, req, area, action)
			}).Style(mygostyle.Width(mygostyle.Fill))
		})
	})
}

// renderPlanTakeover draws the plan of a crew thread in its Captain's chat.
func renderPlanTakeover(st *state.AppState, s *Shell, guard *chat.CardGuard, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	takeoverCard(st, s, "plan-card-"+req.Key(), p, threadID, req, func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			takeoverTitle(chat.PlanTitle).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
		})
		s.markdownView(func(o *markdown.Options) {
			markdown.View(req.Plan(), o).Key("m-plan-md-" + req.Key()).Style(mygostyle.Width(mygostyle.Fill))
		})
		renderPlanAnswer(st, guard, req)
	})
}
