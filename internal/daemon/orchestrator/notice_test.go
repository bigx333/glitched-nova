package orchestrator

import (
	"context"
	"testing"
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
