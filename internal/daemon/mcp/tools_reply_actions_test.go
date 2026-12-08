package mcp_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

func TestMCP_ReplyActionsAttachButtonsToLatestReply(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Reply", Code: "RPLY", RootPath: t.TempDir()})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:         "Source",
		ProjectID:     proj.ID,
		InitialPrompt: "Plan the work",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	var replyID string
	deadline := time.Now().Add(5 * time.Second)
	for replyID == "" {
		if time.Now().After(deadline) {
			t.Fatal("source thread never produced an assistant reply")
		}
		res, err := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			t.Fatalf("MessageList: %v", err)
		}
		for _, m := range res.Messages {
			if m.Role == protocol.RoleAssistant && m.Text != "" {
				replyID = m.ID
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	h := newServerHarness(t, mcp.Config{DataDir: dataDir, ThreadID: th.ID, ProjectID: proj.ID, Client: agentClient})
	res, rpc := h.callTool("reply_actions", map[string]any{
		"actions": []map[string]any{
			{"label": "Write tests", "prompt": "Write the tests for the plan.", "target": "subagent"},
			{"label": "Draft docs", "prompt": "Draft the docs.", "target": "thread", "model_id": "mock-sonnet"},
		},
	})
	if rpc.Error != nil {
		t.Fatalf("reply_actions: %+v", rpc.Error)
	}
	created := decodeToolJSON[protocol.ReplyActionCreateResult](t, res)
	if len(created.Actions) != 2 {
		t.Fatalf("created %d actions, want 2", len(created.Actions))
	}
	placed := decodeToolJSON[struct {
		Actions []struct {
			ID       string `json:"id"`
			Markdown string `json:"markdown"`
		} `json:"actions"`
		PlacementHint string `json:"placementHint"`
	}](t, res)
	for i, label := range []string{"Write tests", "Draft docs"} {
		want := "[" + label + "](action:" + created.Actions[i].ID + ")"
		if got := placed.Actions[i].Markdown; got != want {
			t.Fatalf("actions[%d].markdown = %q, want %q", i, got, want)
		}
		if id, ok := protocol.ParseReplyActionLink(strings.TrimSuffix(strings.SplitN(placed.Actions[i].Markdown, "](", 2)[1], ")")); !ok || id != created.Actions[i].ID {
			t.Fatalf("actions[%d].markdown %q does not link to %s", i, placed.Actions[i].Markdown, created.Actions[i].ID)
		}
	}
	if !strings.Contains(placed.PlacementHint, "inline") {
		t.Fatalf("placementHint = %q, want inline placement guidance", placed.PlacementHint)
	}
	if a := created.Actions[1]; a.MessageID != replyID || a.Target != protocol.ReplyActionTargetThread ||
		a.ModelID != "mock-sonnet" || a.State != protocol.ReplyActionStateReady {
		t.Fatalf("second action = %+v, want ready thread action on reply %s with model mock-sonnet", a, replyID)
	}

	// A fresh connection sees the buttons on the reply, as after an app reload.
	reloaded := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	list, err := reloaded.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	var labels []string
	for _, m := range list.Messages {
		if m.ID == replyID {
			for _, a := range m.Actions {
				labels = append(labels, a.Label)
			}
		}
	}
	if len(labels) != 2 || labels[0] != "Write tests" || labels[1] != "Draft docs" {
		t.Fatalf("reply %s actions = %v, want [Write tests Draft docs]", replyID, labels)
	}
}
