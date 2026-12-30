package orchestrator

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
)

// holdStreamedWrite makes a write of streamed text wait, which has read the
// text already. write goes on with it and returns when it is stored.
func holdStreamedWrite(t *testing.T, eng *Engine, as *activeSession) (write func()) {
	t.Helper()
	held, release, stored := make(chan struct{}), make(chan struct{}), make(chan struct{})
	first := true
	as.flushMu.Lock() // The hook is read with it.
	eng.beforeStreamedWrite = func() {
		if first {
			first = false
			close(held)
			<-release
		}
	}
	as.flushMu.Unlock()
	as.mu.Lock()
	as.unsavedText = true
	as.mu.Unlock()
	go func() {
		defer close(stored)
		eng.flushStreamedText(t.Context(), as)
	}()
	<-held
	return func() {
		close(release)
		<-stored
	}
}

// Streamed text that is written late must not replace the finished reply.
func TestLateStreamedWriteKeepsTheFinishedReply(t *testing.T) {
	ctx, eng, as, th, _ := startUnackedSteerThread(t)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.openFollowUpTurn(ctx, as)
	write := holdStreamedWrite(t, eng, as) // Of the follow-up, which has said nothing yet.
	as.mu.Lock()
	as.assistantText.WriteString("Reply.")
	as.mu.Unlock()
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	write()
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
	write := holdStreamedWrite(t, eng, as)
	done := make(chan struct{})
	go func() {
		defer close(done)
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: " More.", Done: true}})
	}()
	select {
	case <-done: // The newer text didn't wait.
	case <-time.After(100 * time.Millisecond):
	}
	write()
	<-done
	if msg, err := eng.store.GetMessage(ctx, msgID); err != nil || msg.Text != "Before steer. More." {
		t.Fatalf("stored %q (%v), want the newest text", msg.Text, err)
	}
}
