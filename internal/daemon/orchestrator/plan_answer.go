package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// staysInPlan reports whether the thread may only read, whatever the user says
// to its plan: it works in the folder of the thread that started it.
func (e *Engine) staysInPlan(ctx context.Context, threadID string) (bool, error) {
	th, err := e.store.GetThread(ctx, threadID)
	return th.Subagent != nil && th.Subagent.Placement == protocol.SubagentPlacementShared, err
}

// waitsForPlan reports whether the agent waits for the answer to req, its plan.
// One that was stopped or is gone doesn't.
func (e *Engine) waitsForPlan(req protocol.RuntimeRequest) bool {
	as := e.liveSession(req.ThreadID)
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.stop == stopNothing && as.openRequests[req.ID].EndsPlan()
}

// checkPlanAccess refuses an access that doesn't go with the answer.
func checkPlanAccess(req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) error {
	switch {
	case res.Access == "":
		return nil
	case !req.EndsPlan() || !protocol.Allows(res.Decision):
		return fmt.Errorf("%w: only a yes to a plan takes an access", store.ErrInvalidInput)
	case !res.Access.Valid() || res.Access == protocol.PermissionPlan:
		return fmt.Errorf("%w: a plan can't be carried out with the access %q", store.ErrInvalidInput, res.Access)
	}
	return nil
}

// canCarryOut refuses an access that the agent of a waiting plan can't have in
// this turn. The plan goes on waiting then.
func (e *Engine) canCarryOut(ctx context.Context, threadID string, access protocol.PermissionMode) error {
	stays, err := e.staysInPlan(ctx, threadID)
	if err != nil {
		return err
	}
	if stays {
		return protocol.NewRPCError(protocol.ErrCodePrecondition, "This agent may only read, so it can't carry out a plan.", false)
	}
	if as := e.liveSession(threadID); as != nil { // waitsForPlan has looked.
		if why := planAccessProblem(as, access); why != "" {
			return protocol.NewRPCError(protocol.ErrCodePrecondition, "This plan can't be carried out with the access you picked. "+why+" Pick another access.", false)
		}
	}
	return nil
}

func planAccessProblem(as *activeSession, access protocol.PermissionMode) string {
	as.mu.Lock()
	sess, ceiling := as.session, as.access.State().Limit
	as.mu.Unlock()
	if s, ok := sess.(provider.PlanAccessSession); ok {
		if why := s.PlanAccessProblem(access); why != "" {
			return why
		}
	}
	if ceiling != protocol.PermissionPlan && ceiling.AllowsLess(access) {
		return "The running turn has less access. A raise starts next turn."
	}
	return ""
}

// WithPlanAccess adds to the plans in reqs that wait what only their agents
// know: why one can't be carried out with an access.
func (e *Engine) WithPlanAccess(reqs ...protocol.RuntimeRequest) []protocol.RuntimeRequest {
	for i := range reqs {
		r := &reqs[i]
		if r.Status != protocol.RequestStatusPending || !r.EndsPlan() {
			continue
		}
		if as := e.liveSession(r.ThreadID); as != nil {
			r.FullAccessProblem = planAccessProblem(as, protocol.PermissionFullAccess)
			r.AutoEditProblem = planAccessProblem(as, protocol.PermissionAutoEdit)
		}
	}
	return reqs
}

// allowPlan has tell let the agent of as carry out its plan, with the access
// that the user picked for it or, if picked is empty, that the thread has after
// plan mode. The thread leaves plan mode only once
// the agent has the answer: it stays there if the agent took the plan back, was
// stopped, or ends with the hub.
func (e *Engine) allowPlan(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, picked protocol.PermissionMode, tell func(after protocol.PermissionMode) error) bool {
	as.accessMu.Lock()
	defer as.accessMu.Unlock()
	e.defaultAccessMu.RLock()
	defer e.defaultAccessMu.RUnlock()
	after, entry := protocol.PermissionPlan, ""
	stays, err := e.staysInPlan(ctx, as.threadID)
	if err == nil && !stays {
		if after, entry, err = e.store.AccessAfterPlan(ctx, as.threadID); err != nil {
			after = protocol.PermissionPlan
		}
	}
	// What the thread has after plan mode anyway isn't written as its own: it
	// may follow the default.
	var thread protocol.Thread
	picks := picked != "" && err == nil && !stays && picked != after
	if picks {
		if thread, err = e.store.GetThread(ctx, as.threadID); err == nil {
			after = picked
		} else {
			after = protocol.PermissionPlan
		}
	}
	if e.session(as.threadID) != as {
		return false
	}
	as.mu.Lock()
	run := as.activeRunID
	valid := !as.closed && as.stop == stopNothing && run != "" && (req.RunID == "" || req.RunID == run)
	as.mu.Unlock()
	if !valid {
		return false
	}
	was := as.access.State().Limit
	if was != protocol.PermissionPlan && was.AllowsLess(after) {
		after = was // A raise of the thread is for the next turn.
	}
	if picked != "" && after != picked {
		// The card was already answered. Never leave the agent waiting
		// for an answer we can no longer give it.
		as.markStop(true)
		e.stopSession(ctx, as, true)
		e.planNotBegun(ctx, as, req, errors.New("The turn can no longer use the access picked for this plan. Nova stopped it."))
		return false
	}
	if terr := as.access.DeliverPlan(after, tell); terr != nil {
		ctx = context.WithoutCancel(ctx)
		if as.access.State().Stopping {
			as.markStop(true)
			e.stopSession(ctx, as, true)
		}
		log.Printf("orchestrator: allow plan of thread %s: %v", as.threadID, terr)
		e.planNotBegun(ctx, as, req, terr)
		return false
	}
	if after == protocol.PermissionPlan {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	var th protocol.Thread
	if picks {
		th, err = e.store.SetAccessAfterPlan(ctx, thread, picked)
	} else {
		ask := protocol.PermissionSupervised
		th, err = e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: as.threadID, PermissionMode: &ask, LeavePlan: &entry})
	}
	if err != nil {
		log.Printf("orchestrator: end plan mode of thread %s: %v", as.threadID, err)
	}
	as.mu.Lock()
	stopped := as.stop != stopNothing
	if picked == protocol.PermissionFullAccess {
		as.mayHaveFull = true // canCarryOut asked the agent, which has it now.
	}
	as.mu.Unlock()
	if err != nil || stopped || e.hasMoreAccess(as) {
		// The thread was stopped, or got less access, while the answer was on
		// its way.
		as.markStop(false)
		e.stopSession(ctx, as, false)
	} else if picked != "" {
		as.mu.Lock()
		as.givenPlan = req.ID
		as.mu.Unlock()
	}
	if err == nil {
		e.NotifyThreadChanged(th.ID)
		e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
	}
	return true
}

