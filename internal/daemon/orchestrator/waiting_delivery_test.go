package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A thread that is only "waiting" on a non-blocking Needs-you card has no turn
// in flight. "auto" delivery must start a new tracked turn there, not steer the
// text into the idle provider session, where the reply would run outside any
// Nova run and never be persisted.
func TestEngine_AutoDeliveryToWaitingIdleThreadStartsTrackedTurn(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(provider.NewMockAdapter()),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Waiting", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	completedRuns := func(n int) func() bool {
		return func() bool {
			runs, _ := st.ListRuns(ctx, th.ID)
			done := 0
			for _, r := range runs {
				if r.Status == protocol.RunStatusCompleted {
					done++
				}
			}
			return done >= n && !eng.hasActiveRun(th.ID)
		}
	}
	if _, err := eng.SendMessage(ctx, "t1", protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatalf("SendMessage first: %v", err)
	}
	waitUntil(t, 3*time.Second, completedRuns(1), "first turn did not settle")

	markWaiting := func() {
		t.Helper()
		if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWaiting, "", true); err != nil {
			t.Fatalf("UpdateThreadRuntimeState: %v", err)
		}
		if !eng.hasLiveSession(th.ID) || eng.hasActiveRun(th.ID) {
			t.Fatalf("precondition: want a live idle session (live=%v active=%v)", eng.hasLiveSession(th.ID), eng.hasActiveRun(th.ID))
		}
	}

	markWaiting()
	res, err := eng.SendMessage(ctx, "t2", protocol.MessageSendParams{ThreadID: th.ID, Text: "answer to the card"})
	if err != nil {
		t.Fatalf("SendMessage second: %v", err)
	}
	if res.Run == nil || res.Queued != nil {
		t.Fatalf("user message to a waiting idle thread must start a tracked run, got run=%v queued=%v", res.Run, res.Queued)
	}
	waitUntil(t, 3*time.Second, completedRuns(2), "second turn did not settle")

	markWaiting()
	nres, err := eng.sendWithoutUserMessage(ctx, th.ID, "Crew completed: review", nil, "auto", queuedMessageModeNotification)
	if err != nil {
		t.Fatalf("sendWithoutUserMessage: %v", err)
	}
	if nres.Run == nil || nres.Queued != nil {
		t.Fatalf("notification to a waiting idle thread must start a tracked run, got run=%v queued=%v", nres.Run, nres.Queued)
	}
	waitUntil(t, 3*time.Second, completedRuns(3), "notification turn did not settle")

	// Crew completions / message_agent go through DeliverAgentNotification.
	for i, delivery := range []string{"auto", "queue"} {
		markWaiting()
		dres, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
			TargetThreadID: th.ID, FromTitle: "Crew", Status: "completed", Summary: "done", Delivery: delivery,
		})
		if err != nil {
			t.Fatalf("DeliverAgentNotification(%s): %v", delivery, err)
		}
		if dres.Result.Run == nil || dres.Result.Queued != nil || dres.Item.RunID == "" || dres.Item.RunID != dres.Result.Run.ID {
			t.Fatalf("%s notification to a waiting idle thread must start a tracked run and link its item, got item.RunID=%q run=%v queued=%v",
				delivery, dres.Item.RunID, dres.Result.Run, dres.Result.Queued)
		}
		waitUntil(t, 3*time.Second, completedRuns(4+i), delivery+" notification turn did not settle")
	}
}
