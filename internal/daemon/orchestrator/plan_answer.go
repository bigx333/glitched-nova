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

// allowPlan returns the session that waits for the answer to req, its plan, or
// nil. One that was stopped or is gone doesn't wait. Until planAllowed is called
// the agent can't take the plan back, so either that or the user's yes counts.
func (e *Engine) allowPlan(req protocol.RuntimeRequest) *activeSession {
	as := e.liveSession(req.ThreadID)
	if as == nil {
		return nil
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.stop != stopNothing || !as.openRequests[req.ID].EndsPlan() {
		return nil
	}
	as.allowedPlan = req.ID
	return as
}

func (as *activeSession) planAllowed() {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.allowedPlan = ""
}

// goOnAfterPlan gives the agent of as, whose plan was allowed, the access that
// the thread has now, and returns it. The answer has ended the thread's plan
// mode, but the user may have changed the access since.
func (e *Engine) goOnAfterPlan(ctx context.Context, as *activeSession) protocol.PermissionMode {
	mode := protocol.PermissionPlan
	if stays, err := e.staysInPlan(ctx, as.threadID); err == nil && !stays {
		mode = e.cappedAccess(ctx, as.threadID, "")
	}
	e.setAccessOfRun(as, mode)
	return mode
}

func (e *Engine) setAccessOfRun(as *activeSession, mode protocol.PermissionMode) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.permissionMode = mode
	if _, runs := e.turnModes.Load(as.activeRunID); runs {
		e.turnModes.Store(as.activeRunID, mode)
	}
}

// backToPlan has the thread of as in plan mode again, as its agent couldn't be
// told that its plan was allowed. Plan mode still ends with what it had before.
func (e *Engine) backToPlan(as *activeSession, cause error) {
	log.Printf("orchestrator: allow plan of thread %s: %v", as.threadID, cause)
	e.setAccessOfRun(as, protocol.PermissionPlan)
	ctx, plan := context.Background(), protocol.PermissionPlan
	th, err := e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: as.threadID, PermissionMode: &plan})
	if err != nil {
		log.Printf("orchestrator: keep thread %s in plan mode: %v", as.threadID, err)
		return
	}
	e.NotifyThreadChanged(th.ID)
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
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
	as.mu.Unlock()
	_, _ = e.store.UpsertTurnItem(ctx, shown)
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
			Meta:        it.Meta,
		},
	})
	e.EmitHint(ctx, protocol.TableTurnItems, protocol.HintUpdate, it.ID, protocol.HintScopes{ThreadID: it.ThreadID, RunID: runID})
}
