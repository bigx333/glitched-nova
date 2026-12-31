package orchestrator

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"glitched-nova/internal/daemon/provider"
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

// allowPlan has tell let the agent of as carry out its plan, with the access
// that the thread has after plan mode. The thread leaves plan mode only once
// the agent has the answer: it stays there if the agent took the plan back, was
// stopped, or ends with the hub.
func (e *Engine) allowPlan(ctx context.Context, as *activeSession, tell func(after protocol.PermissionMode) error) {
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
	// Only an explicit exit from Plan can grant more than this run has.
	as.mu.Lock()
	ceiling, run, turn := as.permissionMode, as.activeRunID, as.activeTurnID
	stale := as.closed || as.stop != stopNothing || run == ""
	as.mu.Unlock()
	if stale || e.session(as.threadID) != as {
		return
	}
	if ceiling != protocol.PermissionPlan && ceiling.AllowsLess(after) {
		after = ceiling
	}
	if terr := tell(after); terr != nil {
		log.Printf("orchestrator: allow plan of thread %s: %v", as.threadID, terr)
		return
	}
	as.mu.Lock()
	if as.activeRunID == run && as.activeTurnID == turn || as.activeRunID == "" {
		e.setAccessOfRunLocked(as, after)
	}
	as.mu.Unlock()
	if after == protocol.PermissionPlan {
		return
	}
	ctx = context.WithoutCancel(ctx)
	ask := protocol.PermissionSupervised
	th, err := e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: as.threadID, PermissionMode: &ask, LeavePlan: &entry})
	if err != nil {
		log.Printf("orchestrator: end plan mode of thread %s: %v", as.threadID, err)
	}
	as.mu.Lock()
	stopped := as.stop != stopNothing
	as.mu.Unlock()
	if err != nil || stopped || e.hasMoreAccess(as) {
		// The thread was stopped, or got less access, while the answer was on
		// its way.
		as.markStop(false)
		e.stopSession(ctx, as, false)
	}
	if err != nil {
		return
	}
	e.NotifyThreadChanged(th.ID)
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
}

func (e *Engine) setAccessOfRunLocked(as *activeSession, mode protocol.PermissionMode) (was protocol.PermissionMode) {
	was, as.permissionMode = as.permissionMode, mode
	e.turnModes.CompareAndSwap(as.activeRunID, was, mode)
	return was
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