// keepPlan puts the plan that req asks to carry out on the call that handed it
// in, where the chat shows it.
func (e *Engine) keepPlan(ctx context.Context, as *activeSession, req protocol.RuntimeRequest) {
	if req.Plan() == "" || req.ToolCallID == "" {
		return
	}
	meta, _ := json.Marshal(protocol.PlanCall{Plan: req.Plan()})
	e.handleProviderEvent(ctx, as, provider.AgentEvent{
		Kind: provider.EventToolCallUpdate,
		ToolCallUpdate: &provider.ToolCallUpdateEvent{
			ItemID: req.ToolCallID, ToolCallID: req.ToolCallID, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning,
			ToolName: req.ToolName, Meta: meta,
		},
	})
}

// planAnswered keeps the answer to a plan beside it, before the agent gets it.
func (e *Engine) planAnswered(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, answer protocol.RuntimeRequestResolution) {
	if req.Plan() == "" {
		return
	}
	as.mu.Lock()
	var item *protocol.TurnItem
	for _, it := range as.openItems {
		if it.ToolCallID == req.ToolCallID {
			item = it
		}
	}
	if item == nil || len(item.Meta) == 0 { // The user wasn't asked about it.
		as.mu.Unlock()
		return
	}
	item.Meta, _ = json.Marshal(protocol.PlanCall{Plan: req.Plan(), Decision: answer.Decision, Note: answer.Note})
	item.UpdatedAt = e.nowFn()
	shown := *item
	_, _ = e.store.UpsertTurnItem(ctx, shown) // With the lock, so that no older state overwrites a newer one.
	as.mu.Unlock()
	e.publishToolActivity(ctx, shown.RunID, shown, shown.UpdatedAt)
}

// planNotBegun keeps beside the plan of req why its agent didn't begin it,
// although the user said yes.
func (e *Engine) planNotBegun(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, cause error) {
	if req.Plan() == "" || req.ToolCallID == "" {
		return
	}
	as.mu.Lock()
	var item *protocol.TurnItem
	for _, it := range as.openItems {
		if it.ToolCallID == req.ToolCallID {
			item = it
		}
	}
	if item == nil { // The call has ended.
		items, _ := e.store.ListTurnItems(ctx, as.threadID, "")
		for i := range items {
			if items[i].ToolCallID == req.ToolCallID {
				item = &items[i]
			}
		}
	}
	if item == nil {
		as.mu.Unlock()
		return
	}
	call, ok := item.PlanCall()
	if !ok {
		as.mu.Unlock()
		return
	}
	call.Problem = secrets.Redact(cause.Error(), e.redactValues(as.threadID))
	item.Meta, _ = json.Marshal(call)
	item.UpdatedAt = e.nowFn()
	shown := *item
	_, _ = e.store.UpsertTurnItem(ctx, shown)
	as.mu.Unlock()
	e.publishToolActivity(ctx, shown.RunID, shown, shown.UpdatedAt)
}

func (e *Engine) publishToolActivity(ctx context.Context, runID string, it protocol.TurnItem, now time.Time) {
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaToolActivity,
		ThreadID:  it.ThreadID,
		RunID:     runID,
		Timestamp: now,
		ToolActivity: &protocol.ToolActivityDelta{
			ItemID:      it.ID,
			ToolCallID:  it.ToolCallID,
			Kind:        it.Kind,
			Phase:       it.Phase,
			Title:       it.Title,
			ToolName:    it.ToolName,
			Input:       it.InputSummary,
			Preview:     it.OutputPreview,
			Error:       it.Error,
			DurationMs:  it.DurationMs,
			TouchedPath: it.TouchedPaths,
			MessageID:   it.MessageID,
			Place:       it.Place,
			ParentID:    it.ParentID,
			Meta:        it.Meta,
		},
	})
	e.EmitHint(ctx, protocol.TableTurnItems, protocol.HintUpdate, it.ID, protocol.HintScopes{ThreadID: it.ThreadID, RunID: runID})
}
