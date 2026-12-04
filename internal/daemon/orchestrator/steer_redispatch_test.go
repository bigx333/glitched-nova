package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

const redispatchSteerText = "Actually do task B instead"

// startSteerTurn starts a turn running script on a mock (or wrapped mock)
// adapter and returns the thread's live session.
func startSteerTurn(t *testing.T, mock *provider.MockAdapter, adapter provider.ProviderAdapter) (*Engine, protocol.Thread, *activeSession) {
	t.Helper()
	ctx := context.Background()
	eng, err := NewEngine(Config{
		Store:              openTestStore(t),
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer redispatch", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	if len(mock.Sessions()) != 1 {
		t.Fatalf("expected 1 provider session, got %d", len(mock.Sessions()))
	}
	return eng, th, as
}

func longScript(mod func(*provider.MockTurnScript)) provider.MockTurnScript {
	s := provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true}
	if mod != nil {
		mod(&s)
	}
	return s
}

// steerAndWait steers redispatchSteerText and waits until the provider session
// has received it n times.
func steerAndWait(t *testing.T, eng *Engine, mock *provider.MockAdapter, threadID string, n int) {
	t.Helper()
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: threadID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == n }, "steer did not reach the provider session")
}

func waitPumpDone(t *testing.T, as *activeSession) {
	t.Helper()
	select {
	case <-as.pumpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("session event pump did not finish")
	}
}

