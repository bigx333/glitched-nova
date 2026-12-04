package orchestrator

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A turn the provider starts on its own between runs (Claude's system init
// after waking on a background task notification) streams into a run of its
// own, so its reply is persisted and settled instead of streaming run-less
// forever in the UI (#99).
func TestUnsolicitedProviderTurnOpensAndSettlesRun(t *testing.T) {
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

	// Run-less output without a new provider turn (a background subagent's)
	// does not open a run.
	eng.handleProviderEvent(ctx, as, textEvent("api-sub-1", "Subagent output."))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("run-less output without a provider turn start opened a run")
	}

	const text = "A background task finished."
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSessionStarted, SessionStarted: &provider.SessionStartedEvent{ProviderID: provider.MockDriverID}})
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", text))
	as.mu.Lock()
	adoptedRunID := as.activeRunID
	as.mu.Unlock()
	if adoptedRunID == "" || adoptedRunID == firstRunID {
		t.Fatalf("run-less output ran in run %q (first run %q), want a new run", adoptedRunID, firstRunID)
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
		t.Fatalf("unsolicited reply was not persisted; messages=%+v", res.Messages)
	}
	if got.Status != "complete" || got.RunID != adoptedRunID || got.Usage == nil {
		t.Fatalf("unsolicited reply: status=%q run=%q usage=%v, want complete in %q with usage", got.Status, got.RunID, got.Usage, adoptedRunID)
	}
	run, err := st.GetRun(ctx, adoptedRunID)
	if err != nil || run.Status != protocol.RunStatusCompleted {
		t.Fatalf("adopted run status=%q err=%v, want completed", run.Status, err)
	}
}
