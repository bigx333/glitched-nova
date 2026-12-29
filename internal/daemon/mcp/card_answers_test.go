package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

// A tool call that waits for the answer returns it, and the thread gets no
// message with it. One that gave up leaves the answer to a message.
func TestMCP_BlockingCardAnswerComesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	srv, dataDir := startTestDaemon(t)
	user := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Asker"})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: dataDir, ThreadID: th.ID, Client: connectAgentClient(t, srv, th.ID)})

	answers := func() int {
		t.Helper()
		list, err := user.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatalf("MessageList: %v", err)
		}
		n := 0
		for _, m := range list.Messages {
			if m.Role == protocol.RoleUser {
				n++
			}
		}
		return n
	}
	resolve := func(id string) error {
		_, err := user.RequestResolve(ctx, protocol.RequestResolveParams{ID: id, Resolution: protocol.RuntimeRequestResolution{
			Decision: "confirm", Answers: map[string][]string{"q-1": {"opt-1"}},
		}})
		return err
	}

	resolved := make(chan error, 1)
	go func() {
		for {
			list, err := user.RequestList(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
			if err != nil {
				resolved <- err
				return
			}
			if len(list.Requests) > 0 {
				resolved <- resolve(list.Requests[0].ID)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	type output struct {
		RequestID string              `json:"requestId"`
		TimedOut  bool                `json:"timedOut"`
		Answers   map[string][]string `json:"answers"`
		Raw       json.RawMessage     `json:"resolution"`
	}
	res, _ := h.callTool("clarify_questions", map[string]any{"title": "Pick", "options": []string{"A", "B"}, "blocking": true, "timeout_seconds": 30})
	if err := <-resolved; err != nil {
		t.Fatalf("RequestResolve: %v", err)
	}
	if out := decodeToolJSON[output](t, res); len(out.Answers["q-1"]) != 1 || out.Answers["q-1"][0] != "opt-1" {
		t.Fatalf("blocking call returned %+v", out)
	}
	if n := answers(); n != 0 {
		t.Fatalf("the collected answer also came as %d messages", n)
	}

	res, _ = h.callTool("clarify_questions", map[string]any{"title": "Pick again", "options": []string{"A", "B"}, "blocking": true, "timeout_seconds": 1})
	out := decodeToolJSON[output](t, res)
	if !out.TimedOut {
		t.Fatalf("want a timeout, got %+v", out)
	}
	for name, other := range map[string]*client.Client{
		"another thread": connectAgentClient(t, srv, "thr_other"),
		"no thread":      connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent),
	} {
		var rpcErr *protocol.RPCError
		if _, err := other.RequestCollect(ctx, protocol.RequestCollectParams{ID: out.RequestID}); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
			t.Errorf("collect as the agent of %s: want forbidden, got %v", name, err)
		}
	}
	if err := resolve(out.RequestID); err != nil {
		t.Fatalf("RequestResolve: %v", err)
	}
	if n := answers(); n != 1 {
		t.Fatalf("the late answer came as %d messages, want 1", n)
	}
}
