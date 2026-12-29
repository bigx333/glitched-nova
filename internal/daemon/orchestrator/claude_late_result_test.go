package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// runFakeClaudeLateResult mimics CLI 2.1.358, which reports each message as
// "queued", "started" and "completed" and gives its result in between. When
// the second message comes, a turn of the CLI's own still runs: its result
// comes before that message starts. With stopped, the message waits behind
// that turn until an interrupt drops both.
func runFakeClaudeLateResult(stopped bool) {
	out := json.NewEncoder(os.Stdout)
	system := func() {
		_ = out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "fake_sess", "model": "claude-sonnet-4-6", "cwd": "."})
	}
	lifecycle := func(cmdID, state string) {
		_ = out.Encode(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": state})
	}
	result := func(subtype string) {
		_ = out.Encode(map[string]any{"type": "result", "subtype": subtype, "session_id": "fake_sess", "is_error": subtype != "success"})
	}
	system()
	prompts, waiting, waits := 0, "", false
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Type {
		case "control_request":
			if msg.Request.Subtype == "interrupt" && waits {
				lifecycle(waiting, "cancelled")
				waits = false
				result("error_during_execution")
			}
			_ = out.Encode(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": msg.RequestID, "response": map[string]any{},
			}})
		case "user":
			prompts++
			if prompts == 2 {
				system()
				if stopped {
					lifecycle(msg.UUID, "queued")
					waiting, waits = msg.UUID, true
					continue
				}
				result("error_during_execution")
			}
			lifecycle(msg.UUID, "queued")
			lifecycle(msg.UUID, "started")
			system()
			_ = out.Encode(map[string]any{"type": "stream_event", "event": map[string]any{
				"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": "The answer."},
			}})
			result("success")
			lifecycle(msg.UUID, "completed")
		}
	}
}

// The result of a turn that the CLI was still ending must not end the user's
// new turn.
func TestClaudeLateResultOfAnotherTurn(t *testing.T) {
	for _, scenario := range []string{"late result", "late result, stopped"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			eng, err := NewEngine(Config{
				Store:              openTestStore(t),
				Registry:           provider.NewRegistry(fakeClaudeAdapter(t, scenario)),
				EffectPollInterval: 20 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewEngine: %v", err)
			}
			eng.StartEffectWorkers(ctx)
			t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
			th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Late result", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}
			ends := make(chan protocol.RunStatus, 8)
			eng.AddOnThreadRunEnd(func(_, _ string, status protocol.RunStatus, _ string) { ends <- status })
			end := func() protocol.RunStatus {
				t.Helper()
				select {
				case status := <-ends:
					return status
				case <-time.After(10 * time.Second):
					t.Fatalf("the run did not end; messages: %+v", listThreadMessages(t, eng, th.ID))
					return ""
				}
			}
			send := func(text string) string {
				t.Helper()
				res, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: text})
				if err != nil || res.Run == nil {
					t.Fatalf("SendMessage = (%+v, %v), want a run", res, err)
				}
				return res.Run.ID
			}

			send("First")
			if status := end(); status != protocol.RunStatusCompleted {
				t.Fatalf("first run ended as %q", status)
			}
			waitUntil(t, 5*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "first run did not settle")
			runID := send("Second")
			want := protocol.RunStatusCompleted
			if scenario == "late result, stopped" {
				want = protocol.RunStatusInterrupted
				waitUntil(t, 5*time.Second, func() bool { return eng.hasActiveRun(th.ID) && len(mustRuns(t, eng, th.ID)) == 2 }, "second run did not start")
				if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
					t.Fatalf("StopThread: %v", err)
				}
			}
			if status := end(); status != want {
				t.Fatalf("the user's run ended as %q, want %q", status, want)
			}
			if want == protocol.RunStatusCompleted {
				msgs := listThreadMessages(t, eng, th.ID)
				if last := msgs[len(msgs)-1]; last.RunID != runID || last.Text != "The answer." {
					t.Errorf("last message = %q in run %s, want the answer in the user's run %s", last.Text, last.RunID, runID)
				}
			}
			if runs := mustRuns(t, eng, th.ID); len(runs) != 2 {
				t.Errorf("%d runs, want 2", len(runs))
			}
		})
	}
}

func mustRuns(t *testing.T, eng *Engine, threadID string) []protocol.Run {
	t.Helper()
	runs, err := eng.store.ListRuns(context.Background(), threadID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	return runs
}
