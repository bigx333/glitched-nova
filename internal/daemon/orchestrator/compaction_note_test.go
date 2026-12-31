package orchestrator

import (
	"context"
	"slices"
	"strings"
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
					if m.Status == "aborted" && protocol.IsCompactionNote(m) {
						continue // No app shows it.
					}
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
			// The turn is over a moment before its last text is stored.
			for end := time.Now().Add(5 * time.Second); !slices.Equal(texts, want); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the chat is %q, want %q", texts, want)
				}
				texts, _ = list()
			}
		})
	}
}

// Claude Code may answer a message that came late in a turn of its own, and compact
// before its first word there.
func TestCompactionBeforeTheFirstWordOfAFollowUp(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	eng.followUpWindow = time.Minute
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventCompacting, Timestamp: time.Now().Add(-time.Hour)})
	// The agent said so before the engine got to it.
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventCompacted, Timestamp: time.Now().Add(-time.Hour), Compacted: &provider.CompactedEvent{Before: 90_000, After: 9_000}})
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Late reply."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	got, err := eng.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	n := len(got.Messages)
	if n < 2 || got.Messages[n-2].Text != "Context compacted · 90K → 9K tokens" || got.Messages[n-2].RunID != runID || got.Messages[n-1].Text != "Late reply." {
		t.Fatalf("the chat lacks the line above the reply:%s", describeMessages(got.Messages))
	}
}

// A session that ends while it compacts leaves no "Compacting…" to the one that
// runs the turn again.
func TestTurnRunAgainDoesNotCompactStill(t *testing.T) {
	ctx, eng, as, th, _ := startUnackedSteerThread(t)
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventCompacting})
	count := func() (n int) {
		got, err := eng.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range got.Messages {
			if m.Status == "streaming" && protocol.IsCompactionNote(m) {
				n++
			}
		}
		return n
	}
	if count() != 1 {
		t.Fatal("the chat doesn't say that it compacts")
	}
	as.mu.Lock()
	as.assistantText.Reset()
	as.openItems, as.itemOrdinal = nil, 0
	as.resumedFrom, as.resumeConfirmed = "earlier", false
	as.resumeRetry = &resumeRetryState{}
	as.mu.Unlock()
	if !eng.tryResumeFallback(as, nil, "gone") {
		t.Fatal("the turn isn't run again")
	}
	if n := count(); n != 0 {
		t.Fatalf("%d notes still say so", n)
	}
}

func TestSecretsStayOutOfWhyACompactionFailed(t *testing.T) {
	why := "refused someone@example.com:hunter2-hunter2 and other@example.com"
	ev := redactAgentEvent(provider.AgentEvent{Kind: provider.EventCompacted, Compacted: &provider.CompactedEvent{Error: why}}, map[string]string{"LOGIN": "someone@example.com:hunter2-hunter2"})
	if got := ev.Compacted.Error; strings.Contains(got, "hunter2") || strings.Contains(got, "@") || !strings.HasPrefix(got, "refused ") {
		t.Errorf("it says %q", got)
	}
}

