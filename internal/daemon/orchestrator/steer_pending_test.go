package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// steerPendingMessage steers redispatchSteerText, waits for the provider to
// receive it, and returns its user message ID.
func steerPendingMessage(t *testing.T, eng *Engine, mock *provider.MockAdapter, threadID string) string {
	t.Helper()
	res, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: threadID, Text: redispatchSteerText})
	if err != nil || res.Message == nil {
		t.Fatalf("SteerMessage = (%+v, %v)", res, err)
	}
	waitUntil(t, 2*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 1 }, "steer did not reach the provider session")
	return res.Message.ID
}

func steerPending(eng *Engine, threadID, msgID string) bool {
	msgs := []protocol.Message{{ID: msgID, ThreadID: threadID}}
	eng.MarkSteerPending(threadID, msgs)
	return msgs[0].SteerPending
}

func activeRunOf(as *activeSession) string {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.activeRunID
}

func TestEngine_SteerPendingUntilProviderTakesIt(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)

	if !steerPending(eng, th.ID, msgID) {
		t.Fatal("unacked steer's user message is not pending")
	}
	if steerPending(eng, "other-thread", msgID) {
		t.Fatal("pending steer leaked into another thread")
	}

	// The provider takes the steer at its next step boundary.
	steer, ok := as.ctrl.AckSteer("")
	if !ok {
		t.Fatal("steer not in ledger")
	}
	eng.handleProviderEvent(context.Background(), as, provider.AgentEvent{
		Kind:    provider.EventSteered,
		Steered: &provider.SteeredEvent{SteerID: steer.ID, Text: steer.Text},
	})
	if steerPending(eng, th.ID, msgID) {
		t.Fatal("acked steer is still pending")
	}
}

func TestEngine_AckedSteerNotPending(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	waitUntil(t, 2*time.Second, func() bool { return len(as.ctrl.PendingSteers()) == 0 }, "steer was not acked")
	waitUntil(t, 2*time.Second, func() bool { return !steerPending(eng, th.ID, msgID) }, "acked steer is still pending")
}

// A dropped steer waits in the queue, so its message is no longer pending.
func TestEngine_DroppedSteerNotPending(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	waitUntil(t, 2*time.Second, func() bool { return len(queuedSteerRedispatches(t, eng, th.ID)) == 1 }, "dropped steer was not queued")
	if steerPending(eng, th.ID, msgID) {
		t.Fatal("dropped steer is still pending")
	}
}

// "Interrupt now" stops the turn and sends the steer as the next turn once,
// reusing its user message.
func TestEngine_InterruptSteerDeliversPendingSteer(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	runID := activeRunOf(as)

	if _, err := eng.InterruptSteer(context.Background(), th.ID, msgID); err != nil {
		t.Fatalf("InterruptSteer: %v", err)
	}
	if steerPending(eng, th.ID, msgID) {
		t.Fatal("steer still pending after InterruptSteer")
	}
	var turns []provider.TurnInput
	waitUntil(t, 3*time.Second, func() bool {
		turns = nil
		for _, s := range mock.Sessions() {
			turns = append(turns, s.SentTurns()...)
		}
		return len(turns) == 2
	}, "steer was not delivered as a new turn")
	if got := turns[1].Text; got != redispatchSteerText {
		t.Fatalf("delivered turn text = %q, want %q", got, redispatchSteerText)
	}
	waitUntil(t, 2*time.Second, func() bool {
		runs, _ := eng.store.ListRuns(context.Background(), th.ID)
		return len(runs) == 2 && runs[0].ID == runID && runs[0].Status == protocol.RunStatusInterrupted &&
			runs[1].Status != protocol.RunStatusFailed
	}, "expected the running turn interrupted and the steer's turn after it")
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
	if q := queuedSteerRedispatches(t, eng, th.ID); len(q) != 0 {
		t.Fatalf("interrupted steer was also queued: %+v", q)
	}

	// The steer left the ledger, so a later session end doesn't re-send it.
	for _, s := range mock.Sessions() {
		_ = s.Close()
	}
	time.Sleep(200 * time.Millisecond)
	n := 0
	for _, s := range mock.Sessions() {
		n += len(s.SentTurns())
	}
	if n != 2 {
		t.Fatalf("steer re-sent after InterruptSteer: %d turns", n)
	}
}

// Once the provider took the steer, "Interrupt now" must not stop the turn.
func TestEngine_InterruptSteerAfterAckIsNoop(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	waitUntil(t, 2*time.Second, func() bool { return len(as.ctrl.PendingSteers()) == 0 }, "steer was not acked")
	runID := activeRunOf(as)

	if _, err := eng.InterruptSteer(context.Background(), th.ID, msgID); err != nil {
		t.Fatalf("InterruptSteer: %v", err)
	}
	if !eng.hasActiveRun(th.ID) || activeRunOf(as) != runID {
		t.Fatal("InterruptSteer stopped a turn whose steer was already taken")
	}
	if got := len(mock.Sessions()[0].SentTurns()); got != 1 {
		t.Fatalf("expected no new turn, got %d turns", got)
	}
}
