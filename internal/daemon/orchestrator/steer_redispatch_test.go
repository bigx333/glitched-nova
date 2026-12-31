package orchestrator

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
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
	// The run goes active before its turn is sent to the provider; wait for
	// both, so callers see the turn running.
	waitUntil(t, 5*time.Second, func() bool {
		sessions := mock.Sessions()
		return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) && len(sessions) == 1 && len(sessions[0].SentTurns()) == 1
	}, "run did not become active with its turn sent")
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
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

// rejectingSteerAdapter wraps the mock so in-flight steers fail with
// ErrUnsupported even though the provider advertises SteerInFlight.
type rejectingSteerAdapter struct{ *provider.MockAdapter }

func (a rejectingSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return rejectingSteerSession{s}, nil
}

type rejectingSteerSession struct{ provider.Session }

func (rejectingSteerSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return provider.ErrUnsupported
}

// A steer the session rejects with ErrUnsupported is queued and sent after the
// run completes, reusing the existing user message.
func TestEngine_UnsupportedSteerQueuedWithoutDuplicateMessage(t *testing.T) {
	mock := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"a", "b", "c"}, StepDelay: 150 * time.Millisecond})
	eng, th, _ := startSteerTurn(t, mock, rejectingSteerAdapter{mock})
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

func steerAttachmentCaps(mock *provider.MockAdapter) {
	caps := mock.Capabilities()
	caps.SteerAttachments = true
	mock.SetCapabilities(caps)
}

// An image-only steer the runtime drops is queued with its attachment.
func TestEngine_DroppedImageOnlySteerQueued(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
	steerAttachmentCaps(mock)
	eng, th, _ := startSteerTurn(t, mock, mock)
	att := createTestImageAttachment(t, eng.store, th.ID)
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: th.ID, AttachmentIDs: []string{att.ID}}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	var queued []protocol.QueuedMessage
	waitUntil(t, 2*time.Second, func() bool {
		queued = queuedSteerRedispatches(t, eng, th.ID)
		return len(queued) == 1
	}, "dropped image-only steer was not queued")
	if queued[0].Text != "" || len(queued[0].Attachments) != 1 || queued[0].Attachments[0].ID != att.ID {
		t.Fatalf("queued steer = %+v, want only the attachment", queued[0])
	}
}

// A dropped steer that cannot be queued stays in the ledger for the
// session-end drain instead of vanishing.
func TestEngine_DroppedSteerKeptWhenQueueFails(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	eng, _, as := startSteerTurn(t, mock, mock)
	// An unknown attachment resolves to nothing, so the empty item is rejected.
	dropped := provider.RoutedSteer{ID: "steer_unqueueable", Attachments: []provider.TurnAttachment{{ID: "att_missing"}}}
	eng.handleProviderEvent(context.Background(), as, provider.AgentEvent{
		Kind:         provider.EventSteerDropped,
		SteerDropped: &provider.SteerDroppedEvent{Steer: dropped, State: "cancelled"},
	})
	pending := as.ctrl.PendingSteers()
	if len(pending) != 1 || pending[0].ID != dropped.ID {
		t.Fatalf("ledger = %+v, want the unqueueable steer kept", pending)
	}
}

// An image-only steer the session rejects with ErrUnsupported is queued with
// its attachment and is no longer in the ledger by then.
func TestEngine_UnsupportedImageOnlySteerQueued(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	steerAttachmentCaps(mock)
	eng, th, as := startSteerTurn(t, mock, rejectingSteerAdapter{mock})
	att := createTestImageAttachment(t, eng.store, th.ID)
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: th.ID, AttachmentIDs: []string{att.ID}}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	var queued []protocol.QueuedMessage
	waitUntil(t, 2*time.Second, func() bool {
		queued = queuedSteerRedispatches(t, eng, th.ID)
		return len(queued) == 1
	}, "unsupported image-only steer was not queued")
	if len(queued[0].Attachments) != 1 || queued[0].Attachments[0].ID != att.ID {
		t.Fatalf("queued steer = %+v, want its attachment", queued[0])
	}
	if pending := as.ctrl.PendingSteers(); len(pending) != 0 {
		t.Fatalf("queued steer still in the ledger: %+v", pending)
	}
}

