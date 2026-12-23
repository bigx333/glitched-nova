package mcp_test

import (
	"testing"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

func TestPRAutopilotToolsPinnedThread(t *testing.T) {
	s, _ := startTestDaemon(t)
	th, err := s.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{WorktreePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	agentCli := connectDaemonClient(t, s, s.Tokens().Agent, protocol.ScopeAgent)
	agentH := newServerHarness(t, mcp.Config{Client: agentCli, ThreadID: th.ID, ExposeAllTools: true})
	// Agent-scoped tokens must never be allowed to enable/configure PR Autopilot.
	res, rpc := agentH.callTool("pr_autopilot_set", map[string]any{"repo_full_name": "org/repo", "number": 5, "enabled": true, "auto_review_enabled": true})
	if rpc.Error == nil && !res.IsError {
		t.Fatalf("expected ScopeAgent pr_autopilot_set to be denied, got %+v", res)
	}
	// Full-scope client can configure PR Autopilot.
	fullCli := connectDaemonClient(t, s, s.Tokens().Full, protocol.ScopeFull)
	fullH := newServerHarness(t, mcp.Config{Client: fullCli, ThreadID: th.ID, ExposeAllTools: true})
	res, rpc = fullH.callTool("pr_autopilot_set", map[string]any{"repo_full_name": "org/repo", "number": 5, "enabled": false, "auto_review_enabled": true})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("full-scope pr_autopilot_set failed: rpc=%+v res=%+v", rpc.Error, res)
	}
	a := decodeToolJSON[protocol.PRAutopilot](t, res)
	if a.ThreadID != th.ID || a.Enabled || !a.AutoReviewEnabled {
		t.Fatal(a)
	}
	// Agent-scoped client can read status and gets clean refusal on disabled trigger.
	res, rpc = agentH.callTool("pr_autopilot_status", map[string]any{})
	if rpc.Error != nil {
		t.Fatal(rpc.Error)
	}
	if got := decodeToolJSON[protocol.PRAutopilot](t, res); got.PRNumber != 5 || got.ThreadID != th.ID {
		t.Fatal(got)
	}
	res, rpc = agentH.callTool("pr_autopilot_trigger", map[string]any{})
	if rpc.Error == nil && !res.IsError {
		t.Error("disabled trigger should fail")
	}
}
