package mcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// What a Captain reads of its crew within its turn doesn't come to it again.
func TestMCP_CrewNewsIsReadOnce(t *testing.T) {
	ctx := t.Context()
	srv, dataDir := startTestDaemon(t)
	user := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	captain, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain"})
	if err != nil {
		t.Fatal(err)
	}
	crew, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Worker", CaptainID: captain.ID, ParentThreadID: captain.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range []protocol.Thread{captain, crew} {
		if err := srv.Store().UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "run_"+th.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	h := newServerHarness(t, mcp.Config{DataDir: dataDir, ThreadID: captain.ID, Client: connectAgentClient(t, srv, captain.ID)})
	worker := connectAgentClient(t, srv, crew.ID)
	report := func(text string) {
		t.Helper()
		if _, err := worker.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: captain.ID, FromThreadID: "thr_forged", FromTitle: "Worker", State: "final", Summary: text}); err != nil {
			t.Error(err)
		}
	}
	unread := func(want int, when string) {
		t.Helper()
		var n int
		for range 100 { // It is marked once the output is written.
			rows, err := srv.Store().UnreadCrewReports(ctx, captain.ID)
			if n = len(rows); err != nil || n == want {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n != want {
			t.Errorf("%d unread %s, want %d", n, when, want)
		}
	}
	call := func(tool string, args map[string]any) string {
		t.Helper()
		res, _ := h.callTool(tool, args)
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	report("All green. " + strings.Repeat("x", 2000))
	if _, err := user.MessageList(ctx, protocol.MessageListParams{ThreadID: crew.ID}); err != nil {
		t.Fatal(err)
	}
	call("tool_call", map[string]any{"name": "crew_read", "arguments": map[string]any{"thread_id": crew.ID}, "max_output_chars": 1000})
	time.Sleep(50 * time.Millisecond)
	unread(1, "after the user read it and the Captain got a part")
	if out := call("tool_call", map[string]any{"name": "crew_read", "arguments": map[string]any{"thread_id": crew.ID}}); !strings.Contains(out, "All green.") {
		t.Errorf("crew_read gave %s", out)
	}
	unread(0, "after crew_read")

	report("Second.")
	if out := call("thread_get", map[string]any{"thread_id": crew.ID, "include_messages": true}); !strings.Contains(out, "Second.") {
		t.Errorf("thread_get gave %s", out)
	}
	unread(0, "after thread_get")

	// Its run goes on, but what the Captain waits for is there.
	go func() {
		time.Sleep(200 * time.Millisecond)
		report("Third.")
	}()
	began := time.Now()
	if out := call("crew_wait", map[string]any{"thread_id": crew.ID, "timeout_seconds": 20}); !strings.Contains(out, "Third.") || time.Since(began) > 5*time.Second {
		t.Errorf("after %s crew_wait gave %s", time.Since(began), out)
	}
	unread(0, "after crew_wait")

	// A question ends the wait, though it is for all and another one works on.
	other, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Other", CaptainID: captain.ID, ParentThreadID: captain.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Store().UpdateThreadRuntimeState(ctx, other.ID, protocol.ThreadStatusWorking, "run_other", false); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		if _, err := worker.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: captain.ID, State: "needs_you", Summary: "Which colour?"}); err != nil {
			t.Error(err)
		}
	}()
	began = time.Now()
	if out := call("crew_wait", map[string]any{"timeout_seconds": 20}); !strings.Contains(out, "Which colour?") || time.Since(began) > 5*time.Second {
		t.Errorf("after %s crew_wait gave %s", time.Since(began), out)
	}
}

// The user's answer settles a question that the Captain hasn't read. A message
// of the Captain doesn't: it may be from before.
func TestMCP_AnsweredQuestionIsNoNews(t *testing.T) {
	ctx := t.Context()
	srv, _ := startTestDaemon(t)
	user := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	captain, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain"})
	if err != nil {
		t.Fatal(err)
	}
	crew, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Worker", CaptainID: captain.ID, ParentThreadID: captain.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range []protocol.Thread{captain, crew} { // Busy, so that messages wait in the queue.
		if err := srv.Store().UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "run_"+th.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	worker := connectAgentClient(t, srv, crew.ID)
	for state, text := range map[string]string{"needs_you": "Which colour?", "working": "Halfway."} {
		if _, err := worker.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: captain.ID, State: state, Summary: text}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		from   string
		client *client.Client
		unread int
	}{{"the Captain", connectAgentClient(t, srv, captain.ID), 2}, {"the user", user, 1}} {
		if _, err := c.client.MessageSend(ctx, protocol.MessageSendParams{ThreadID: crew.ID, Text: "Blue.", Delivery: "queue"}); err != nil {
			t.Fatal(err)
		}
		if rows, err := srv.Store().UnreadCrewReports(ctx, captain.ID); err != nil || len(rows) != c.unread {
			t.Errorf("%d unread after a message from %s, want %d (%v)", len(rows), c.from, c.unread, err)
		}
	}
	// Questions from another machine arrive later. The first is from before the answer.
	for i, at := range []time.Time{time.Now().Add(-time.Minute), time.Now().Add(time.Minute)} {
		if err := srv.Store().ReceiveCrewReports(ctx, []store.CrewReport{{ID: fmt.Sprintf("vm/%d", i), ThreadID: crew.ID, TargetID: captain.ID, CreatedAt: at, Payload: json.RawMessage(`{"message":{"state":"needs_you","summary":"Which size?"}}`)}}); err != nil {
			t.Fatal(err)
		}
		if rows, err := srv.Store().UnreadCrewReports(ctx, captain.ID); err != nil || len(rows) != 1+i {
			t.Errorf("%d unread after late question %d, want %d (%v)", len(rows), i, 1+i, err)
		}
	}
}