// A session that ends while a steer it refused is being queued must not send
// that steer as well.
func TestEngine_RefusedSteerSentOnceWhenSessionEnds(t *testing.T) {
	for name, refusal := range map[string]error{"unsupported": provider.ErrUnsupported, "stopped": provider.ErrTurnStopped} {
		t.Run(name+", ends before it is queued", func(t *testing.T) {
			mock := provider.NewMockAdapter(longScript(nil))
			adapter := &refusingSteerAdapter{MockAdapter: mock, err: refusal}
			eng, th, as := startSteerTurn(t, mock, adapter)
			adapter.beforeRefusal = func() { endSession(t, as) }
			var queued atomic.Bool
			eng.enqueueMessage = func(ctx context.Context, qm protocol.QueuedMessage) (protocol.QueuedMessage, error) {
				queued.Store(true)
				return eng.store.EnqueueMessage(ctx, qm)
			}
			steerAndAwaitEffect(t, eng, th.ID)
			if queued.Load() {
				t.Error("the steer was queued although the session's end had sent it")
			}
			waitUntil(t, 2*time.Second, func() bool { return steerDeliveries(t, eng, mock, th.ID) == 1 }, "the steer was not sent once")
		})
		t.Run(name+", ends once it is queued", func(t *testing.T) {
			mock := provider.NewMockAdapter(longScript(nil))
			eng, th, as := startSteerTurn(t, mock, &refusingSteerAdapter{MockAdapter: mock, err: refusal})
			eng.enqueueMessage = func(ctx context.Context, qm protocol.QueuedMessage) (protocol.QueuedMessage, error) {
				qm, err := eng.store.EnqueueMessage(ctx, qm)
				if pending := as.ctrl.PendingSteers(); len(pending) != 0 {
					t.Errorf("the session's end would send the queued steer again: %+v", pending)
				}
				endSession(t, as)
				return qm, err
			}
			steerAndAwaitEffect(t, eng, th.ID)
			waitUntil(t, 2*time.Second, func() bool { return steerDeliveries(t, eng, mock, th.ID) == 1 }, "the steer was not sent once")
		})
	}
}

// refusingSteerAdapter wraps the mock so that steers fail with err.
type refusingSteerAdapter struct {
	*provider.MockAdapter
	err           error
	beforeRefusal func()
}

func (a *refusingSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return refusingSteerSession{s, a}, nil
}

type refusingSteerSession struct {
	provider.Session
	adapter *refusingSteerAdapter
}

func (s refusingSteerSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	if s.adapter.beforeRefusal != nil {
		s.adapter.beforeRefusal()
	}
	return s.adapter.err
}

// endSession ends as and waits until its ledger is drained. Unlike
// waitPumpDone it may run outside the test's goroutine.
func endSession(t *testing.T, as *activeSession) {
	_ = as.session.Close()
	select {
	case <-as.pumpDone:
	case <-time.After(5 * time.Second):
		t.Error("session event pump did not finish")
	}
}

// steerAndAwaitEffect steers redispatchSteerText and waits until the engine
// is done with it.
func steerAndAwaitEffect(t *testing.T, eng *Engine, threadID string) {
	t.Helper()
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: threadID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	waitUntil(t, 10*time.Second, func() bool {
		effects, err := eng.store.EventSink().ListOutboxEffects(context.Background(), threadID, store.OutboxStatusCompleted)
		if err != nil {
			t.Fatalf("ListOutboxEffects: %v", err)
		}
		return slices.ContainsFunc(effects, func(ef store.OutboxEffect) bool { return ef.Kind == EffectProviderTurnSteer })
	}, "the steer effect did not complete")
}

// steerDeliveries counts the turns sent with redispatchSteerText and the
// queued messages that will send it.
func steerDeliveries(t *testing.T, eng *Engine, mock *provider.MockAdapter, threadID string) int {
	t.Helper()
	n := len(queuedSteerRedispatches(t, eng, threadID))
	for _, s := range mock.Sessions() {
		for _, turn := range s.SentTurns() {
			if strings.Contains(turn.Text, redispatchSteerText) {
				n++
			}
		}
	}
	return n
}

// A dropped Captain notification steer is re-queued as an internal
// notification, not as a user-visible steer.
func TestEngine_DroppedNotificationSteerStaysNotification(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	if _, err := eng.sendWithoutUserMessage(context.Background(), th.ID, "[Agent notification] crew done", nil, "steer", queuedMessageModeNotification); err != nil {
		t.Fatalf("sendWithoutUserMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		items, err := eng.store.ListQueuedMessages(context.Background(), th.ID)
		return err == nil && len(items) == 1
	}, "dropped notification steer was not queued")
	items, _ := eng.store.ListQueuedMessages(context.Background(), th.ID)
	if items[0].Mode != protocol.QueuedMessageModeNotification {
		t.Fatalf("queued mode = %q, want %q", items[0].Mode, protocol.QueuedMessageModeNotification)
	}
}

