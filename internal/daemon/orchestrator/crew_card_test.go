package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Reports without a visible card must not cut the reply streaming at that
// moment in two.
func TestQuietReportsDoNotSplitStreamingReply(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before,", " still before,", " after."},
		StepDelay:  120 * time.Millisecond,
	})
	waitUntil(t, 3*time.Second, func() bool {
		_, text := activeSessionState(eng, th.ID)
		return text != ""
	}, "reply did not start")

	params := buildCrewBatchNotificationParams(th.ID, true, []CrewCompletionSummary{{CrewThreadID: "t-ok", Title: "Docs", Status: "completed", Summary: "done"}})
	params.SkipWake = true
	if _, err := eng.DeliverAgentNotification(ctx, params); err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	for _, state := range []string{"working", "needs_you"} {
		if _, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
			TargetThreadID: th.ID, FromTitle: "Docs", State: state, Summary: "halfway", SkipWake: true,
		}); err != nil {
			t.Fatalf("DeliverAgentNotification: %v", err)
		}
	}

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 || msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "Before, still before, after." {
		t.Fatalf("reply must stay one message:%s", dumpMessages(msgs))
	}
}

// A crew update that needs the Captain wakes the Captain with its text, and
// marks neither thread as needing the user.
func TestNeedsYouUpdateWakesTheCaptainNotTheUser(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	mock := provider.NewMockAdapter()
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(mock), EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	captain, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	crew, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCrew, CaptainID: captain.ID, Title: "Docs", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
		TargetThreadID: captain.ID, FromThreadID: crew.ID, FromTitle: "Docs", State: "needs_you", Summary: "Which API version?",
	})
	if err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	if !protocol.IsQuietNotification(res.Item, &captain) {
		t.Errorf("the user sees %q", res.Item.Title)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, captain.ID)
		return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "the update did not wake the Captain")
	if turns := mock.Sessions()[0].SentTurns(); len(turns) != 1 || !strings.Contains(turns[0].Text, "Which API version?") {
		t.Errorf("the Captain got %+v, want the question", turns)
	}
	for _, id := range []string{captain.ID, crew.ID} {
		th, err := st.GetThread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
			t.Errorf("%s needs the user: attention %v, status %s", th.Title, th.NeedsAttention, th.Status)
		}
	}
}
