package orchestrator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// newLinkedThreadEngine returns a running engine over adapter, the thread to
// send to, and a thread in a named project for that thread to link.
func newLinkedThreadEngine(t *testing.T, adapter provider.ProviderAdapter) (*Engine, *store.Store, protocol.Thread, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Payments", RootPath: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	linked, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Fix login\nbug", ProjectID: proj.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread linked: %v", err)
	}
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Main", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	return eng, st, th, linked
}

func longTurnAdapter() *provider.MockAdapter {
	return provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true})
}

// linkedText links linked, the sender itself, and an unknown thread.
func linkedText(self, linked protocol.Thread, body string) string {
	return protocol.ComposeMessageWithLinkedThreads(body, []protocol.LinkedThreadRef{
		{ThreadID: linked.ID, Title: "Fix login bug"},
		{ThreadID: self.ID, Title: "Main"},
		{ThreadID: "thr_missing", Title: "Gone"},
	})
}

func assertLinkedContext(t *testing.T, got, sent string, self, linked protocol.Thread) {
	t.Helper()
	want := sent + "\n\n<linked_threads>\n"
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "\n</linked_threads>") {
		t.Fatalf("provider text = %q, want the sent text then one <linked_threads> block", got)
	}
	if strings.Count(got, "<linked_threads>") != 1 {
		t.Fatalf("provider text has %d context blocks, want 1: %q", strings.Count(got, "<linked_threads>"), got)
	}
	block := strings.TrimPrefix(got, sent)
	for _, part := range []string{"thread_get", "include_messages: true", "thread_id: " + linked.ID, `title: "Fix login bug"`, "kind: thread", `project: "Payments"`} {
		if !strings.Contains(block, part) {
			t.Fatalf("context block lacks %q: %q", part, block)
		}
	}
	for _, absent := range []string{"thread_id: " + self.ID, "thr_missing"} {
		if strings.Contains(block, absent) {
			t.Fatalf("context block names %q: %q", absent, block)
		}
	}
}

func TestSendMessageGivesProviderLinkedThreadContextButStoresSentText(t *testing.T) {
	ctx := context.Background()
	adapter := longTurnAdapter()
	eng, _, th, linked := newLinkedThreadEngine(t, adapter)
	sent := linkedText(th, linked, "Compare with this")

	if _, err := eng.SendMessage(ctx, "cmd-linked", protocol.MessageSendParams{ThreadID: th.ID, Text: sent}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	var got string
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			if turns := s.SentTurns(); len(turns) > 0 {
				got = turns[0].Text
				return true
			}
		}
		return false
	}, "turn did not reach the provider")
	assertLinkedContext(t, got, sent, th, linked)
	if n := countUserMessages(t, eng, th.ID, sent); n != 1 {
		t.Fatalf("stored user messages with the sent text = %d, want 1", n)
	}
}

func TestSendMessageWithoutResolvableLinksSendsTextUnchanged(t *testing.T) {
	ctx := context.Background()
	adapter := longTurnAdapter()
	eng, _, th, _ := newLinkedThreadEngine(t, adapter)
	sent := protocol.ComposeMessageWithLinkedThreads("Hi", []protocol.LinkedThreadRef{{ThreadID: th.ID}, {ThreadID: "thr_missing"}})

	if _, err := eng.SendMessage(ctx, "cmd-plain", protocol.MessageSendParams{ThreadID: th.ID, Text: sent}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	var got string
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			if turns := s.SentTurns(); len(turns) > 0 {
				got = turns[0].Text
				return true
			}
		}
		return false
	}, "turn did not reach the provider")
	if got != sent {
		t.Fatalf("provider text = %q, want %q", got, sent)
	}
}