// A steer dropped inside the running turn is no longer pending: the turn's
// end must not wait for a follow-up turn that will never answer it.
func TestEngine_InTurnDroppedSteerDoesNotHoldRun(t *testing.T) {
	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"a", "b", "c", "d"},
		StepDelay:  100 * time.Millisecond,
		DropSteers: true,
	})
	eng, th, _ := startSteerTurn(t, mock, mock)
	eng.followUpWindow = 10 * time.Second
	ended := make(chan struct{}, 1)
	eng.AddOnThreadRunEnd(func(threadID, _ string, _ protocol.RunStatus, _ string) {
		if threadID == th.ID {
			ended <- struct{}{}
		}
	})
	steerAndWait(t, eng, mock, th.ID, 1)
	waitUntil(t, 2*time.Second, func() bool { return len(queuedSteerRedispatches(t, eng, th.ID)) == 1 }, "dropped steer was not queued")
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatalf("run end held for a dropped steer (follow-up armed: %v)", eng.followUpPending(th.ID))
	}
}

// "Send now" on a queued steer the provider cannot steer interrupts the
// running turn and waits for it to settle before starting the steer's turn.
func TestEngine_SendNowSteerRedispatchAwaitsInterrupt(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.StopDelay = 300 * time.Millisecond }))
	caps := mock.Capabilities()
	caps.SteerInFlight = false
	mock.SetCapabilities(caps)
	eng, th, _ := startSteerTurn(t, mock, mock)
	ctx := context.Background()
	if err := eng.enqueueSteerRedispatch(ctx, th.ID, "steer_send_now", redispatchSteerText, nil, queuedMessageModeSteerRedispatch); err != nil {
		t.Fatalf("enqueueSteerRedispatch: %v", err)
	}
	firstRun, err := eng.store.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}

	if _, err := eng.QueueSendNow(ctx, "", th.ID, "qm_steer_send_now"); err != nil {
		t.Fatalf("QueueSendNow: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		turns := mock.Sessions()[len(mock.Sessions())-1].SentTurns()
		return len(turns) > 0 && turns[len(turns)-1].Text == redispatchSteerText
	}, "steer turn was not started")
	old, err := eng.store.GetRun(ctx, firstRun.ActiveRunID)
	if err != nil || old.Status != protocol.RunStatusInterrupted {
		t.Fatalf("interrupted run = (%+v, %v), want interrupted", old, err)
	}
	runs, _ := eng.store.ListRuns(ctx, th.ID)
	if len(runs) != 2 || runs[len(runs)-1].Status == protocol.RunStatusFailed {
		t.Fatalf("runs = %+v, want the steer's turn running after the interrupted one", runs)
	}
	if got := countUserMessages(t, eng, th.ID, redispatchSteerText); got != 0 {
		t.Fatalf("send now inserted %d user messages", got)
	}
}

