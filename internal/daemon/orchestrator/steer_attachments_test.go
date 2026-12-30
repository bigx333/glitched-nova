package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func createTestImageAttachment(t *testing.T, st *store.Store, threadID string) protocol.Attachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	att, err := st.CreateAttachment(context.Background(), protocol.Attachment{
		ThreadID:  threadID,
		Filename:  "shot.png",
		MimeType:  "image/png",
		LocalPath: path,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	return att
}

// startLongMockTurn starts a turn that runs until stopped, so follow-up sends
// hit the busy-thread delivery path.
func startLongMockTurn(t *testing.T, caps *protocol.ProviderCapabilities) (*Engine, *store.Store, *provider.MockAdapter, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})
	if caps != nil {
		adapter.SetCapabilities(*caps)
	}
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer attachments", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")
	return eng, st, adapter, th
}

func TestSteerDeliversAttachmentsToProvider(t *testing.T) {
	ctx := context.Background()
	eng, st, adapter, th := startLongMockTurn(t, nil)
	att := createTestImageAttachment(t, st, th.ID)

	res, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Look at this",
		AttachmentIDs: []string{att.ID},
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.Message == nil || res.Queued != nil {
		t.Fatalf("expected auto delivery to steer, got %+v", res)
	}

	var got provider.RoutedSteer
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "Look at this" {
					got = steer
					return true
				}
			}
		}
		return false
	}, "steer did not reach the mock session")
	if len(got.Attachments) != 1 || got.Attachments[0].ID != att.ID || got.Attachments[0].Path != att.LocalPath || got.Attachments[0].MimeType != "image/png" {
		t.Fatalf("steer attachments = %+v, want %s at %s", got.Attachments, att.ID, att.LocalPath)
	}
}

func TestSteerWithAttachmentsQueuesWhenProviderCannotSteerThem(t *testing.T) {
	for _, delivery := range []string{"auto", "steer"} {
		t.Run(delivery, func(t *testing.T) {
			ctx := context.Background()
			caps := provider.NewMockAdapter().Capabilities()
			caps.SteerAttachments = false
			eng, st, adapter, th := startLongMockTurn(t, &caps)
			att := createTestImageAttachment(t, st, th.ID)

			res, err := eng.SendMessage(ctx, "cmd-img", protocol.MessageSendParams{
				ThreadID:      th.ID,
				Text:          "Look at this",
				AttachmentIDs: []string{att.ID},
				Delivery:      delivery,
			})
			if err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if res.Queued == nil || len(res.Queued.Attachments) != 1 || res.Queued.Attachments[0].ID != att.ID {
				t.Fatalf("expected message queued with its attachment, got %+v", res)
			}
			queued, err := st.ListQueuedMessages(ctx, th.ID)
			if err != nil || len(queued) != 1 || len(queued[0].Attachments) != 1 {
				t.Fatalf("ListQueuedMessages = (%+v, %v), want 1 item with 1 attachment", queued, err)
			}

			// Text-only messages still steer on the same provider.
			if res, err := eng.SendMessage(ctx, "cmd-text", protocol.MessageSendParams{ThreadID: th.ID, Text: "Text only", Delivery: delivery}); err != nil || res.Message == nil {
				t.Fatalf("text-only send = (%+v, %v), want steered", res, err)
			}
			waitUntil(t, 2*time.Second, func() bool {
				steers := adapter.Sessions()[0].RecordedSteers()
				return len(steers) == 1 && steers[0].Text == "Text only"
			}, "text-only message was not steered")
		})
	}
}

func TestEngine_SteerLedgerDrainKeepsAttachments(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(&crashOnSteerAdapter{steerAttachments: true}),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer Crash Attachments", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	att := createTestImageAttachment(t, st, th.ID)
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) }, "first run did not become active")

	if _, err := eng.SteerMessage(ctx, "cmd-steer-1", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Use this screenshot",
		AttachmentIDs: []string{att.ID},
	}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
		if err != nil {
			return false
		}
		for _, m := range list.Messages {
			if m.Role == protocol.RoleAssistant && m.Status == "complete" && strings.Contains(m.Text, "Recovered from steer: Use this screenshot [attachment:shot.png]") {
				return true
			}
		}
		return false
	}, "drained steer was not re-dispatched with its attachment")
	if got := countUserMessages(t, eng, th.ID, "Use this screenshot"); got != 1 {
		t.Fatalf("re-dispatched steer duplicated its user message: %d copies", got)
	}
}

// unsupportedSteerAdapter advertises attachment steering but its sessions
// reject Steer with ErrUnsupported, exercising the queue fallback.
type unsupportedSteerAdapter struct {
	*provider.MockAdapter
	steerCalls  atomic.Int32
	lastSteerID atomic.Value
}

func (a *unsupportedSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	sess, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return unsupportedSteerSession{Session: sess, adapter: a}, nil
}

type unsupportedSteerSession struct {
	provider.Session
	adapter *unsupportedSteerAdapter
}

