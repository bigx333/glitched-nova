package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"glitched-nova/internal/protocol"

	"github.com/google/uuid"
)

// Codex's experimental collaboration modes are a pair. Only ask for a plan
// if we can also return the same conversation to its default mode.
func (s *codexSession) negotiatePlanMode(ctx context.Context, model string) codexPlanMode {
	if s.req.PermissionMode != protocol.PermissionPlan || s.req.OneQuestion || s.req.ResumeOnly || model == "" {
		return codexPlanMode{}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := s.call(ctx, "collaborationMode/list", map[string]any{})
	var modes struct {
		Data []struct {
			Mode string `json:"mode"`
		} `json:"data"`
	}
	var plan, normal bool
	if err == nil && json.Unmarshal(raw, &modes) == nil {
		for _, m := range modes.Data {
			plan = plan || m.Mode == "plan"
			normal = normal || m.Mode == "default"
		}
	}
	s.adapter.nativePlan.Store(plan && normal)
	if !plan || !normal {
		return codexPlanMode{}
	}
	return codexPlanMode{model: model}
}

// Guarded by stateMu. A proposal is provisional until its turn succeeds.
// While waiting, the Codex turn has ended but the Nova run is still open.
type codexPlanMode struct {
	model                string
	next                 TurnInput
	turnID, itemID, text string
	waiting              string
}

func (p *codexPlanMode) configure(params map[string]any, after protocol.PermissionMode) {
	mode := "plan"
	if after != "" && after != protocol.PermissionPlan {
		mode = "default"
		policy, sandbox := codexApprovalAndSandbox(after)
		params["approvalPolicy"] = policy
		// turn/start takes a SandboxPolicy, thread/start a SandboxMode.
		kind := "workspaceWrite"
		if sandbox == "danger-full-access" {
			kind = "dangerFullAccess"
		}
		params["sandboxPolicy"] = map[string]any{"type": kind}
	}
	var effort any
	if p.next.Effort != "" {
		effort = p.next.Effort
	}
	params["collaborationMode"] = map[string]any{
		"mode":     mode,
		"settings": map[string]any{"model": p.next.Model, "reasoning_effort": effort, "developer_instructions": nil},
	}
}

// A rejected field can safely be left out on an old server. Never replay
// a turn on a transport error, when it might already have begun.
func codexModeRefused(err error) bool {
	var rpc *codexRPCError
	return errors.As(err, &rpc) && (rpc.Code == -32602 || rpc.Code == -32600) &&
		strings.Contains(strings.ToLower(rpc.Message), "collaboration")
}

func (s *codexSession) askPlanLocked(turnID, status string) *protocol.RuntimeRequest {
	p := &s.plan
	text := p.text
	p.text = ""
	if text == "" || status != "completed" || s.ctrl.StopRequested() || p.turnID != "" && p.turnID != turnID {
		return nil
	}
	p.waiting = "codex_plan_" + uuid.NewString()
	req := protocol.RuntimeRequest{
		ID: p.waiting, ThreadID: s.req.ThreadID, RunID: s.activeRunID, ToolCallID: p.itemID,
		Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: text, RawInput: true, OnceOnly: true,
	}
	s.serverRequests[req.ID] = &codexPendingRequest{Request: req}
	return &req
}

// Codex has no approval RPC for a proposal. Continue on the same thread,
// using only the access the hub computed when it delivered the answer.
func (s *codexSession) answerPlan(ctx context.Context, input TurnInput, req protocol.RuntimeRequest, resolution map[string]any) error {
	after := protocol.PermissionPlan
	decision := asString(resolution["decision"])
	note := strings.TrimSpace(asString(resolution["note"]))
	switch {
	case s.ctrl.StopRequested():
		s.finishPlan("interrupted", nil)
		return ErrTurnStopped
	case protocol.Allows(decision):
		after = protocol.PermissionMode(cmp.Or(asString(resolution["afterPlan"]), string(protocol.PermissionPlan))).OrPlan()
		if after == protocol.PermissionPlan {
			// A read-only subagent reports the plan to its parent.
			s.emit(AgentEvent{Kind: EventTextDelta, TextDelta: &TextDeltaEvent{MessageID: input.MessageID, Delta: req.Plan(), Done: true}})
			s.finishPlan("settled", nil)
			return nil
		}
		input.Text = "Implement the approved plan."
	case note != "" && decision == "deny":
		input.Text = planChangesText + note
	default:
		s.finishPlan("settled", nil)
		return nil
	}
	s.emit(AgentEvent{Kind: EventToolCallUpdate, ToolCallUpdate: &ToolCallUpdateEvent{
		ItemID: req.ToolCallID, ToolCallID: req.ToolCallID, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: req.ToolName,
	}})
	err := s.sendTurn(ctx, input, after)
	if err != nil {
		s.finishPlan("error", err)
	}
	return err
}

// No further turn/completed is coming from Codex for this run.
func (s *codexSession) finishPlan(outcome string, err error) {
	s.stateMu.Lock()
	if s.activeTurnID == "" { // The process exited first.
		s.stateMu.Unlock()
		return
	}
	done := &TurnCompletedEvent{TurnID: s.activeTurnID, MessageID: s.activeMessageID, Outcome: outcome}
	s.activeRunID, s.activeTurnID = "", ""
	s.stateMu.Unlock()
	if err != nil {
		done.Error = err.Error()
	}
	s.ctrl.EndTurn()
	s.emit(AgentEvent{Kind: EventTurnCompleted, TurnCompleted: done})
}
