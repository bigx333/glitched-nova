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
func (s *codexSession) negotiatePlanMode(ctx context.Context, model, cwd string) codexPlanMode {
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
	return codexPlanMode{model: model, cwd: cwd}
}

// Guarded by stateMu. A proposal is provisional until its turn succeeds.
// While waiting, the Codex turn has ended but the Nova run is still open.
type codexPlanMode struct {
	model, cwd string
	next       TurnInput
	proposals  map[string]codexProposal
	waiting    string
}

type codexProposal struct {
	itemID, text string
}

// thread/start resolves workspace-write from the project's configuration.
// turn/start requires the whole policy. Sending only the type would make
// /tmp and $TMPDIR writable even when the user excluded them.
func (s *codexSession) workspaceWritePolicy(ctx context.Context, cwd string) (map[string]any, error) {
	params := map[string]any{}
	if cwd != "" {
		params["cwd"] = cwd
	}
	raw, err := s.call(ctx, "config/read", params)
	if err != nil {
		return nil, err
	}
	var read struct {
		Config *struct {
			Workspace struct {
				Roots         []string `json:"writable_roots"`
				Network       bool     `json:"network_access"`
				ExcludeTmpdir bool     `json:"exclude_tmpdir_env_var"`
				ExcludeTmp    bool     `json:"exclude_slash_tmp"`
			} `json:"sandbox_workspace_write"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &read) != nil || read.Config == nil {
		return nil, errors.New("codex config/read: missing workspace sandbox configuration")
	}
	w := read.Config.Workspace
	return map[string]any{
		"type":                "workspaceWrite",
		"writableRoots":       append([]string{}, w.Roots...),
		"networkAccess":       w.Network,
		"excludeTmpdirEnvVar": w.ExcludeTmpdir,
		"excludeSlashTmp":     w.ExcludeTmp,
	}, nil
}

func (s *codexSession) configurePlan(ctx context.Context, p codexPlanMode, params map[string]any, after protocol.PermissionMode) error {
	mode := "plan"
	if after != "" && after != protocol.PermissionPlan {
		mode = "default"
		policy, sandbox := codexApprovalAndSandbox(after)
		params["approvalPolicy"] = policy
		if sandbox == "danger-full-access" {
			params["sandboxPolicy"] = map[string]any{"type": "dangerFullAccess"}
		} else {
			workspace, err := s.workspaceWritePolicy(ctx, p.cwd)
			if err != nil {
				return err
			}
			params["sandboxPolicy"] = workspace
		}
	}
	var effort any
	if p.next.Effort != "" {
		effort = p.next.Effort
	}
	params["collaborationMode"] = map[string]any{
		"mode":     mode,
		"settings": map[string]any{"model": p.next.Model, "reasoning_effort": effort, "developer_instructions": nil},
	}
	return nil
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
	proposal := p.proposals[turnID]
	p.proposals = nil
	if proposal.text == "" || status != "completed" || s.ctrl.StopRequested() {
		return nil
	}
	p.waiting = "codex_plan_" + uuid.NewString()
	req := protocol.RuntimeRequest{
		ID: p.waiting, ThreadID: s.req.ThreadID, RunID: s.activeRunID, ToolCallID: proposal.itemID,
		Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: proposal.text, RawInput: true, OnceOnly: true,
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
		input.Text = "Implement the following approved plan.\n\n" + req.Plan()
	case note != "" && decision == "deny":
		input.Text = "Revise the following plan.\n\n" + req.Plan() + "\n\n" + planChangesText + note
	default:
		s.finishPlan("settled", nil)
		return nil
	}
	s.emit(AgentEvent{Kind: EventToolCallUpdate, ToolCallUpdate: &ToolCallUpdateEvent{
		ItemID: req.ToolCallID, ToolCallID: req.ToolCallID, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: req.ToolName,
	}})
	// The hub holds the thread lock while delivering the answer. Bound both
	// the write and the wait for turn/start so Stop can take that lock.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Without input Codex may quit, which ends a turn that is still open as if all
	// were well. So this turn ends first.
	stop := context.AfterFunc(ctx, func() {
		s.finishPlan("error", ctx.Err())
		s.closeInput()
	})
	err := s.sendTurn(ctx, input, after)
	if !stop() && err == nil { // The deadline already closed the session.
		err = ctx.Err()
	}
	if err != nil {
		s.finishPlan("error", err)
		// Unless Codex explicitly refused, the turn might be running with
		// the new access. Don't reuse this session or wait for it to exit. The
		// hub still has the thread lock, so no other turn has come yet.
		if _, refused := errors.AsType[*codexRPCError](err); !refused && !errors.Is(err, ErrTurnStopped) {
			s.closeInput()
			go s.ctrl.KillProcessGroup()
		}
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
	s.activeRunID, s.activeTurnID, s.plan.waiting = "", "", ""
	s.stateMu.Unlock()
	if err != nil {
		done.Error = err.Error()
	}
	s.ctrl.EndTurn()
	s.emit(AgentEvent{Kind: EventTurnCompleted, TurnCompleted: done})
}
