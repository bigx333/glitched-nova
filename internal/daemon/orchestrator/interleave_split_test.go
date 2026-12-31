package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func startInterleaveThread(t *testing.T, script provider.MockTurnScript, setup ...func(*Engine, protocol.Thread)) (context.Context, *store.Store, *Engine, protocol.Thread) {
	t.Helper()
	return startInterleaveThreadAt(t, nil, script, setup...)
}

// startInterleaveThreadAt has now as the engine's clock, unless it is nil.
func startInterleaveThreadAt(t *testing.T, now func() time.Time, script provider.MockTurnScript, setup ...func(*Engine, protocol.Thread)) (context.Context, *store.Store, *Engine, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{
		Now:                now,
		Store:              st,
		Registry:           provider.NewRegistry(provider.NewMockAdapter(script)),
		EffectPollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for _, f := range setup {
		f(eng, th)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	return ctx, st, eng, th
}

func activeSessionState(eng *Engine, threadID string) (runID, text string) {
	eng.sessionsMu.Lock()
	as := eng.sessions[threadID]
	eng.sessionsMu.Unlock()
	if as == nil {
		return "", ""
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.activeRunID, as.assistantText.String()
}

func deliverCrewCard(t *testing.T, ctx context.Context, eng *Engine, threadID string) protocol.TurnItem {
	t.Helper()
	res, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
		TargetThreadID: threadID,
		FromTitle:      "Crew Alpha",
		Status:         "completed",
		Summary:        "done",
		SkipWake:       true,
	})
	if err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	return res.Item
}

func settledThreadMessages(t *testing.T, ctx context.Context, st *store.Store, eng *Engine, threadID string) []protocol.Message {
	t.Helper()
	var msgs []protocol.Message
	waitUntil(t, 5*time.Second, func() bool {
		if eng.hasActiveRun(threadID) {
			return false
		}
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 50})
		if err != nil || len(list.Messages) == 0 {
			return false
		}
		msgs = list.Messages
		last := msgs[len(msgs)-1]
		return last.Role == protocol.RoleAssistant && last.Status != "streaming"
	}, "run did not settle")
	return msgs
}

func dumpMessages(msgs []protocol.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString("\n  " + string(m.Role) + " [" + m.Status + "] " + m.RunID + " " + m.CreatedAt.Format(time.RFC3339Nano) + ": " + m.Text)
	}
	return b.String()
}

// #71: a crew card that lands while the Captain's reply streams must put the
// rest of the reply in a new assistant message below the card.
func TestNotificationMidStreamStartsNewAssistantMessage(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before card.", " Still before.", "After card.", " Still after."},
		StepDelay:  120 * time.Millisecond,
	})
	waitUntil(t, 3*time.Second, func() bool {
		_, text := activeSessionState(eng, th.ID)
		return text == "Before card. Still before."
	}, "pre-card text did not stream")

	card := deliverCrewCard(t, ctx, eng, th.ID)

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3:%s", len(msgs), dumpMessages(msgs))
	}
	before, after := msgs[1], msgs[2]
	if before.Role != protocol.RoleAssistant || before.Text != "Before card. Still before." || before.Status != "complete" {
		t.Fatalf("pre-card message = %s %q [%s]:%s", before.Role, before.Text, before.Status, dumpMessages(msgs))
	}
	if after.Role != protocol.RoleAssistant || after.Text != "After card. Still after." || after.Status != "complete" {
		t.Fatalf("post-card message = %s %q [%s]:%s", after.Role, after.Text, after.Status, dumpMessages(msgs))
	}
	if before.RunID == "" || after.RunID != before.RunID {
		t.Fatalf("post-card message run %q, want the same run %q", after.RunID, before.RunID)
	}
	if !before.CreatedAt.Before(card.CreatedAt) || !after.CreatedAt.After(card.CreatedAt) {
		t.Fatalf("card at %v must sit between the messages:%s", card.CreatedAt.Format(time.RFC3339Nano), dumpMessages(msgs))
	}
}

// #54 guard: with no card in between, every chunk of a reply stays in one
// message.
func TestReplyWithoutInterleavedCardStaysOneMessage(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"One.", " Two.", " Three.", " Four."},
		StepDelay:  20 * time.Millisecond,
	})

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2:%s", len(msgs), dumpMessages(msgs))
	}
	if msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "One. Two. Three. Four." || msgs[1].Status != "complete" {
		t.Fatalf("assistant message = %s %q [%s]:%s", msgs[1].Role, msgs[1].Text, msgs[1].Status, dumpMessages(msgs))
	}
}

