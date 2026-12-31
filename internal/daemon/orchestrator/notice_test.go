package orchestrator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A notice stands above the answer, and is there once however often the agent's
// process starts.
func TestNoticeIsSaidOnceInAThread(t *testing.T) {
	ctx := context.Background()
	eng, st, mock := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
	say := func(title string) []protocol.Message {
		t.Helper()
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		before := len(mock.Sessions())
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			s := mock.Sessions()
			return len(s) == before+1 && len(s[before].SentTurns()) == 1
		}, "the turn didn't start")
		sess := mock.Sessions()[before]
		for range 2 {
			sess.Emit(provider.AgentEvent{Kind: provider.EventNotice, Notice: provider.FullAccessOff})
		}
		sess.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "Hello."}})
		waitUntil(t, 5*time.Second, func() bool { _, got := activeSessionState(eng, th.ID); return got == "Hello." }, "the text didn't arrive")
		if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "the turn doesn't end")
		got, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return got.Messages
	}
	for _, title := range []string{"one", "two"} {
		msgs := say(title)
		if len(msgs) != 3 || !protocol.IsNotice(msgs[1]) || msgs[1].Text != provider.FullAccessOff || msgs[2].Text != "Hello." {
			t.Fatalf("thread %s:%s", title, describeMessages(msgs))
		}
	}
}

func TestConcurrentPoolSwitchesStayInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openTestStore(t)
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Chat", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		as := &activeSession{
			threadID: th.ID, activeRunID: "run", providerID: provider.MockDriverID,
			providerSessionID: "session", poolSignature: "pooled:mock",
		}
		// Pause the first writer at the message timestamp, after it has
		// recorded the switch. Let the reply from the shared pool race it.
		resume := make(chan struct{})
		var ticks atomic.Int32
		e := &Engine{
			store: st, hub: NewEventPubSub(0), sessions: map[string]*activeSession{th.ID: as},
			nowFn: func() time.Time {
				if ticks.Add(1) == 2 {
					<-resume
				}
				return time.Now()
			},
		}
		defer e.hub.Close()
		e.PoolServed(as.providerID, as.providerSessionID, true)
		go e.PoolServed(as.providerID, as.providerSessionID, false)
		synctest.Wait()
		go e.PoolServed(as.providerID, as.providerSessionID, true)
		synctest.Wait()
		close(resume)
		synctest.Wait()
		page, err := st.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			t.Fatal(err)
		}
		msgs := page.Messages
		if len(msgs) != 2 || !strings.Contains(msgs[0].Text, "this machine's own accounts") || !strings.HasPrefix(msgs[1].Text, "Shared accounts are available") {
			t.Fatalf("pool notices out of order: %s", describeMessages(msgs))
		}
	})
}

// A brief return mustn't hide a lasting switch.
func TestPoolNoticeAfterFlapping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, st, mock := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
		e.SetAccountPoolRouter(&fakePoolRouter{signature: "pooled:mock"})
		ctx := t.Context()
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Chat", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			s := mock.Sessions()
			return len(s) == 1 && len(s[0].SentTurns()) == 1
		}, "no turn")
		id := mock.Sessions()[0].ProviderSessionID()
		served := func(shared bool) { e.PoolServed(provider.MockDriverID, id, shared) }
		served(true)
		e.PoolServed("other", id, false)
		served(false)
		served(true)
		served(false)
		served(false)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		// This time the turn ends before the delay runs out.
		served(true)
		served(false)
		if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		page, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var notices []string
		for _, m := range page.Messages {
			if protocol.IsNotice(m) {
				notices = append(notices, m.Text)
			}
		}
		if len(notices) != 5 || notices[0] != notices[2] || notices[0] != notices[4] || !strings.Contains(notices[0], "this machine's own accounts") {
			t.Fatalf("after the switch settled: %q", notices)
		}
	})
}