// A notification steer still unacked when a later turn starts (which resets
// the per-turn steer state) is re-queued as a notification when dropped.
func TestEngine_NotificationSteerDroppedInLaterTurnStaysNotification(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	if _, err := eng.sendWithoutUserMessage(context.Background(), th.ID, "[Agent notification] crew done", nil, "steer", queuedMessageModeNotification); err != nil {
		t.Fatalf("sendWithoutUserMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 1 }, "notification steer was not sent")
	steer := mock.Sessions()[0].RecordedSteers()[0]
	as.mu.Lock()
	as.notificationSteers = nil // a later turn start resets the per-turn steer state
	as.mu.Unlock()

	eng.handleProviderEvent(context.Background(), as, provider.AgentEvent{
		Kind:         provider.EventSteerDropped,
		SteerDropped: &provider.SteerDroppedEvent{Steer: steer, State: "cancelled"},
	})
	items, err := eng.store.ListQueuedMessages(context.Background(), th.ID)
	if err != nil || len(items) != 1 || items[0].Mode != protocol.QueuedMessageModeNotification {
		t.Fatalf("queued = (%+v, %v), want one notification item", items, err)
	}
}

// The session-end drain re-dispatches user steers and notification steers
// separately: the notification never merges into a visible user turn.
func TestEngine_DrainSeparatesNotificationSteers(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	const wake = "[Agent notification] crew done"
	steerAndWait(t, eng, mock, th.ID, 1)
	if _, err := eng.sendWithoutUserMessage(context.Background(), th.ID, wake, nil, "steer", queuedMessageModeNotification); err != nil {
		t.Fatalf("sendWithoutUserMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 2 }, "notification steer was not sent")

	_ = mock.Sessions()[0].Close()
	waitPumpDone(t, as)
	waitUntil(t, 3*time.Second, func() bool {
		sessions := mock.Sessions()
		if len(sessions) != 2 || len(sessions[1].SentTurns()) != 1 {
			return false
		}
		if len(sessions[1].RecordedSteers()) == 1 {
			return true // the notification was steered into the new turn
		}
		items, _ := eng.store.ListQueuedMessages(context.Background(), th.ID)
		return len(items) == 1
	}, "drained steers were not re-dispatched")
	if got := mock.Sessions()[1].SentTurns()[0].Text; got != redispatchSteerText {
		t.Fatalf("re-dispatched user turn text = %q, want only the user steer", got)
	}
	if steers := mock.Sessions()[1].RecordedSteers(); len(steers) == 1 && steers[0].Text != wake {
		t.Fatalf("steered %q, want the notification", steers[0].Text)
	}
	if items, _ := eng.store.ListQueuedMessages(context.Background(), th.ID); len(items) == 1 && items[0].Mode != protocol.QueuedMessageModeNotification {
		t.Fatalf("notification queued as %q", items[0].Mode)
	}
}

// assertSteerStaysQueued checks that a dropped or rejected steer waits in the
// queue instead of starting a turn of its own.
func assertSteerStaysQueued(t *testing.T, eng *Engine, mock *provider.MockAdapter, threadID string) {
	t.Helper()
	waitUntil(t, 2*time.Second, func() bool { return len(queuedSteerRedispatches(t, eng, threadID)) == 1 }, "steer was not queued")
	waitUntil(t, 2*time.Second, func() bool {
		return !eng.followUpPending(threadID) && !eng.turnEnding(threadID)
	}, "the held run did not finish draining the queue")
	if n := len(queuedSteerRedispatches(t, eng, threadID)); n != 1 {
		t.Fatalf("queued steers = %d, want the steer still queued", n)
	}
	if n := len(mock.Sessions()[0].SentTurns()); n != 1 {
		t.Fatalf("sent turns = %d, want the steer not sent", n)
	}
}

// settleHoldingSteer ends the running turn while steerID is unconfirmed, so
// the run is held for the steer's follow-up turn.
func settleHoldingSteer(t *testing.T, eng *Engine, as *activeSession, threadID string) {
	t.Helper()
	// SendTurn records the turn before the pump gets its text. A late
	// text delta after our synthetic end would start the follow-up.
	waitUntil(t, 2*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.assistantText.Len() > 0
	}, "the running turn produced no text")
	eng.handleProviderEvent(context.Background(), as, turnEndEvent(nil))
	if !eng.followUpPending(threadID) {
		t.Fatal("the run was not held for the steer's follow-up")
	}
}

// A steer dropped while it holds a settled run for its follow-up ends that
// run, whose queue drain must not send the steer: it waits in the queue.
func TestEngine_DroppedSteerHoldingRunStaysQueued(t *testing.T) {
	noAck := false
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
	eng, th, as := startSteerTurn(t, mock, mock)
	ctx := context.Background()
	if _, err := eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	var steerID string
	waitUntil(t, 2*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		steerID = as.pendingSteerID
		return steerID != ""
	}, "steer was not written to the provider")
	settleHoldingSteer(t, eng, as, th.ID)

	eng.handleProviderEvent(ctx, as, provider.AgentEvent{
		Kind:         provider.EventSteerDropped,
		SteerDropped: &provider.SteerDroppedEvent{Steer: provider.RoutedSteer{ID: steerID, Text: redispatchSteerText}, State: "cancelled"},
	})
	assertSteerStaysQueued(t, eng, mock, th.ID)
}

// gatedRejectingSteerAdapter wraps the mock so an in-flight steer blocks until
// gate closes, then fails with ErrUnsupported.
type gatedRejectingSteerAdapter struct {
	*provider.MockAdapter
	entered chan struct{}
	gate    chan struct{}
}

func (a gatedRejectingSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return gatedRejectingSteerSession{s, a.entered, a.gate}, nil
}

type gatedRejectingSteerSession struct {
	provider.Session
	entered chan struct{}
	gate    chan struct{}
}

func (s gatedRejectingSteerSession) Steer(ctx context.Context, _, _ string, _ []provider.TurnAttachment) error {
	close(s.entered)
	select {
	case <-s.gate:
		return provider.ErrUnsupported
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A steer rejected with ErrUnsupported after its run settled and was held for
// its follow-up ends that run, whose queue drain must not send the steer: it
// waits in the queue.
func TestEngine_UnsupportedSteerHoldingRunStaysQueued(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(nil))
	adapter := gatedRejectingSteerAdapter{mock, make(chan struct{}), make(chan struct{})}
	eng, th, as := startSteerTurn(t, mock, adapter)
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	select {
	case <-adapter.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("steer was not written to the provider")
	}
	settleHoldingSteer(t, eng, as, th.ID)

	close(adapter.gate)
	assertSteerStaysQueued(t, eng, mock, th.ID)
}
