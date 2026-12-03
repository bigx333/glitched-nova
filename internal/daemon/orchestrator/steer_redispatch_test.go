package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

const redispatchSteerText = "Actually do task B instead"

// steerThenCloseSession starts a long turn, steers into it, waits for the
// provider to receive the steer, then closes the provider session.
func steerThenCloseSession(t *testing.T, ackSteers bool) (*provider.MockAdapter, *Engine, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true, AckSteers: &ackSteers})
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer redispatch", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

	if _, err := eng.SteerMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		sessions := adapter.Sessions()
		return len(sessions) == 1 && len(sessions[0].RecordedSteers()) == 1
	}, "steer did not reach the provider session")
	if ackSteers {
		waitUntil(t, 2*time.Second, func() bool {
			eng.sessionsMu.Lock()
			as := eng.sessions[th.ID]
			eng.sessionsMu.Unlock()
			return as != nil && len(as.ctrl.PendingSteers()) == 0
		}, "steer was not acked")
	}

	_ = adapter.Sessions()[0].Close()
	return adapter, eng, th
}

func countUserMessages(t *testing.T, eng *Engine, threadID, text string) int {
	t.Helper()
	list, err := eng.store.ListMessages(context.Background(), protocol.MessageListParams{ThreadID: threadID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	n := 0
	for _, m := range list.Messages {
		if m.Role == protocol.RoleUser && m.Text == text {
			n++
		}
	}
	return n
}

// A delivered (acked) steer must not be re-sent when its session closes.
func TestEngine_AckedSteerNotRedispatchedOnSessionClose(t *testing.T) {
	adapter, eng, th := steerThenCloseSession(t, true)
	waitUntil(t, 2*time.Second, func() bool { return !eng.hasLiveSession(th.ID) }, "session did not close")

	// Give a (wrong) re-dispatch time to start a second session.
	time.Sleep(300 * time.Millisecond)
	if got := len(adapter.Sessions()); got != 1 {
		t.Fatalf("acked steer was re-dispatched: %d provider sessions", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}

// An unacked steer is re-sent once as a fresh turn, reusing the user message
// steerLocked already persisted.
func TestEngine_UnackedSteerRedispatchedWithoutDuplicateMessage(t *testing.T) {
	adapter, eng, th := steerThenCloseSession(t, false)

	waitUntil(t, 3*time.Second, func() bool {
		sessions := adapter.Sessions()
		return len(sessions) == 2 && len(sessions[1].SentTurns()) == 1
	}, "unacked steer was not re-dispatched as a fresh turn")
	if got := adapter.Sessions()[1].SentTurns()[0].Text; got != redispatchSteerText {
		t.Fatalf("re-dispatched turn text = %q, want %q", got, redispatchSteerText)
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(adapter.Sessions()); got != 2 {
		t.Fatalf("steer re-dispatched more than once: %d provider sessions", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}
