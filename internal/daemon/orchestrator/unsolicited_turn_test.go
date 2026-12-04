package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// settledFirstRun runs and settles one turn, returning the run's ID.
func settledFirstRun(t *testing.T) (context.Context, *store.Store, *Engine, *activeSession, protocol.Thread, string) {
	t.Helper()
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	as := sessionFor(t, eng, th.ID)
	as.mu.Lock()
	firstRunID := as.activeRunID
	as.mu.Unlock()
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-1", "First."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("first run did not settle")
	}
	return ctx, st, eng, as, th, firstRunID
}

func providerTurnStart() provider.AgentEvent {
	return provider.AgentEvent{Kind: provider.EventSessionStarted, SessionStarted: &provider.SessionStartedEvent{ProviderID: provider.MockDriverID}}
}

func runCount(t *testing.T, ctx context.Context, st *store.Store, threadID string) int {
	t.Helper()
	runs, err := st.ListRuns(ctx, threadID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	return len(runs)
}

// A turn the provider starts on its own between runs (Claude's system init
// after waking on a background task notification) streams into a run of its
// own, so its reply is persisted and settled instead of streaming run-less
// forever in the UI (#99).
func TestUnsolicitedProviderTurnOpensAndSettlesRun(t *testing.T) {
	ctx, st, eng, as, th, firstRunID := settledFirstRun(t)

	// Run-less output without a new provider turn (a background subagent's)
	// does not open a run.
	eng.handleProviderEvent(ctx, as, textEvent("api-sub-1", "Subagent output."))
	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("run-less output without a provider turn start made the thread busy")
	}

	eng.handleProviderEvent(ctx, as, providerTurnStart())
	if !eng.followUpPending(th.ID) {
		t.Fatal("provider turn start did not keep the thread busy")
	}
	const text = "A background task finished."
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", text))
	as.mu.Lock()
	adoptedRunID := as.activeRunID
	as.mu.Unlock()
	if adoptedRunID == "" || adoptedRunID == firstRunID {
		t.Fatalf("provider turn output ran in run %q (first run %q), want a new run", adoptedRunID, firstRunID)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(&protocol.TokenUsage{InputTokens: 3, OutputTokens: 4}))

	res, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var got *protocol.Message
	for i := range res.Messages {
		if res.Messages[i].Text == text {
			got = &res.Messages[i]
		}
	}
	if got == nil {
		t.Fatalf("provider turn reply was not persisted:%s", describeMessages(res.Messages))
	}
	if got.Status != "complete" || got.RunID != adoptedRunID || got.Usage == nil {
		t.Fatalf("provider turn reply: status=%q run=%q usage=%v, want complete in %q with usage", got.Status, got.RunID, got.Usage, adoptedRunID)
	}
	run, err := st.GetRun(ctx, adoptedRunID)
	if err != nil || run.Status != protocol.RunStatusCompleted {
		t.Fatalf("provider turn run status=%q err=%v, want completed", run.Status, err)
	}
	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("thread still busy after the provider turn settled")
	}
}

// Input sent between the provider's turn start and its first output steers
// into that turn rather than starting a run the provider turn would take over.
func TestSendDuringProviderTurnStartSteers(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.handleProviderEvent(ctx, as, providerTurnStart())

	const userText = "Sent before the provider turn's output"
	if _, err := eng.SendMessage(ctx, "cmd-gap", protocol.MessageSendParams{ThreadID: th.ID, Text: userText}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if eng.hasActiveRun(th.ID) {
		t.Fatal("a send during the provider turn start dispatched a turn of its own")
	}
	if got := countUserMessages(t, eng, th.ID, userText); got != 1 {
		t.Fatalf("steered user messages = %d, want 1", got)
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want only the first run before the provider turn's output", n)
	}

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Handling the notification."))
	if !eng.hasActiveRun(th.ID) {
		t.Fatal("provider turn output did not open a run")
	}
	if n := runCount(t, ctx, st, th.ID); n != 2 {
		t.Fatalf("runs = %d, want 2", n)
	}
}

// A provider turn that ends without output leaves no run or message behind.
func TestProviderTurnWithoutOutputLeavesNoRun(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	before, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}

	eng.handleProviderEvent(ctx, as, providerTurnStart())
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("thread still busy after a provider turn with no output")
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
	after, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("messages %d -> %d, want none added:%s", len(before.Messages), len(after.Messages), describeMessages(after.Messages))
	}
}

// A provider turn start never followed by output or a result does not keep
// the thread busy past followUpWindow.
func TestProviderTurnStartWithoutOutputExpires(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.followUpWindow = 50 * time.Millisecond
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	if !eng.followUpPending(th.ID) {
		t.Fatal("provider turn start did not keep the thread busy")
	}
	waitUntil(t, 3*time.Second, func() bool { return !eng.followUpPending(th.ID) }, "provider turn start without output kept the thread busy")
	if eng.hasActiveRun(th.ID) {
		t.Fatal("expired provider turn start opened a run")
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
}
