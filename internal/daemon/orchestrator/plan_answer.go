package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// staysInPlan reports whether the thread may only read, whatever the user says
// to its plan: it works in the folder of the thread that started it.
func (e *Engine) staysInPlan(ctx context.Context, threadID string) bool {
	th, err := e.store.GetThread(ctx, threadID)
	return err != nil || th.Subagent != nil && th.Subagent.Placement == protocol.SubagentPlacementShared
}

// leavePlan ends the thread's plan mode, as its plan was allowed, and returns
// the access that it goes on with: what it had before, or what it was given
// since.
func (e *Engine) leavePlan(ctx context.Context, thread protocol.Thread) (protocol.PermissionMode, error) {
	if e.staysInPlan(ctx, thread.ID) {
		return protocol.PermissionPlan, nil
	}
	access := func() protocol.PermissionMode {
		return cmp.Or(thread.PermissionMode, thread.DefaultAccess, protocol.PermissionSupervised).OrPlan()
	}
	if access() == protocol.PermissionPlan {
		ask := protocol.PermissionSupervised
		var err error
		if thread, err = e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: thread.ID, PermissionMode: &ask, LeavePlan: &thread.PlanEntry}); err != nil {
			return "", err
		}
		if access() == protocol.PermissionPlan {
			return "", fmt.Errorf("plan mode was turned on again meanwhile")
		}
	}
	return access(), nil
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

// planAnswered keeps the answer to a plan beside it. The agent hasn't got it
// yet, so the call is still open.
func (e *Engine) planAnswered(ctx context.Context, req protocol.RuntimeRequest) {
	as := e.liveSession(req.ThreadID)
	if as == nil || req.Plan() == "" || req.Resolution == nil {
		return
	}
	as.mu.Lock()
	var item *protocol.TurnItem
	for _, it := range as.openItems {
		if it.ToolCallID == req.ToolCallID {
			item = it
		}
	}
	if item == nil {
		as.mu.Unlock()
		return
	}
	item.Meta, _ = json.Marshal(protocol.PlanCall{Plan: req.Plan(), Decision: req.Resolution.Decision, Note: req.Resolution.Note})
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
