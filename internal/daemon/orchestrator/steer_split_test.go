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

func startSteerSplitThread(t *testing.T, script provider.MockTurnScript, more ...provider.MockTurnScript) (context.Context, *store.Store, *Engine, protocol.Thread) {
	t.Helper()
	ctx, st, eng, th := newSteerSplitThread(t, script, more...)
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	return ctx, st, eng, th
}

// newSteerSplitThread is startSteerSplitThread before its first message.
func newSteerSplitThread(t *testing.T, script provider.MockTurnScript, more ...provider.MockTurnScript) (context.Context, *store.Store, *Engine, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(provider.NewMockAdapter(append([]provider.MockTurnScript{script}, more...)...)),
		EffectPollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer split", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	return ctx, st, eng, th
}

func streamedText(eng *Engine, threadID string) string {
	eng.sessionsMu.Lock()
	as := eng.sessions[threadID]
	eng.sessionsMu.Unlock()
	if as == nil {
		return ""
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.assistantText.String()
}

func settledMessages(t *testing.T, ctx context.Context, st *store.Store, eng *Engine, threadID string) []protocol.Message {
	t.Helper()
	var msgs []protocol.Message
	waitUntil(t, 3*time.Second, func() bool {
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

func describeMessages(msgs []protocol.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString("\n  " + string(m.Role) + " [" + m.Status + "] " + m.RunID + ": " + m.Text)
	}
	return b.String()
}

// A reply to a steered message must stream into a new assistant message below
// the steered user message, while text from before the steer stays put.
func TestSteerMidMessageStartsNewAssistantMessage(t *testing.T) {
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before steer.", "After steer."},
		StepDelay:  150 * time.Millisecond,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")

	if _, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: "Change of plan", Delivery: "steer"}); err != nil {
		t.Fatalf("steer SendMessage: %v", err)
	}

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 4 {
		t.Fatalf("got %d messages, want 4:%s", len(msgs), describeMessages(msgs))
	}
	want := []struct {
		role   protocol.MessageRole
		text   string
		status string
	}{
		{protocol.RoleUser, "Start", "complete"},
		{protocol.RoleAssistant, "Before steer.", "complete"},
		{protocol.RoleUser, "Change of plan", "complete"},
		{protocol.RoleAssistant, "After steer.", "complete"},
	}
	for i, w := range want {
		if msgs[i].Role != w.role || msgs[i].Text != w.text || msgs[i].Status != w.status {
			t.Fatalf("message %d = %s %q [%s], want %s %q [%s]:%s", i, msgs[i].Role, msgs[i].Text, msgs[i].Status, w.role, w.text, w.status, describeMessages(msgs))
		}
	}
	if msgs[1].RunID == "" || msgs[3].RunID != msgs[1].RunID {
		t.Fatalf("post-steer message run %q, want same run as pre-steer message %q", msgs[3].RunID, msgs[1].RunID)
	}
	if !msgs[3].CreatedAt.After(msgs[2].CreatedAt) {
		t.Fatalf("post-steer message created %v, not after steered user message %v", msgs[3].CreatedAt, msgs[2].CreatedAt)
	}
}

func TestTurnWithoutSteerKeepsOneAssistantMessage(t *testing.T) {
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before steer.", "After steer."},
		StepDelay:  20 * time.Millisecond,
	})

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2:%s", len(msgs), describeMessages(msgs))
	}
	if msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "Before steer.After steer." || msgs[1].Status != "complete" {
		t.Fatalf("assistant message = %s %q [%s]:%s", msgs[1].Role, msgs[1].Text, msgs[1].Status, describeMessages(msgs))
	}
}

// A provider confirming the same steer twice must not split the reply again.
func TestDuplicateSteerAckSplitsOnce(t *testing.T) {
	_, _, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")

	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	activeMsg := func() string {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeMessageID
	}
	before := activeMsg()
	ack := provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: "steer-1"}}
	eng.handleProviderEvent(context.Background(), as, ack)
	afterFirst := activeMsg()
	eng.handleProviderEvent(context.Background(), as, ack)
	if afterFirst == before {
		t.Fatal("steer ack did not start a new assistant message")
	}
	if got := activeMsg(); got != afterFirst {
		t.Fatalf("duplicate steer ack moved the active message again: %q -> %q", afterFirst, got)
	}
}

// Claude never confirms steers, so the reply's start is the first output from
// a provider message that began after the steer was written.
func TestUnackedSteerSplitsAtNextProviderMessage(t *testing.T) {
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
		AckSteers:        &noAck,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")

	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	as.mu.Lock()
	streamingMsgID := as.activeMessageID
	as.mu.Unlock()

	if _, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: "Change of plan", Delivery: "steer"}); err != nil {
		t.Fatalf("steer SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.pendingSteerID != ""
	}, "steer was not written to the provider")

	text := func(providerMsgID, delta string) provider.AgentEvent {
		return provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{MessageID: providerMsgID, Delta: delta}}
	}
	// The provider message streaming when the steer was written finishes first.
	eng.handleProviderEvent(ctx, as, text(streamingMsgID, " Still going."))
	eng.handleProviderEvent(ctx, as, text("api-msg-2", "Reply to steer."))
	eng.handleProviderEvent(ctx, as, text("api-msg-3", " More reply."))
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 4 {
		t.Fatalf("got %d messages, want 4:%s", len(msgs), describeMessages(msgs))
	}
	wantTexts := []string{"Start", "Before steer. Still going.", "Change of plan", "Reply to steer. More reply."}
	for i, w := range wantTexts {
		if msgs[i].Text != w {
			t.Fatalf("message %d text %q, want %q:%s", i, msgs[i].Text, w, describeMessages(msgs))
		}
	}
	if msgs[1].Status != "complete" || msgs[3].Status != "complete" {
		t.Fatalf("assistant statuses %q, %q, want complete:%s", msgs[1].Status, msgs[3].Status, describeMessages(msgs))
	}
}

