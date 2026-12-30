package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Compacting has the agent do it, and the note says so only once it has
// (110).
func TestCompactAsksTheAgent(t *testing.T) {
	ctx := context.Background()
	eng, st, mock := newMockEngine(t)
	th := compactThreadAfterATurn(t, eng, st)
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	if err := eng.CompactThread(ctx, "c-1", protocol.ThreadCompactParams{ThreadID: th.ID, Instructions: "keep the plan"}); err != nil {
		t.Fatal(err)
	}
	// The chat gets the note, and then the thread says how full the context is.
	deadline := time.After(3 * time.Second)
	for noted, told := false, false; !told; {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("the subscription ended before the thread was announced")
			}
			if h := ev.Hint; h != nil {
				noted = noted || h.Table == protocol.TableMessages && h.Op == protocol.HintInsert
				told = noted && h.Table == protocol.TableThreads && h.EntityID == th.ID
			}
		case <-deadline:
			t.Fatal("the thread's new context usage isn't announced")
		}
	}
	var asked []provider.TurnInput
	for _, s := range mock.Sessions() {
		for _, turn := range s.SentTurns() {
			if turn.Compact {
				asked = append(asked, turn)
				if r := s.Request(); !r.ResumeOnly || !r.CompactAsked || r.ProviderSessionID == "" {
					t.Errorf("the session isn't the conversation's: %+v", r)
				}
			}
		}
	}
	if len(asked) != 1 || asked[0].Text != "keep the plan" {
		t.Fatalf("the agent was asked %+v", asked)
	}
	notes := func() int {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, m := range list.Messages {
			if strings.HasPrefix(m.Text, "Context compacted") {
				n++
			}
		}
		return n
	}
	if n := notes(); n != 1 {
		t.Fatalf("%d notes", n)
	}
	// The same command again does nothing more.
	if err := eng.CompactThread(ctx, "c-1", protocol.ThreadCompactParams{ThreadID: th.ID}); err != nil || notes() != 1 {
		t.Fatalf("again: %v, %d notes", err, notes())
	}
	// The thread goes on afterwards.
	if _, err := eng.SendMessage(ctx, "after", protocol.MessageSendParams{ThreadID: th.ID, Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { cur, _ := st.GetThread(ctx, th.ID); return cur.ActiveRunID == "" }, "the next turn doesn't end")
}

// What the agent couldn't do, or can't, isn't claimed (110).
func TestCompactSaysWhyNot(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{Error: "too short"})
	fresh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "New", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	used := compactThreadAfterATurn(t, eng, st)
	before, _ := st.GetThread(ctx, used.ID)
	for id, want := range map[string]string{fresh.ID: "nothing to compact", used.ID: "too short"} {
		var rpc *protocol.RPCError
		if err := eng.CompactThread(ctx, "", protocol.ThreadCompactParams{ThreadID: id}); !errors.As(err, &rpc) || !strings.Contains(rpc.Message, want) {
			t.Errorf("want %q, got %v", want, err)
		}
		list, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: id, Limit: 50})
		for _, m := range list.Messages {
			if strings.HasPrefix(m.Text, "Context compacted") {
				t.Errorf("the chat of %q says that it was", want)
			}
		}
	}
	after, _ := st.GetThread(ctx, used.ID)
	if before.ContextUsage != nil && after.ContextUsage.UsedTokens != before.ContextUsage.UsedTokens {
		t.Errorf("the meter fell from %d to %d", before.ContextUsage.UsedTokens, after.ContextUsage.UsedTokens)
	}
}

func compactThreadAfterATurn(t *testing.T, eng *Engine, st *store.Store) protocol.Thread {
	t.Helper()
	ctx := context.Background()
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Long", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		cur, _ := st.GetThread(ctx, th.ID)
		return len(runs) == 1 && runs[0].CompletedAt != nil && cur.ActiveRunID == ""
	}, "the turn did not end")
	return th
}