func TestSteerGivesProviderLinkedThreadContextButStoresSentText(t *testing.T) {
	ctx := context.Background()
	adapter := longTurnAdapter()
	eng, _, th, linked := newLinkedThreadEngine(t, adapter)
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

	sent := linkedText(th, linked, "Also check this")
	if res, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: sent}); err != nil || res.Message == nil {
		t.Fatalf("SendMessage steer = (%+v, %v), want steered", res, err)
	}
	var got string
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			if steers := s.RecordedSteers(); len(steers) > 0 {
				got = steers[0].Text
				return true
			}
		}
		return false
	}, "steer did not reach the provider")
	assertLinkedContext(t, got, sent, th, linked)
	if n := countUserMessages(t, eng, th.ID, sent); n != 1 {
		t.Fatalf("stored user messages with the sent text = %d, want 1", n)
	}
}

// textCapturingSteerAdapter's sessions record steer text and reject it with
// ErrUnsupported, so the engine queues the steer.
type textCapturingSteerAdapter struct {
	*provider.MockAdapter
	steerText atomic.Value
}

func (a *textCapturingSteerAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	sess, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return textCapturingSteerSession{Session: sess, adapter: a}, nil
}

type textCapturingSteerSession struct {
	provider.Session
	adapter *textCapturingSteerAdapter
}

func (s textCapturingSteerSession) Steer(_ context.Context, _, text string, _ []provider.TurnAttachment) error {
	s.adapter.steerText.Store(text)
	return provider.ErrUnsupported
}

func TestUnsupportedSteerQueuesSentTextWithoutLinkedContext(t *testing.T) {
	ctx := context.Background()
	adapter := &textCapturingSteerAdapter{MockAdapter: longTurnAdapter()}
	eng, st, th, linked := newLinkedThreadEngine(t, adapter)
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")

	sent := linkedText(th, linked, "Queue this")
	if _, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{ThreadID: th.ID, Text: sent}); err != nil {
		t.Fatalf("SendMessage steer: %v", err)
	}
	var queued []protocol.QueuedMessage
	waitUntil(t, 3*time.Second, func() bool {
		queued, _ = st.ListQueuedMessages(ctx, th.ID)
		return len(queued) == 1
	}, "unsupported steer was not queued")
	if queued[0].Text != sent {
		t.Fatalf("queued text = %q, want the sent text %q", queued[0].Text, sent)
	}
	steerText, _ := adapter.steerText.Load().(string)
	assertLinkedContext(t, steerText, sent, th, linked)
}

func TestAgentNotificationTurnAndSteerSkipLinkedThreadContext(t *testing.T) {
	ctx := context.Background()
	adapter := longTurnAdapter()
	eng, _, th, linked := newLinkedThreadEngine(t, adapter)
	note := "[Fix login bug](thread:" + linked.ID + ")\n\nCrew finished work."

	if _, err := eng.sendWithoutUserMessage(ctx, th.ID, note, nil, "auto", queuedMessageModeNotification); err != nil {
		t.Fatalf("notification turn: %v", err)
	}
	var turnGot string
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			if turns := s.SentTurns(); len(turns) > 0 {
				turnGot = turns[0].Text
				return true
			}
		}
		return false
	}, "notification turn did not reach provider")
	if strings.Contains(turnGot, "<linked_threads>") {
		t.Fatalf("notification turn unexpectedly enriched with linked context: %q", turnGot)
	}

	steerNote := "Update referencing [Fix login bug](thread:" + linked.ID + ")"
	if _, err := eng.sendWithoutUserMessage(ctx, th.ID, steerNote, nil, "steer", queuedMessageModeNotification); err != nil {
		t.Fatalf("notification steer: %v", err)
	}
	var steerGot string
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			if steers := s.RecordedSteers(); len(steers) > 0 {
				steerGot = steers[0].Text
				return true
			}
		}
		return false
	}, "notification steer did not reach provider")
	if strings.Contains(steerGot, "<linked_threads>") {
		t.Fatalf("notification steer unexpectedly enriched with linked context: %q", steerGot)
	}
}