// Claude can report a steered turn done and then answer the steer as a
// follow-up turn on the same session. The answer must land in one new
// assistant message after the steered message, not in message-less chunks.
func TestSteerAnsweredAfterTurnEndOpensOneFollowUpMessage(t *testing.T) {
	cases := []struct {
		name string
		// afterTurnEnd writes the steer to the provider after the turn settled.
		afterTurnEnd bool
	}{
		{name: "steer pending at turn end"},
		{name: "steer written after turn end", afterTurnEnd: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noAck := false
			ctx, st, eng, th := newSteerSplitThread(t, provider.MockTurnScript{
				TextChunks:       []string{"Before steer."},
				WaitUntilStopped: true,
				AckSteers:        &noAck,
			})
			before := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
			defer before.Close()
			if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"}); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			// Until it is published, so that it isn't among the deltas below.
			for timeout, published := time.After(3*time.Second), false; !published; {
				select {
				case ev := <-before.Events():
					published = ev.Delta != nil && ev.Delta.Kind == protocol.DeltaTextDelta && ev.Delta.Text != nil && ev.Delta.Text.Delta == "Before steer."
				case <-timeout:
					t.Fatal("pre-steer text did not stream")
				}
			}
			eng.sessionsMu.Lock()
			as := eng.sessions[th.ID]
			eng.sessionsMu.Unlock()
			running, err := st.GetThread(ctx, th.ID)
			if err != nil {
				t.Fatalf("GetThread: %v", err)
			}
			runID := running.ActiveRunID
			turnEnd := provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}}

			if tc.afterTurnEnd {
				// The steer was saved mid-turn, but its effect only runs after the
				// turn settled.
				now := time.Now()
				if _, err := st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, RunID: runID, Role: protocol.RoleUser, Text: "Change of plan", CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatalf("CreateMessage: %v", err)
				}
				eng.handleProviderEvent(ctx, as, turnEnd)
				if err := eng.runProviderTurnSteer(ctx, turnSteerEffectPayload{ThreadID: th.ID, SteerID: "late-steer", Text: "Change of plan"}); err != nil {
					t.Fatalf("runProviderTurnSteer: %v", err)
				}
			} else {
				if _, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: "Change of plan", Delivery: "steer"}); err != nil {
					t.Fatalf("steer SendMessage: %v", err)
				}
				waitUntil(t, 3*time.Second, func() bool {
					as.mu.Lock()
					defer as.mu.Unlock()
					return as.pendingSteerID != ""
				}, "steer was not written to the provider")
				eng.handleProviderEvent(ctx, as, turnEnd)
			}
			if eng.hasActiveRun(th.ID) {
				t.Fatal("run still active after the provider turn end")
			}

			sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
			defer sub.Close()
			for _, chunk := range []string{"Reply", " to", " steer."} {
				eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{MessageID: "api-msg-2", Delta: chunk}})
			}
			if !eng.hasActiveRun(th.ID) {
				t.Fatal("follow-up output did not reopen the run")
			}
			eng.handleProviderEvent(ctx, as, turnEnd)

			msgs := settledMessages(t, ctx, st, eng, th.ID)
			wantTexts := []string{"Start", "Before steer.", "Change of plan", "Reply to steer."}
			if len(msgs) != len(wantTexts) {
				t.Fatalf("got %d messages, want %d:%s", len(msgs), len(wantTexts), describeMessages(msgs))
			}
			for i, w := range wantTexts {
				if msgs[i].Text != w {
					t.Fatalf("message %d text %q, want %q:%s", i, msgs[i].Text, w, describeMessages(msgs))
				}
			}
			followUp := msgs[3]
			if followUp.Role != protocol.RoleAssistant || followUp.Status != "complete" || followUp.RunID != runID {
				t.Fatalf("follow-up message = %s [%s] run %q, want complete assistant in run %q", followUp.Role, followUp.Status, followUp.RunID, runID)
			}
			run, err := st.GetRun(ctx, runID)
			if err != nil || run.Status != protocol.RunStatusCompleted {
				t.Fatalf("run = (%+v, %v), want completed", run, err)
			}

			deadline := time.After(time.Second)
			for gotText := ""; gotText != "Reply to steer."; {
				select {
				case ev := <-sub.Events():
					if ev.Delta == nil || ev.Delta.Kind != protocol.DeltaTextDelta || ev.Delta.Text == nil {
						continue
					}
					if ev.Delta.Text.MessageID != followUp.ID {
						t.Fatalf("live text delta %q streamed to message %q, want %q", ev.Delta.Text.Delta, ev.Delta.Text.MessageID, followUp.ID)
					}
					gotText += ev.Delta.Text.Delta
				case <-deadline:
					t.Fatal("follow-up text deltas were not published")
				}
			}
		})
	}
}

// Without a steer, output after the turn end must not reopen the run.
func TestOutputAfterTurnEndWithoutSteerDoesNotReopenRun(t *testing.T) {
	ctx, _, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Done."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Done." }, "text did not stream")
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{MessageID: "stray", Delta: "late"}})
	if eng.hasActiveRun(th.ID) {
		t.Fatal("stray output reopened a settled run")
	}
}
