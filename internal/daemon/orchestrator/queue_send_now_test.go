package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// "Send now" on a queued message must steer it into the running turn when the
// provider supports steering, not interrupt (tear down) the turn.
func TestQueueSendNowSteersIntoRunningTurn(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Send now", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	runID := running.ActiveRunID

	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Also check the tests", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, err := st.ListQueuedMessages(ctx, th.ID)
	if err != nil || len(queued) != 1 {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want 1 item", queued, err)
	}

	if _, err := eng.QueueSendNow(ctx, "cmd-now", th.ID, queued[0].ID); err != nil {
		t.Fatalf("QueueSendNow: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "Also check the tests" {
					return true
				}
			}
		}
		return false
	}, "queued message was not steered into the running turn")
	if got := len(adapter.Sessions()); got != 1 {
		t.Fatalf("expected the original provider session to keep running, got %d sessions", got)
	}
	after, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if after.ActiveRunID != runID || !eng.hasActiveRun(th.ID) {
		t.Fatalf("running turn was interrupted: activeRunID %q -> %q, active=%v", runID, after.ActiveRunID, eng.hasActiveRun(th.ID))
	}
	if left, _ := st.ListQueuedMessages(ctx, th.ID); len(left) != 0 {
		t.Fatalf("queue not drained: %+v", left)
	}
}
