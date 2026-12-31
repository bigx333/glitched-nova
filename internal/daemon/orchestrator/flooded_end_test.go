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

// runFakeClaudeFlood says far more after the end of each turn than a session has room for.
func runFakeClaudeFlood() {
	out := json.NewEncoder(os.Stdout)
	write := func(v any) { _ = out.Encode(v) }
	write(map[string]any{"type": "system", "subtype": "init", "session_id": "fake_sess", "model": "claude-sonnet-4-6", "cwd": "."})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg map[string]any
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg["type"] {
		case "control_request":
			write(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": msg["request_id"], "response": map[string]any{},
			}})
		case "user":
			write(map[string]any{"type": "result", "subtype": "success", "session_id": "fake_sess", "is_error": false})
			for range 1000 {
				write(map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "usage": map[string]any{"input_tokens": 10}}})
			}
		}
	}
}

// The session of a stopped thread can't be read out while the end of its run is
// retried. That must hold the thread only for a while, and not for good.
func TestThreadGoesOnAfterAFloodBehindAnUnstoredEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, err := NewEngine(Config{Store: openTestStore(t), Registry: provider.NewRegistry(fakeClaudeAdapter(t, "flood")), EffectPollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.lastTextLimit = time.Second
	e.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	th, err := e.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", WorktreePath: t.TempDir(), ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) string {
		res, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: text})
		if err != nil || res.Run == nil {
			t.Fatalf("%s: %+v, %v", text, res, err)
		}
		return res.Run.ID
	}
	ended := func(id string) func() bool {
		return func() bool {
			run, err := e.store.GetRun(ctx, id)
			return err == nil && run.Status == protocol.RunStatusCompleted
		}
	}

	free := failStatement(t, e.store, runEndInsert)
	first := send("one")
	waitUntil(t, 10*time.Second, func() bool { return e.retryingEnd(th.ID) }, "the end isn't retried")
	as := sessionFor(t, e, th.ID)
	waitUntil(t, 10*time.Second, func() bool { return len(as.session.Events()) == cap(as.session.Events()) }, "the events have room")

	stopped := make(chan error, 1)
	go func() {
		stopped <- e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})
	}()
	select {
	case <-stopped: // The run had ended by itself, so there may be nothing to wait for.
	case <-time.After(20 * time.Second):
		t.Error("the stop holds the thread")
	}
	free()
	waitUntil(t, 10*time.Second, ended(first), "the first run's end wasn't stored")
	waitUntil(t, 10*time.Second, func() bool { return !e.hasActiveRun(th.ID) }, "the thread stays busy")
	waitUntil(t, 10*time.Second, ended(send("two")), "the next run didn't end")
}
