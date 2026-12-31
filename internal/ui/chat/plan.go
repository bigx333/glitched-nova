package chat

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// What the card of a plan says, on the desktop and on the phone.
const (
	PlanTitle       = "Plan"
	PlanCarryOut    = "Carry out plan"
	PlanAskChanges  = "Ask for changes"
	PlanChangesHint = "What should change? Leave empty to carry out the plan as it is"
	PlanChangesName = "Changes to the plan" // the field's accessible name
	PlanYouAsked    = "You asked for changes"
	PlanAccessName  = "Access for this plan"
)

// PlanStatus says in a word what has become of a plan.
func PlanStatus(p state.PlanCard) (string, theme.Tone) {
	switch {
	case p.Waits:
		return "Ready", theme.ToneWarning
	case p.Problem != "":
		return "Not started", theme.ToneDanger
	case protocol.Allows(p.Decision):
		return "Approved", theme.ToneSuccess
	case p.Note != "":
		return "Changes requested", theme.ToneInfo
	case p.Decision != "":
		return "Not approved", theme.ToneNeutral
	}
	return "Not answered", theme.ToneNeutral
}

// PlanChanges is what the user writes in the field of the plan of req. It stays
// while the chat is left.
func PlanChanges(st *state.AppState, req protocol.RuntimeRequest) *ui.Signal[string] {
	return st.MessageEdits(req.ThreadID).Draft("plan/" + req.ID).Text
}

// PlanAction is what the button of a plan does now: with something in the
// field it sends that. It is reactive.
func PlanAction(changes *ui.Signal[string], area *ui.TextAreaElement) string {
	if area.Composing() || strings.TrimSpace(changes.Get()) != "" {
		return PlanAskChanges
	}
	return PlanCarryOut
}

// PlanAccess is state.AppState.PlanAccess for a view. It is reactive.
func PlanAccess(st *state.AppState, req protocol.RuntimeRequest) protocol.PermissionMode {
	st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
	mode, _ := st.PlanAccess(req)
	return mode
}

// PlanAccessShown reports whether the card of req names the access: if the hub
// takes one with the answer, and the button carries out the plan. It is reactive.
func PlanAccessShown(st *state.AppState, req protocol.RuntimeRequest, changes *ui.Signal[string], area *ui.TextAreaElement) bool {
	st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
	_, ok := st.PlanAccess(req)
	return ok && PlanAction(changes, area) == PlanCarryOut
}

// SubmitPlanAnswer keeps a press to the action that was shown. In
// particular, a composition that commits only spaces must never turn
// "Ask for changes" into approval.
func SubmitPlanAnswer(st *state.AppState, req protocol.RuntimeRequest, area *ui.TextAreaElement, action string) {
	if area.Composing() {
		ui.Current().Blur()
	}
	changes := PlanChanges(st, req)
	if PlanAction(changes, area) == action {
		st.AnswerPlan(req, changes.Peek())
	}
}