func (s unsupportedSteerSession) Steer(_ context.Context, steerID, _ string, _ []provider.TurnAttachment) error {
	s.adapter.steerCalls.Add(1)
	s.adapter.lastSteerID.Store(steerID)
	return provider.ErrUnsupported
}

// sendImageOnlyUnsupportedSteer starts a long turn on an unsupportedSteerAdapter
// and steers an image-only message into it.
func sendImageOnlyUnsupportedSteer(t *testing.T) (*Engine, *store.Store, *unsupportedSteerAdapter, protocol.Thread, protocol.Attachment) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	adapter := &unsupportedSteerAdapter{MockAdapter: provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})}
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Unsupported steer", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

	att := createTestImageAttachment(t, st, th.ID)
	res, err := eng.SendMessage(ctx, "cmd-img", protocol.MessageSendParams{ThreadID: th.ID, AttachmentIDs: []string{att.ID}})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.Message == nil {
		t.Fatalf("expected image-only message to be steered, got %+v", res)
	}
	return eng, st, adapter, th, att
}

func waitSingleImageOnlyQueued(t *testing.T, st *store.Store, threadID string, att protocol.Attachment) protocol.QueuedMessage {
	t.Helper()
	var queued []protocol.QueuedMessage
	waitUntil(t, 3*time.Second, func() bool {
		queued, _ = st.ListQueuedMessages(context.Background(), threadID)
		return len(queued) == 1
	}, "unsupported image-only steer was not queued")
	if queued[0].Text != "" || len(queued[0].Attachments) != 1 || queued[0].Attachments[0].ID != att.ID {
		t.Fatalf("queued = %+v, want image-only item with %s", queued[0], att.ID)
	}
	return queued[0]
}

func TestUnsupportedSteerFallbackQueuesImageOnlyMessage(t *testing.T) {
	_, st, adapter, th, att := sendImageOnlyUnsupportedSteer(t)
	qm := waitSingleImageOnlyQueued(t, st, th.ID, att)
	steerID, _ := adapter.lastSteerID.Load().(string)
	if qm.ID != "qm_"+steerID {
		t.Fatalf("queued ID = %q, want deterministic %q", qm.ID, "qm_"+steerID)
	}
	if got := adapter.steerCalls.Load(); got != 1 {
		t.Fatalf("Steer calls = %d, want 1", got)
	}
}

var errTransientEnqueue = errors.New("database is locked")

// newSteerEnqueueEngine returns an engine without effect workers and a thread
// whose active run is run_1, for driving enqueueUnsupportedSteer directly.
func newSteerEnqueueEngine(t *testing.T) (*Engine, *store.Store, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	eng.steerEnqueueBackoff = 0
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer enqueue", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "run_1", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	return eng, st, th
}

// The first enqueue commits but reports an error, and the turn settles and
// dequeues (sends) the row before the retry. The retry must not re-add it.
func TestUnsupportedSteerRetryAfterDequeueDoesNotRequeue(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newSteerEnqueueEngine(t)

	var delivered []protocol.QueuedMessage
	eng.enqueueMessage = func(ctx context.Context, qm protocol.QueuedMessage) (protocol.QueuedMessage, error) {
		if _, err := st.EnqueueMessage(ctx, qm); err != nil {
			t.Fatalf("EnqueueMessage: %v", err)
		}
		// Settlement: clear the active run, then auto-drain the queue.
		if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusIdle, "", false); err != nil {
			t.Fatalf("UpdateThreadRuntimeState: %v", err)
		}
		next, err := st.DequeueNextMessage(ctx, th.ID)
		if err != nil || next == nil {
			t.Fatalf("DequeueNextMessage = (%v, %v)", next, err)
		}
		delivered = append(delivered, *next)
		return protocol.QueuedMessage{}, errTransientEnqueue
	}
	var retries int
	eng.enqueueMessageForRun = func(ctx context.Context, qm protocol.QueuedMessage, runID string) (protocol.QueuedMessage, error) {
		retries++
		return st.EnqueueMessageForRun(ctx, qm, runID)
	}

	err := eng.enqueueUnsupportedSteer(ctx, turnSteerEffectPayload{ThreadID: th.ID, SteerID: "steer_1", Text: "look"}, "run_1")
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("enqueueUnsupportedSteer err = %v, want ErrConflict (run ended)", err)
	}
	if retries != 1 {
		t.Fatalf("retries = %d, want 1 (stop once the run has ended)", retries)
	}
	if len(delivered) != 1 || delivered[0].ID != "qm_steer_1" {
		t.Fatalf("delivered = %+v, want qm_steer_1 once", delivered)
	}
	if queued, err := st.ListQueuedMessages(ctx, th.ID); err != nil || len(queued) != 0 {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want empty so it is never sent again", queued, err)
	}
}

