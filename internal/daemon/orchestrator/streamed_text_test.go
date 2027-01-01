package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// holdTextWrite runs write up to where it has read the reply's text but hasn't
// stored it. during runs then, as far as it gets without the stored text, and
// the rest of both after it.
func holdTextWrite(t *testing.T, eng *Engine, as *activeSession, write, during func()) {
	t.Helper()
	held, release, written, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	first := true
	stored := as.lockText() // The hook is read with it.
	eng.beforeTextWrite = func() {
		if first {
			first = false
			close(held)
			<-release
		}
	}
	stored()
	go func() { defer close(written); write() }()
	<-held
	go func() { defer close(done); during() }()
	select {
	case <-done: // It didn't wait.
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-written
	<-done
}

func addReplyText(as *activeSession, text string) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.assistantText.WriteString(text)
	as.unsavedText = true
}

// Streamed text that is written late must not replace the finished reply.
func TestLateStreamedWriteKeepsTheFinishedReply(t *testing.T) {
	ctx, eng, as, th, _ := startUnackedSteerThread(t)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.openFollowUpTurn(ctx, as)
	addReplyText(as, "Rep")
	holdTextWrite(t, eng, as, func() { eng.flushStreamedText(ctx, as, 0) }, func() {
		addReplyText(as, "ly.")
		eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	})
	msgs := settledMessages(t, ctx, eng.store, eng, th.ID)
	if last := msgs[len(msgs)-1]; last.Text != "Reply." || last.Status != "complete" {
		t.Fatalf("the finished reply was replaced:%s", describeMessages(msgs))
	}
}

// Nor may an older streamed text replace a newer one.
func TestStreamedTextIsStoredInOrder(t *testing.T) {
	ctx, eng, as, _, _ := startUnackedSteerThread(t)
	as.mu.Lock()
	msgID := as.activeMessageID
	as.mu.Unlock()
	addReplyText(as, " Some.")
	holdTextWrite(t, eng, as, func() { eng.flushStreamedText(ctx, as, 0) }, func() {
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: " More.", Done: true}})
	})
	if msg, err := eng.store.GetMessage(ctx, msgID); err != nil || msg.Text != "Before steer. Some. More." {
		t.Fatalf("stored %q (%v), want the newest text", msg.Text, err)
	}
}

// A session that ended just before the daemon stops still stores its run's end.
func TestShutdownWaitsForARunThatIsEnding(t *testing.T) {
	ctx, eng, as, _, runID := startUnackedSteerThread(t)
	holdTextWrite(t, eng, as, func() {
		eng.sessionsMu.Lock()
		delete(eng.sessions, as.threadID) // As its pump does before that.
		eng.sessionsMu.Unlock()
		_ = as.session.Close()
		<-as.pumpDone
	}, func() {
		if err := eng.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if run, err := eng.store.GetRun(ctx, runID); err != nil || run.CompletedAt == nil {
			t.Errorf("Shutdown left the run %s, %v", run.Status, err)
		}
	})
}

// A fork made while the reply is being stored gets all of it.
func TestForkHasTheWholeReply(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		write      func(*Engine, *activeSession)
	}{
		{"streaming", "Before steer. More.", func(eng *Engine, as *activeSession) { eng.flushStreamedText(t.Context(), as, 0) }},
		{"turn ends", "Before steer. More.", func(eng *Engine, as *activeSession) {
			eng.handleProviderEvent(t.Context(), as, turnEndEvent(nil))
		}},
		{"agent exits", "Before steer. More.", func(_ *Engine, as *activeSession) {
			_ = as.session.Close()
			<-as.pumpDone
		}},
		{"session is torn down", "Before steer. More.", func(eng *Engine, as *activeSession) {
			eng.stopSession(t.Context(), as, true)
			<-as.pumpDone
		}},
		{"session is evicted", "Before steer. More.", func(eng *Engine, as *activeSession) {
			eng.evictAndCloseSession(as)
			<-as.pumpDone
		}},
		{"session is replaced", "Before steer. More.", func(eng *Engine, as *activeSession) {
			as.mu.Lock()
			as.closed = true // The agent exits, and an interrupt starts the next turn.
			as.mu.Unlock()
			adapter, err := eng.registry.Get(as.providerID)
			if err == nil {
				_, err = eng.ensureSession(t.Context(), protocol.Thread{ID: as.threadID}, adapter, as.modelID, as.cwd, "", "", as.access.State().Limit)
			}
			if err != nil {
				t.Error(err)
			}
			<-as.pumpDone
		}},
		{"split for a steer", "Before steer. More.", func(eng *Engine, as *activeSession) {
			eng.handleProviderEvent(t.Context(), as, textEvent("api-msg-2", "Next."))
		}},
		{"split for a tool call", "Before steer. More.", func(eng *Engine, as *activeSession) {
			as.mu.Lock()
			clearPendingSteerLocked(as)
			as.splitBeforeOutput, as.interleavedAt = true, time.Now()
			as.mu.Unlock()
			eng.handleProviderEvent(t.Context(), as, textEvent("", "Next."))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, eng, as, th, _ := startUnackedSteerThread(t)
			addReplyText(as, " More.")
			var fork protocol.Thread
			holdTextWrite(t, eng, as, func() { tc.write(eng, as) }, func() {
				var err error
				if fork, err = eng.ForkThread(ctx, "fork", protocol.ThreadForkParams{ThreadID: th.ID}); err != nil {
					t.Error(err)
				}
			})
			list, err := eng.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: fork.ID, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range list.Messages {
				if m.Role == protocol.RoleAssistant && m.Text == tc.want {
					return
				}
			}
			t.Errorf("the fork has:%s", describeMessages(list.Messages))
		})
	}
}

// Text whose write fails goes with the next one, and a session that is removed
// stores its text, also if the caller gives up or another writer takes longer
// than a write may.
func TestRemovedSessionStoresItsText(t *testing.T) {
	_, eng, as, th, _ := startUnackedSteerThread(t)
	as.mu.Lock()
	msgID := as.activeMessageID
	as.mu.Unlock()
	text := func() string {
		t.Helper()
		msg, err := eng.store.GetMessage(t.Context(), msgID)
		if err != nil {
			t.Fatal(err)
		}
		return msg.Text
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	addReplyText(as, " One.")
	eng.flushStreamedText(gone, as, 0)
	if got := text(); strings.Contains(got, "One.") {
		t.Fatalf("stored %q for a caller that gave up", got)
	}
	eng.flushStreamedText(t.Context(), as, 0)
	if got := text(); got != "Before steer. One." {
		t.Errorf("after a write that failed, the next one stored %q", got)
	}

	addReplyText(as, " Two.")
	eng.lastTextLimit = time.Second
	stored, removed := as.lockText(), make(chan struct{})
	go func() {
		defer close(removed)
		eng.removeSession(gone, as)
	}()
	time.Sleep(1100 * time.Millisecond) // longer than the limit
	stored()
	<-removed
	if got := text(); got != "Before steer. One. Two." || eng.hasLiveSession(th.ID) {
		t.Errorf("stored %q, still there: %v", got, eng.hasLiveSession(th.ID))
	}
}