// A compaction before the cache expires leaves a line that says why. The thread
// isn't unread or higher in the lists for it.
func TestIdleCompactionLeavesALineAndNothingElse(t *testing.T) {
	ctx := context.Background()
	turnEnded := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		how  *provider.CompactedEvent
		err  string // of its turn
		used int64  // in the context before; 45K are after
		want string
	}{
		"with its size":            {&provider.CompactedEvent{Before: 367_000, After: 21_400}, "", 0, protocol.IdleCompactionText(367_000, 21_400, "")},
		"failed":                   {&provider.CompactedEvent{Error: "too short"}, "", 0, protocol.IdleCompactionText(0, 0, "too short")},
		"only the context shrinks": {nil, "", 210_000, protocol.IdleCompactionText(210_000, 45_000, "")},
		"its turn fails":           {nil, "overloaded", 210_000, protocol.IdleCompactionText(0, 0, "overloaded")},
		"nothing told":             {nil, "", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			st := openTestStore(t)
			if _, err := st.UpdatePreferences(ctx, []byte(`{"compactBeforeExpire":true}`)); err != nil {
				t.Fatal(err)
			}
			eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(&idleCompactMockAdapter{driverID: provider.ClaudeDriverID, compactHow: tc.how, compactError: tc.err}),
				EffectPollInterval: 15 * time.Millisecond, Now: func() time.Time { return turnEnded.Add(54*time.Minute + 10*time.Second) }})
			if err != nil {
				t.Fatal(err)
			}
			th := seedCompletedClaudeThread(t, st, turnEnded, turnEnded.Add(time.Hour))
			if tc.used > 0 {
				if err := st.UpdateThreadContextUsage(ctx, th.ID, &protocol.ContextUsage{UsedTokens: tc.used, LimitTokens: 1_000_000}); err != nil {
					t.Fatal(err)
				}
			}
			eng.SetIdleCompaction(true)
			eng.StartEffectWorkers(ctx)
			defer func() { _ = eng.Shutdown(context.Background()) }()
			var after protocol.Thread
			waitUntil(t, 5*time.Second, func() bool {
				after, _ = st.GetThread(ctx, th.ID)
				return after.CacheExpires == nil && !eng.compacting(th.ID)
			}, "it doesn't compact")
			got, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"build feature"}
			if tc.want != "" {
				want = append(want, tc.want)
			}
			var texts []string
			for _, m := range got.Messages {
				texts = append(texts, m.Text)
			}
			if !slices.Equal(texts, want) {
				t.Errorf("the chat is %q, want %q", texts, want)
			}
			if after.UnreadCount != 0 || after.NeedsAttention || !after.LastMessageAt.Equal(*th.LastMessageAt) {
				t.Errorf("the thread asks for attention: %+v", after)
			}
		})
	}
}

// The session of a compaction may take longer to end than a new message waits.
func TestIdleCompactionLineStandsWhereItHappened(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{})
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if _, err := st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: protocol.RoleUser, Text: "Newer", CreatedAt: at.Add(time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	eng.noteIdleCompaction(th, compactOutcome{compacted: true, before: 90_000, after: 9_000, at: at}, context.Canceled, true)
	th.ContextUsage = &protocol.ContextUsage{UsedTokens: 90_000}
	less := &protocol.ContextUsage{UsedTokens: 9_000}
	eng.noteIdleCompaction(th, compactOutcome{context: less, settled: true}, context.Canceled, true) // called off
	eng.noteIdleCompaction(th, compactOutcome{context: less, completed: true}, nil, false)           // interrupted
	got, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 2 || !protocol.IsCompactionNote(got.Messages[0]) || got.Messages[1].Text != "Newer" {
		t.Fatalf("the line isn't above the newer message:%s", describeMessages(got.Messages))
	}
	if err := eng.ArchiveIfLast(ctx, th.ID, got.Messages[1].ID, false); err != nil {
		t.Fatal(err)
	}
}

// A thread that moves away is still archived if Nova compacted it meanwhile.
func TestCompactionLineIsNoNewMessage(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{})
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, text := range []string{"One", "Two"} {
		m, err := st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: protocol.RoleUser, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	eng.noteIdleCompaction(th, compactOutcome{compacted: true}, nil, false)
	if err := eng.ArchiveIfLast(ctx, th.ID, ids[0], false); err == nil {
		t.Error("it is archived although a message is newer")
	}
	asked, err := st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: protocol.RoleSystem, Text: protocol.CompactionText(0, 0, false, "keep the plan"), Parts: []protocol.ContentPart{{Type: protocol.PartCompact}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.ArchiveIfLast(ctx, th.ID, ids[1], false); err == nil {
		t.Error("it is archived although the user has compacted it")
	}
	eng.noteIdleCompaction(th, compactOutcome{compacted: true}, nil, false)
	if err := eng.ArchiveIfLast(ctx, th.ID, asked.ID, false); err != nil {
		t.Error(err)
	}
}