// While the run is still active, retries recover from transient failures, and
// a retry after a commit-but-error doesn't queue the steer twice.
func TestUnsupportedSteerRetriesWhileRunActive(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newSteerEnqueueEngine(t)

	eng.enqueueMessage = func(ctx context.Context, qm protocol.QueuedMessage) (protocol.QueuedMessage, error) {
		if _, err := st.EnqueueMessage(ctx, qm); err != nil {
			t.Fatalf("EnqueueMessage: %v", err)
		}
		return protocol.QueuedMessage{}, errTransientEnqueue // committed anyway
	}
	var retries int
	eng.enqueueMessageForRun = func(ctx context.Context, qm protocol.QueuedMessage, runID string) (protocol.QueuedMessage, error) {
		retries++
		if retries == 1 {
			return protocol.QueuedMessage{}, errTransientEnqueue
		}
		return st.EnqueueMessageForRun(ctx, qm, runID)
	}

	if err := eng.enqueueUnsupportedSteer(ctx, turnSteerEffectPayload{ThreadID: th.ID, SteerID: "steer_1", Text: "look"}, "run_1"); err != nil {
		t.Fatalf("enqueueUnsupportedSteer: %v", err)
	}
	if retries != 2 {
		t.Fatalf("retries = %d, want 2", retries)
	}
	queued, err := st.ListQueuedMessages(ctx, th.ID)
	if err != nil || len(queued) != 1 || queued[0].ID != "qm_steer_1" {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want qm_steer_1 once", queued, err)
	}
}

func TestSteerGatingUsesLiveSessionProvider(t *testing.T) {
	for _, delivery := range []string{"auto", "steer"} {
		t.Run(delivery, func(t *testing.T) {
			ctx := context.Background()
			st := openTestStore(t)
			live := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
			caps := live.Capabilities()
			caps.SteerAttachments = false
			live.SetCapabilities(caps)
			other := provider.NewMockAdapter()
			other.SetDriverID("mock-images")
			eng, err := NewEngine(Config{
				Store:              st,
				Registry:           provider.NewRegistry(live, other),
				EffectPollInterval: 20 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewEngine: %v", err)
			}
			eng.StartEffectWorkers(ctx)
			t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Provider override", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}
			if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

			att := createTestImageAttachment(t, st, th.ID)
			res, err := eng.SendMessage(ctx, "cmd-img", protocol.MessageSendParams{
				ThreadID:      th.ID,
				Text:          "Look at this",
				AttachmentIDs: []string{att.ID},
				ProviderID:    "mock-images",
				Delivery:      delivery,
			})
			if err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if res.Queued == nil || res.Message != nil {
				t.Fatalf("expected message queued (live session lacks SteerAttachments), got %+v", res)
			}
			if steers := live.Sessions()[0].RecordedSteers(); len(steers) != 0 {
				t.Fatalf("live session got steers %+v, want none", steers)
			}
		})
	}
}

func TestQueueSendNowSteersAttachments(t *testing.T) {
	ctx := context.Background()
	eng, st, adapter, th := startLongMockTurn(t, nil)
	att := createTestImageAttachment(t, st, th.ID)

	res, err := eng.SendMessage(ctx, "cmd-queue", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Queued image",
		AttachmentIDs: []string{att.ID},
		Delivery:      "queue",
	})
	if err != nil || res.Queued == nil {
		t.Fatalf("queue send = (%+v, %v), want queued", res, err)
	}

	sent, err := eng.QueueSendNow(ctx, "cmd-send-now", th.ID, res.Queued.ID)
	if err != nil {
		t.Fatalf("QueueSendNow: %v", err)
	}
	if sent.Message == nil || sent.Queued != nil {
		t.Fatalf("expected send-now to steer, got %+v", sent)
	}

	var got provider.RoutedSteer
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "Queued image" {
					got = steer
					return true
				}
			}
		}
		return false
	}, "send-now item was not steered into the running turn")
	if len(adapter.Sessions()) != 1 {
		t.Fatalf("expected the running session to be steered, not replaced; sessions = %d", len(adapter.Sessions()))
	}
	if len(got.Attachments) != 1 || got.Attachments[0].ID != att.ID || got.Attachments[0].Path != att.LocalPath {
		t.Fatalf("steer attachments = %+v, want %s at %s", got.Attachments, att.ID, att.LocalPath)
	}
}

func TestNotificationWakeGatesOnLiveSessionProvider(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	live := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
	caps := live.Capabilities()
	caps.SteerInFlight = false
	live.SetCapabilities(caps)
	other := provider.NewMockAdapter()
	other.SetDriverID("mock-steers")
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(live, other),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Notification gating", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

	// The thread's configured provider changes mid-turn; the live session doesn't.
	steers := "mock-steers"
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, ProviderID: &steers}); err != nil {
		t.Fatalf("UpdateThread: %v", err)
	}

	if _, err := eng.sendWithoutUserMessage(ctx, th.ID, "crew update", nil, "auto", queuedMessageModeNotification); err != nil {
		t.Fatalf("sendWithoutUserMessage: %v", err)
	}
	if queued, err := st.ListQueuedMessages(ctx, th.ID); err != nil || len(queued) != 1 {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want the wake queued", queued, err)
	}
	if got := live.Sessions()[0].RecordedSteers(); len(got) != 0 {
		t.Fatalf("live session got steers %+v, want none", got)
	}
}
