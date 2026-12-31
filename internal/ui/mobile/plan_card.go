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
	"glitched-nova/internal/ui/thread"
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
		ui.DynamicOn(func() string { return card.Get().Problem }, func(problem string) {
			if problem != "" {
				Label(Meta, problem, theme.Roles.DangerInk)
			}
		})
		ui.DynamicOn(func() string { return card.Get().Request.ID }, func(id string) {
			if id != "" {
				guard := chat.NewCardGuard()
				guard.Show(id)
				renderPlanAnswer(st, s, guard, ui.Untrack(card.Get).Request)
			}
		})
	})
}

// renderPlanAnswer draws the field for changes and the button that sends them or
// has the plan carried out.
func renderPlanAnswer(st *state.AppState, s *Shell, guard *chat.CardGuard, req protocol.RuntimeRequest) {
	key, changes := req.Key(), chat.PlanChanges(st, req)
	ui.Column().Key("m-plan-answer-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10)).Children(func() {
		area := textBox("m-plan-changes-"+key, changes, chat.PlanChangesHint, chat.PlanChangesName, 2, 6)
		area.Style(mygostyle.Background(func() mygostyle.Color { return theme.Current().Panel }))
		ui.DynamicOn(st.PlanProblem(req).Get, func(problem string) {
			if problem != "" {
				Label(Meta, problem, theme.Roles.DangerInk).Role(ui.RoleAlert)
			}
		})
		ui.Show(func() bool { return chat.PlanAccessShown(st, req, changes, area) }, func() { renderPlanAccess(st, s, req) })
		ui.DynamicOn(func() string { return chat.PlanAction(changes, area) }, func(action string) {
			guard.Button(Button("m-plan-go-"+key, ButtonSpec{Variant: ButtonPrimary, Label: action}), func() {
				mygo.Haptics.Selection()
				chat.SubmitPlanAnswer(st, req, area, action)
			}).Style(mygostyle.Width(mygostyle.Fill))
		})
	})
}

// renderPlanAccess draws what the plan of req is carried out with. A tap opens the
// sheet to pick another access for it.
func renderPlanAccess(st *state.AppState, s *Shell, req protocol.RuntimeRequest) {
	ui.DynamicOn(func() string { return thread.AccessLabel(chat.PlanAccess(st, req)) }, func(label string) {
		Button("m-plan-access-"+req.Key(), ButtonSpec{Variant: ButtonSecondary, Label: thread.AccessName + ": " + label, AccessLabel: chat.PlanAccessName + ": " + label}).
			Style(mygostyle.Width(mygostyle.Fill)).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.planAccess.of.Set(contextTarget{s.currentChatThreadID(st), st.HubEpoch()})
				s.planAccess.req.Set(&req)
				s.planAccess.open.Set(true)
			})
	})
}

// planAccessSheet picks the access for a plan. It isn't part of the plan's card,
// which the chat can draw anew at any time.
type planAccessSheet struct {
	open *ui.Signal[bool]
	of   *ui.Signal[contextTarget] // the chat that it was opened in
	req  *ui.Signal[*protocol.RuntimeRequest]
}

func newPlanAccessSheet() *planAccessSheet {
	return &planAccessSheet{open: ui.NewSignal(false), of: ui.NewSignal(contextTarget{}), req: ui.NewSignal[*protocol.RuntimeRequest](nil)}
}

func renderPlanAccessSheet(st *state.AppState, s *Shell) {
	sh := s.planAccess
	closeWhenLeft(st, s, sh.open, sh.of)
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	Sheet(s, sh.open, SheetSpec{
		DetentsFunc: func() []float32 {
			const height = sheetGrabberHeight + 48 + 3*76 + sheetScrollBottom // with descriptions of two lines
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Title: chat.PlanAccessName,
	}, func() {
		ui.ScrollView().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.DynamicOn(sh.req.Get, func(req *protocol.RuntimeRequest) {
					if req == nil {
						return
					}
					ui.DynamicOn(func() protocol.PermissionMode { return chat.PlanAccess(st, *req) }, func(now protocol.PermissionMode) {
						Group(func() {
							for _, o := range thread.AccessModes {
								desc, off := thread.PlanAccessDesc(*req, o)
								row := GroupRow("m-plan-access-"+string(o.Mode), GroupRowSpec{
									Leading: func() { accessTile(o.Mode) }, Title: o.Name, Subtitle: desc, Checked: now == o.Mode,
								})
								if off {
									row.Disabled(true)
									continue
								}
								row.OnClick(func() {
									mygo.Haptics.Selection()
									sh.open.Set(false)
									st.PickPlanAccess(*req, o.Mode)
								})
							}
						})
					})
				})
			})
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
		renderPlanAnswer(st, s, guard, req)
	})
}
