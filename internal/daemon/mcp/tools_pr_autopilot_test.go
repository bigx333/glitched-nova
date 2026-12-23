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
	cli := connectDaemonClient(t, s, s.Tokens().Agent, protocol.ScopeAgent)
	h := newServerHarness(t, mcp.Config{Client: cli, ThreadID: th.ID, ExposeAllTools: true})
	res, rpc := h.callTool("pr_autopilot_set", map[string]any{"repo_full_name": "org/repo", "number": 5, "enabled": false, "auto_review_enabled": true})
	if rpc.Error != nil {
		t.Fatal(rpc.Error)
	}
	a := decodeToolJSON[protocol.PRAutopilot](t, res)
	if a.ThreadID != th.ID || a.Enabled || !a.AutoReviewEnabled {
		t.Fatal(a)
	}
	res, rpc = h.callTool("pr_autopilot_status", map[string]any{})
	if rpc.Error != nil {
		t.Fatal(rpc.Error)
	}
	if got := decodeToolJSON[protocol.PRAutopilot](t, res); got.PRNumber != 5 || got.ThreadID != th.ID {
		t.Fatal(got)
	}
	res, rpc = h.callTool("pr_autopilot_trigger", map[string]any{})
	if rpc.Error == nil && !res.IsError {
		t.Error("disabled trigger should fail")
	}
}