func countUserMessages(t *testing.T, eng *Engine, threadID, text string) int {
	t.Helper()
	list, err := eng.store.ListMessages(context.Background(), protocol.MessageListParams{ThreadID: threadID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	n := 0
	for _, m := range list.Messages {
		if m.Role == protocol.RoleUser && m.Text == text {
			n++
		}
	}
	return n
}

func queuedSteerRedispatches(t *testing.T, eng *Engine, threadID string) []protocol.QueuedMessage {
	t.Helper()
	items, err := eng.store.ListQueuedMessages(context.Background(), threadID)
	if err != nil {
		t.Fatalf("ListQueuedMessages: %v", err)
	}
	var out []protocol.QueuedMessage
	for _, qm := range items {
		if qm.Mode == protocol.QueuedMessageModeSteerRedispatch {
			out = append(out, qm)
		}
	}
	return out
}

// A delivered (acked) steer must not be re-sent when its session closes.
func TestEngine_AckedSteerNotRedispatchedOnSessionClose(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	steerAndWait(t, eng, mock, th.ID, 1)
	waitUntil(t, 2*time.Second, func() bool { return len(as.ctrl.PendingSteers()) == 0 }, "steer was not acked")

	_ = mock.Sessions()[0].Close()
	waitPumpDone(t, as) // the ledger drain runs before the pump finishes
	if got := len(mock.Sessions()); got != 1 {
		t.Fatalf("acked steer was re-dispatched: %d provider sessions", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}

// An unacked steer is re-sent once as a fresh turn, reusing the user message
// steerLocked already persisted.
func TestEngine_UnackedSteerRedispatchedWithoutDuplicateMessage(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	steerAndWait(t, eng, mock, th.ID, 1)

	_ = mock.Sessions()[0].Close()
	waitPumpDone(t, as)
	waitUntil(t, 3*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) == 2 && len(sessions[1].SentTurns()) == 1
	}, "unacked steer was not re-dispatched as a fresh turn")
	if got := mock.Sessions()[1].SentTurns()[0].Text; got != redispatchSteerText {
		t.Fatalf("re-dispatched turn text = %q, want %q", got, redispatchSteerText)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}

// A steer the runtime drops while the run is active (e.g. cancelled by Stop)
// waits in the queue as a visible steer-redispatch item; sending it reuses the
// existing user message.
func TestEngine_DroppedSteerQueuedForRedispatch(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	steerAndWait(t, eng, mock, th.ID, 1)

	var queued []protocol.QueuedMessage
	waitUntil(t, 2*time.Second, func() bool {
		queued = queuedSteerRedispatches(t, eng, th.ID)
		return len(queued) == 1
	}, "dropped steer was not queued for re-dispatch")
	if queued[0].Text != redispatchSteerText || !strings.HasPrefix(queued[0].ID, "qm_") {
		t.Fatalf("unexpected queued steer: %+v", queued[0])
	}
	if got := len(mock.Sessions()[0].SentTurns()); got != 1 {
		t.Fatalf("dropped steer started a turn while the run was active: %d turns", got)
	}

	if _, err := eng.QueueSendNow(context.Background(), "", th.ID, queued[0].ID); err != nil {
		t.Fatalf("QueueSendNow: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 2 }, "queued steer was not sent")
	if got := mock.Sessions()[0].RecordedSteers()[1].Text; got != redispatchSteerText {
		t.Fatalf("sent steer text = %q", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}

// A steer effect that finds no session starts a fresh turn without persisting
// a user message (steerLocked already did).
func TestEngine_SteerEffectWithoutSessionRedispatches(t *testing.T) {
	ctx := context.Background()
	mock := provider.NewMockAdapter()
	eng, err := NewEngine(Config{Store: openTestStore(t), Registry: provider.NewRegistry(mock), EffectPollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "No session", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if err := eng.runProviderTurnSteer(ctx, turnSteerEffectPayload{ThreadID: th.ID, SteerID: "steer_orphan", Text: redispatchSteerText}); err != nil {
		t.Fatalf("runProviderTurnSteer: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) == 1 && len(sessions[0].SentTurns()) == 1
	}, "steer was not re-dispatched as a fresh turn")
	if got := mock.Sessions()[0].SentTurns()[0].Text; got != redispatchSteerText {
		t.Fatalf("turn text = %q", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 0 {
		t.Fatalf("re-dispatch inserted %d user messages", got)
	}
}

// A steer effect that finds the session closed while the run is still active
// queues the steer as a steer-redispatch item, without a user message.
func TestEngine_SteerEffectOnClosedSessionQueues(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	as.mu.Lock()
	as.closed = true
	as.mu.Unlock()

	if err := eng.runProviderTurnSteer(context.Background(), turnSteerEffectPayload{ThreadID: th.ID, SteerID: "steer_closed", Text: redispatchSteerText}); err != nil {
		t.Fatalf("runProviderTurnSteer: %v", err)
	}
	queued := queuedSteerRedispatches(t, eng, th.ID)
	if len(queued) != 1 || queued[0].Text != redispatchSteerText {
		t.Fatalf("expected the steer queued for re-dispatch, got %+v", queued)
	}
	if got := len(mock.Sessions()[0].RecordedSteers()); got != 0 {
		t.Fatalf("steer was sent to a closed session: %d", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 0 {
		t.Fatalf("re-dispatch inserted %d user messages", got)
	}
}

// unsupportedSteerAdapter wraps the mock so in-flight steers fail with
// ErrUnsupported even though the provider advertises SteerInFlight.
type unsupportedSteerAdapter struct{ *provider.MockAdapter }

func (a unsupportedSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return unsupportedSteerSession{s}, nil
}

type unsupportedSteerSession struct{ provider.Session }

func (unsupportedSteerSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return provider.ErrUnsupported
}

// A steer the session rejects with ErrUnsupported is queued and sent after the
// run completes, reusing the existing user message.
func TestEngine_UnsupportedSteerQueuedWithoutDuplicateMessage(t *testing.T) {
	mock := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"a", "b", "c"}, StepDelay: 150 * time.Millisecond})
	eng, th, _ := startSteerTurn(t, mock, unsupportedSteerAdapter{mock})
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	var queued []protocol.QueuedMessage
	waitUntil(t, 2*time.Second, func() bool {
		queued = queuedSteerRedispatches(t, eng, th.ID)
		return len(queued) == 1
	}, "unsupported steer was not queued")
	if !strings.HasPrefix(queued[0].ID, "qm_") || queued[0].ID == "qm_" {
		t.Fatalf("queued steer ID %q is not derived from the steer ID", queued[0].ID)
	}

	waitUntil(t, 3*time.Second, func() bool { return len(mock.Sessions()[0].SentTurns()) == 2 }, "queued steer was not sent after the run completed")
	if got := mock.Sessions()[0].SentTurns()[1].Text; got != redispatchSteerText {
		t.Fatalf("follow-up turn text = %q", got)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 1 {
		t.Fatalf("expected 1 steered user message, got %d", got)
	}
}
