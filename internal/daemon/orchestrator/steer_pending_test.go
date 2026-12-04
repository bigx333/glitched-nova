package orchestrator

import (
	"context"
	"errors"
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

func steerInLedgerOf(as *activeSession, steerID string) bool {
	for _, st := range as.ctrl.PendingSteers() {
		if st.ID == steerID {
			return true
		}
	}
	return false
}

func steerIDFor(t *testing.T, eng *Engine, threadID, msgID string) string {
	t.Helper()
	id, _, ok := eng.findSteerMessage(threadID, msgID)
	if !ok {
		t.Fatalf("no pending steer for message %s", msgID)
	}
	return id
}

// A send that fails before interrupting hands the steer back to the running
// turn: it stays in the ledger and stays pending.
func TestEngine_InterruptSteerSendFailureKeepsSteer(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	steerID := steerIDFor(t, eng, th.ID, msgID)
	runID := activeRunOf(as)
	sendErr := errors.New("commit failed")
	eng.interruptSteerSend = func(context.Context, string, string, []string) (protocol.MessageSendResult, error) {
		return protocol.MessageSendResult{}, sendErr
	}

	res, err := eng.InterruptSteer(context.Background(), th.ID, msgID)
	if !errors.Is(err, sendErr) || !res.StillPending {
		t.Fatalf("InterruptSteer = (%+v, %v), want StillPending and the send error", res, err)
	}
	if !steerInLedgerOf(as, steerID) || !steerPending(eng, th.ID, msgID) {
		t.Fatal("steer lost after a failed send")
	}
	if activeRunOf(as) != runID || len(mock.Sessions()[0].SentTurns()) != 1 {
		t.Fatal("failed send changed the running turn")
	}
	if q := queuedSteerRedispatches(t, eng, th.ID); len(q) != 0 {
		t.Fatalf("steer queued as well as kept in the ledger: %+v", q)
	}
}

// Interrupting into an archived thread is a no-op send; the steer is kept.
func TestEngine_InterruptSteerArchivedThreadKeepsSteer(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	steerID := steerIDFor(t, eng, th.ID, msgID)
	if _, err := eng.store.BulkArchiveThreads(context.Background(), []string{th.ID}, true); err != nil {
		t.Fatalf("archive: %v", err)
	}

	res, err := eng.InterruptSteer(context.Background(), th.ID, msgID)
	if err != nil || !res.StillPending {
		t.Fatalf("InterruptSteer = (%+v, %v), want StillPending", res, err)
	}
	if !steerInLedgerOf(as, steerID) || !steerPending(eng, th.ID, msgID) {
		t.Fatal("steer lost after a no-op send")
	}
}

// A send that fails after the turn was interrupted queues the steer, since the
// turn it was steered into is gone.
func TestEngine_InterruptSteerFailureAfterInterruptQueuesSteer(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	msgID := steerPendingMessage(t, eng, mock, th.ID)
	steerID := steerIDFor(t, eng, th.ID, msgID)
	eng.interruptSteerSend = func(ctx context.Context, threadID, _ string, _ []string) (protocol.MessageSendResult, error) {
		if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: threadID}); err != nil {
			return protocol.MessageSendResult{}, err
		}
		waitUntil(t, 2*time.Second, func() bool { return !eng.hasActiveRun(threadID) }, "turn was not interrupted")
		return protocol.MessageSendResult{}, errors.New("start turn failed")
	}

	res, err := eng.InterruptSteer(context.Background(), th.ID, msgID)
	if err == nil || res.StillPending {
		t.Fatalf("InterruptSteer = (%+v, %v), want an error and not pending", res, err)
	}
	q := queuedSteerRedispatches(t, eng, th.ID)
	if len(q) != 1 || q[0].ID != "qm_"+steerID || q[0].Text != redispatchSteerText {
		t.Fatalf("steer not queued after failed delivery: %+v", q)
	}
	if steerPending(eng, th.ID, msgID) {
		t.Fatal("queued steer still shown as pending")
	}
}

// A click before the steer effect records the steer interrupts nothing and
// keeps the message pending.
func TestEngine_InterruptSteerBeforeRecordedStaysPending(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	runID := activeRunOf(as)
	eng.trackSteerMessage("steer-unrecorded", steerMessage{threadID: th.ID, messageID: "msg-unrecorded", text: "later"})

	res, err := eng.InterruptSteer(context.Background(), th.ID, "msg-unrecorded")
	if err != nil || !res.StillPending {
		t.Fatalf("InterruptSteer = (%+v, %v), want StillPending", res, err)
	}
	if !steerPending(eng, th.ID, "msg-unrecorded") {
		t.Fatal("pending entry dropped before the steer was taken back")
	}
	if activeRunOf(as) != runID || len(mock.Sessions()[0].SentTurns()) != 1 {
		t.Fatal("unrecorded steer interrupted the turn")
	}
}

// A duplicate steer commit schedules no steer, so it must not leave an entry.
func TestEngine_DuplicateSteerCommitNotTracked(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	ctx := context.Background()
	running, err := eng.store.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	p := protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}
	for range 2 {
		unlock := eng.threadLocks.Lock(th.ID)
		_, err := eng.steerLocked(ctx, "cmd-dup", running, p)
		unlock()
		if err != nil {
			t.Fatalf("steerLocked: %v", err)
		}
	}
	eng.steerMsgMu.Lock()
	n := len(eng.steerMsgs)
	eng.steerMsgMu.Unlock()
	if n != 1 {
		t.Fatalf("tracked steers = %d, want 1", n)
	}
}
