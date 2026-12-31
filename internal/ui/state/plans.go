package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// PlanCard is a plan as a chat shows it, before and after the user's answer.
type PlanCard struct {
	protocol.PlanCall
	Request protocol.RuntimeRequest // that asks to carry it out, while it is open
	Waits   bool                    // for the user
}

// PlanCard returns the plan that the call itemID of a thread handed in.
func (s *AppState) PlanCard(threadID, itemID string) (PlanCard, bool) {
	items := s.ActiveTurnItems[threadID]
	i := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == itemID })
	if i < 0 {
		return PlanCard{}, false
	}
	return s.planCard(threadID, items[i])
}

func (s *AppState) planCard(threadID string, it protocol.TurnItem) (PlanCard, bool) {
	call, ok := it.PlanCall()
	if !ok {
		return PlanCard{}, false
	}
	card := PlanCard{PlanCall: call}
	reqs := s.ActiveRequests[threadID]
	i := slices.IndexFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.Plan() != "" && r.ToolCallID == it.ToolCallID })
	switch {
	case i >= 0 && reqs[i].Status == protocol.RequestStatusPending:
		card.Request, card.Waits = reqs[i], true
		card.Request.ThreadID = threadID
	case i >= 0 && reqs[i].Resolution != nil: // The hub's word on the call may still be on its way.
		card.Decision, card.Note = reqs[i].Resolution.Decision, reqs[i].Resolution.Note
	case call.Decision == "" && (it.Phase == protocol.TurnPhaseRunning || it.Phase == protocol.TurnPhaseForming):
		card.Waits = true // The request comes right after the plan.
	}
	return card, true
}

// planInChat reports whether the chat of threadID shows the plan of req, a
// request of its own, with the buttons that answer it.
func (s *AppState) planInChat(threadID string, req protocol.RuntimeRequest) bool {
	return req.ThreadID == threadID && req.Plan() != "" && slices.ContainsFunc(s.TurnItemsFor(threadID), func(it protocol.TurnItem) bool {
		_, ok := it.PlanCall()
		return ok && it.ToolCallID == req.ToolCallID
	})
}

// CardsAboveComposer are the requests of RequestsShownIn that get a card there:
// all but the plan that the chat itself shows.
func (s *AppState) CardsAboveComposer(threadID string) []protocol.RuntimeRequest {
	return slices.DeleteFunc(s.RequestsShownIn(threadID), func(r protocol.RuntimeRequest) bool { return s.planInChat(threadID, r) })
}

// OpenPlanKey returns the key of the request whose plan waits in the chat of
// threadID, or "".
func (s *AppState) OpenPlanKey(threadID string) string {
	for _, r := range s.RequestsShownIn(threadID) {
		if s.planInChat(threadID, r) {
			return r.Key()
		}
	}
	return ""
}

// AnswerPlan carries out the plan of req, or asks for changes if note isn't
// empty. An access that was just picked reaches the hub first, as the work goes
// on with it.
func (s *AppState) AnswerPlan(req protocol.RuntimeRequest, note string) {
	res := protocol.RuntimeRequestResolution{Decision: "allow"}
	if note = strings.TrimSpace(note); note != "" {
		res = protocol.RuntimeRequestResolution{Decision: "deny", Note: note}
	}
	epoch := s.HubEpoch()
	access := func() protocol.PermissionMode {
		if th, ok := s.KnownThread(req.ThreadID); ok {
			return s.ThreadAccess(th)
		}
		return ""
	}
	picked := access()
	s.AfterAccessPick(req.ThreadID, func(Backend) {
		if slices.ContainsFunc(s.ActiveRequests[req.ThreadID], func(r protocol.RuntimeRequest) bool {
			return r.ID == req.ID && r.Status != protocol.RequestStatusPending
		}) {
			return // Pressed twice while the access was on its way.
		}
		if s.HubEpoch() == epoch && (note != "" || access() == picked) { // The hub may have refused it, and said so.
			s.ResolveRequest(req, res)
		}
	})
}
