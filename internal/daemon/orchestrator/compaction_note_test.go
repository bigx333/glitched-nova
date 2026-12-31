package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A compaction that the agent begins by itself says so in the chat, right where
// it happened, and leaves one line there.
func TestAgentsOwnCompactionLeavesALineWhereItHappened(t *testing.T) {
	ctx := context.Background()
	started := provider.AgentEvent{Kind: provider.EventCompacting}
	ended := func(how provider.CompactedEvent) provider.AgentEvent {
		return provider.AgentEvent{Kind: provider.EventCompacted, Compacted: &how}
	}
	for name, tc := range map[string]struct {
		events []provider.AgentEvent
		stop   bool
		want   string // the line; none if blank
	}{
		"with its size":        {[]provider.AgentEvent{started, ended(provider.CompactedEvent{Before: 367_000, After: 21_400})}, false, "Context compacted · 367K → 21.4K tokens"},
		"only told at its end": {[]provider.AgentEvent{ended(provider.CompactedEvent{})}, false, "Context compacted"},
		"told twice to begin":  {[]provider.AgentEvent{started, started, ended(provider.CompactedEvent{Before: 90_000})}, false, "Context compacted at 90K tokens"},
		"failed":               {[]provider.AgentEvent{started, ended(provider.CompactedEvent{Error: "too short"})}, false, "Couldn't compact the context\n\ntoo short"},
		"never ended":          {[]provider.AgentEvent{started}, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			eng, st, mock := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "the turn didn't start")
			sess := mock.Sessions()[0]
			say := func(text string) {
				sess.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: text}})
				waitUntil(t, 5*time.Second, func() bool { _, got := activeSessionState(eng, th.ID); return got == text }, "the text didn't arrive")
			}
			list := func() (texts, notes []string) {
				got, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range got.Messages {
					texts = append(texts, m.Text)
					if protocol.IsCompactionNote(m) {
						notes = append(notes, m.Status)
					}
				}
				return texts, notes
			}
			say("Before.")
			for i, ev := range tc.events {
				sess.Emit(ev)
				if ev.Kind == provider.EventCompacting && i == 0 {
					waitUntil(t, 5*time.Second, func() bool { _, notes := list(); return len(notes) == 1 && notes[0] == "streaming" }, "the chat doesn't say that it compacts")
				}
			}
			if !tc.stop {
				waitUntil(t, 5*time.Second, func() bool { _, notes := list(); return len(notes) == 1 && notes[0] == "complete" }, "the chat doesn't say that it has")
				say("After.")
			}
			if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "the turn doesn't end")
			want := []string{"go", "Before."}
			if tc.want != "" {
				want = append(want, tc.want, "After.")
			}
			var texts []string
			waitUntil(t, 5*time.Second, func() bool { texts, _ = list(); return len(texts) == len(want) }, "other messages than wanted")
			for i := range want {
				if texts[i] != want[i] {
					t.Fatalf("the chat is %q, want %q", texts, want)
				}
			}
		})
	}
}