// A card that lands before the reply's first output moves the still-empty
// message below the card instead of leaving an empty message above it.
func TestNotificationBeforeFirstOutputMovesEmptyMessageBelowCard(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"Reply.", " More."},
		StepDelay:  300 * time.Millisecond,
	})
	waitUntil(t, 3*time.Second, func() bool {
		runID, _ := activeSessionState(eng, th.ID)
		return runID != ""
	}, "run did not start")

	card := deliverCrewCard(t, ctx, eng, th.ID)

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2:%s", len(msgs), dumpMessages(msgs))
	}
	if msgs[1].Text != "Reply. More." || !msgs[1].CreatedAt.After(card.CreatedAt) {
		t.Fatalf("reply must be one message after the card at %v:%s", card.CreatedAt.Format(time.RFC3339Nano), dumpMessages(msgs))
	}
}

// A secret split across deltas around the card must still be redacted whole:
// the held tail carries into the new message instead of being flushed raw.
func TestNotificationSplitKeepsSecretStraddlingSplitRedacted(t *testing.T) {
	const secret = "supersecretvalue123"
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"Key is supersec", "retvalue123 done."},
		StepDelay:  300 * time.Millisecond,
	}, func(eng *Engine, th protocol.Thread) {
		if eng.Vault() == nil {
			t.Fatal("engine has no vault")
		}
		if err := eng.Vault().Put(th.ID, map[string]string{"TOKEN": secret}); err != nil {
			t.Fatalf("Vault.Put: %v", err)
		}
	})
	waitUntil(t, 3*time.Second, func() bool {
		eng.sessionsMu.Lock()
		as := eng.sessions[th.ID]
		eng.sessionsMu.Unlock()
		if as == nil {
			return false
		}
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.textRedactHeld != ""
	}, "first chunk was not held for redaction")

	deliverCrewCard(t, ctx, eng, th.ID)

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	for _, m := range msgs {
		for _, frag := range []string{"supersec", "retvalue123", secret} {
			if strings.Contains(m.Text, frag) {
				t.Fatalf("message leaks secret fragment %q:%s", frag, dumpMessages(msgs))
			}
		}
	}
	if len(msgs) != 3 || msgs[1].Text != "Key is " || !strings.HasSuffix(msgs[2].Text, "done.") || !strings.Contains(msgs[2].Text, "TOKEN") {
		t.Fatalf("want the redacted secret whole in the post-card message:%s", dumpMessages(msgs))
	}
}

// An empty delta after a card must not split: it would leave an empty
// completed message. The next real output still splits.
func TestNotificationSplitSkipsEmptyDeltas(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool {
		_, text := activeSessionState(eng, th.ID)
		return text == "Before."
	}, "pre-card text did not stream")

	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	activeMsg := func() string {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeMessageID
	}
	before := activeMsg()

	deliverCrewCard(t, ctx, eng, th.ID)
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Done: true}})
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventReasoningDelta, ReasoningDelta: &provider.ReasoningDeltaEvent{Done: true}})
	if got := activeMsg(); got != before {
		t.Fatalf("empty delta split the message: active %q, want %q", got, before)
	}
	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(list.Messages) != 2 {
		t.Fatalf("got %d messages after empty deltas, want 2:%s", len(list.Messages), dumpMessages(list.Messages))
	}

	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "After."}})
	if got := activeMsg(); got == before {
		t.Fatal("real output after the card did not split the message")
	}
}

// Even if e.nowFn() returns the exact same timestamp for the card and the
// subsequent split, the split message must strictly sort after the card.
func TestNotificationSplitClampsEqualClockAfterCard(t *testing.T) {
	fixed := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	ctx, st, eng, th := startInterleaveThreadAt(t, func() time.Time { return fixed }, provider.MockTurnScript{
		TextChunks:       []string{"Before."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool {
		_, text := activeSessionState(eng, th.ID)
		return text == "Before."
	}, "pre-card text did not stream")

	card := deliverCrewCard(t, ctx, eng, th.ID)
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "After."}})

	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(list.Messages) != 3 {
		t.Fatalf("got %d messages, want 3:%s", len(list.Messages), dumpMessages(list.Messages))
	}
	after := list.Messages[2]
	if !after.CreatedAt.After(card.CreatedAt) {
		t.Fatalf("post-card message CreatedAt %v must be strictly after card CreatedAt %v", after.CreatedAt, card.CreatedAt)
	}
}
