package state

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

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

// takesPlanAccess reports whether the hub and the thread's machine know of an
// access that goes with the answer to a plan. An older one ignores it.
func (s *AppState) takesPlanAccess(th *protocol.Thread) bool {
	for i, id := range []string{"", th.HostID} {
		if i > 0 && s.SameHost(id, "") {
			continue
		}
		h, ok := s.HostByID(id)
		if !ok || !slices.Contains(h.Capabilities, protocol.CapabilityPlanAccess) {
			return false
		}
	}
	return true
}

// PlanAccess is what the agent will carry out the plan of req with: what was
// picked on its card or else what the thread gets after plan mode. ok is false
// if the app can't know or say that, as with an older machine.
func (s *AppState) PlanAccess(req protocol.RuntimeRequest) (mode protocol.PermissionMode, ok bool) {
	th, known := s.KnownThread(req.ThreadID)
	if !known || !s.takesPlanAccess(th) {
		return "", false
	}
	if mode = s.ThreadAccess(th); mode == protocol.PermissionPlan {
		mode = th.AccessAfterPlan
	}
	mode = protocol.PermissionMode(cmp.Or(s.planPick(req).Get(), string(mode)))
	if mode == protocol.PermissionFullAccess && req.FullAccessProblem != "" {
		mode = protocol.PermissionAutoEdit
	}
	return mode, mode != "" && mode != protocol.PermissionPlan && mode.Valid()
}

// PickPlanAccess picks the access for the plan of req alone, until it is
// answered. The thread gets it only together with the answer.
func (s *AppState) PickPlanAccess(req protocol.RuntimeRequest, mode protocol.PermissionMode) {
	s.planPick(req).Set(string(mode))
	s.PlanProblem(req).Set("")
}

func (s *AppState) planPick(req protocol.RuntimeRequest) *ui.Signal[string] {
	return s.MessageEdits(req.ThreadID).Draft("plan-access/" + req.ID).Text
}

// PlanProblem is why the hub didn't have the plan of req carried out, or "".
func (s *AppState) PlanProblem(req protocol.RuntimeRequest) *ui.Signal[string] {
	return s.MessageEdits(req.ThreadID).Draft("plan-problem/" + req.ID).Text
}

// carryOutPlan sends the yes to the plan of req together with the access that
// its card shows. The thread's own setting has no part in it: if a change of
// that is still on its way, it goes first, whatever becomes of it, so that it
// can't come after the yes.
func (s *AppState) carryOutPlan(req protocol.RuntimeRequest, access protocol.PermissionMode) {
	res := protocol.RuntimeRequestResolution{Decision: "allow", Access: access}
	epoch, problem := s.HubEpoch(), s.PlanProblem(req)
	s.AfterAccessPick(req.ThreadID, func(Backend) {
		if s.HubEpoch() != epoch || s.answered(req) {
			return
		}
		problem.Set("")
		answer := s.AnswerParams(req.ThreadID, req.ID, res)
		takeBack := s.AnswerRequest(req.ThreadID, req.ID, protocol.RequestStatusResolved, res)
		hub, run := s.OnHub(s.RunBackend)
		run(0, func(ctx context.Context) error {
			return hub.ResolveRequest(ctx, answer)
		}, func(err error) {
			var refused *protocol.RPCError
			if errors.As(err, &refused) && (refused.Code == protocol.ErrCodePrecondition || refused.Code == protocol.ErrCodeUnsupported) {
				takeBack()
				problem.Set(refused.Message)
				return
			}
			s.AnswerDone(err, takeBack)
		})
	})
}

// answered reports whether req has an answer, as after a second press.
func (s *AppState) answered(req protocol.RuntimeRequest) bool {
	return slices.ContainsFunc(s.ActiveRequests[req.ThreadID], func(r protocol.RuntimeRequest) bool {
		return r.ID == req.ID && r.Status != protocol.RequestStatusPending
	})
}

// AnswerPlan carries out the plan of req with the access that its card shows, or
// asks for changes if note isn't empty. An older machine doesn't take an access
// with the answer. A change of the thread's then reaches it first, as the work
// goes on with that.
func (s *AppState) AnswerPlan(req protocol.RuntimeRequest, note string) {
	if strings.TrimSpace(note) == "" {
		if access, ok := s.PlanAccess(req); ok {
			s.carryOutPlan(req, access)
			return
		}
	}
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
		if s.answered(req) {
			return // Pressed twice while the access was on its way.
		}
		if s.HubEpoch() == epoch && (note != "" || access() == picked) { // The hub may have refused it, and said so.
			s.ResolveRequest(req, res)
		}
	})
}
