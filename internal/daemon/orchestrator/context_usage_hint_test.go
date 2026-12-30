package orchestrator

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// manualTurnAdapter starts sessions whose turns the test drives by emitting
// events itself.
type manualTurnAdapter struct {
	recordingSpeedAdapter
	mu   sync.Mutex
	sess *manualTurnSession
}

func (a *manualTurnAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	sess, err := a.recordingSpeedAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	s := &manualTurnSession{recordingSpeedSession: sess.(*recordingSpeedSession)}
	a.mu.Lock()
	a.sess = s
	a.mu.Unlock()
	return s, nil
}

func (a *manualTurnAdapter) session() *manualTurnSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sess
}

type manualTurnSession struct {
	*recordingSpeedSession
	mu    sync.Mutex
	input provider.TurnInput
}

func (s *manualTurnSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.mu.Lock()
	s.input = input
	s.mu.Unlock()
	return nil
}

func (s *manualTurnSession) emitContext(used, compactAt int64) {
	s.emit(provider.AgentEvent{Kind: provider.EventUsageUpdate, UsageUpdate: &provider.UsageUpdateEvent{
		ContextUsage: &protocol.ContextUsage{UsedTokens: used, LimitTokens: 1_000_000, PercentUsed: float64(used) / 10_000, CompactAtTokens: compactAt},
	}})
}

func (s *manualTurnSession) emitSegments(used, compactAt int64, segs []protocol.ContextSegment) {
	s.emit(provider.AgentEvent{Kind: provider.EventUsageUpdate, UsageUpdate: &provider.UsageUpdateEvent{
		ContextUsage: &protocol.ContextUsage{UsedTokens: used, LimitTokens: 1_000_000, PercentUsed: float64(used) / 10_000, CompactAtTokens: compactAt, Segments: segs},
	}})
}

func (s *manualTurnSession) completeTurn() {
	s.mu.Lock()
	in := s.input
	s.mu.Unlock()
	s.emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{TurnID: in.TurnID, MessageID: in.MessageID, Outcome: "settled"}})
}

// threadHintWithin reports whether a TableThreads hint for threadID arrives
// on sub within d.
func threadHintWithin(sub *EventSubscription, threadID string, d time.Duration) bool {
	deadline := time.After(d)
	for {
		select {
		case ev := <-sub.Events():
			if ev.Type == protocol.RealtimeHint && ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == threadID {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func waitContextCompactAt(t *testing.T, eng *Engine, threadID string, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		th, err := eng.store.GetThread(context.Background(), threadID)
		if err == nil && th.ContextUsage != nil && th.ContextUsage.CompactAtTokens == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	th, _ := eng.store.GetThread(context.Background(), threadID)
	t.Fatalf("thread ContextUsage = %+v, want CompactAtTokens %d", th.ContextUsage, want)
}

// waitTurnOver waits until the thread's turn has ended with all its hints. The
// store shows the thread idle before the last of them, which would pass for the
// hint that a test waits for.
func waitTurnOver(t *testing.T, eng *Engine, threadID string) {
	t.Helper()
	waitThreadIdle(t, eng.store, threadID)
	waitUntil(t, 4*time.Second, func() bool { return !eng.turnEnding(threadID) }, "the turn is still ending")
}

// A context update after the turn settles (a get_context_usage answer after
// /autocompact) or a mid-turn threshold change persists and reaches the UI
// at once; a mid-turn token count alone waits for the turn's end.
func TestEngineContextUsageUpdateEmitsThreadHint(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	ad := &manualTurnAdapter{recordingSpeedAdapter: recordingSpeedAdapter{driverID: provider.ClaudeDriverID}}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(ad)})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Context hints",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    provider.ClaudeDriverID + "-model",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	send := func(text string) *manualTurnSession {
		t.Helper()
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if s := ad.session(); s != nil {
				s.mu.Lock()
				started := s.input.TurnID != "" && s.input.Text == text
				s.mu.Unlock()
				if started {
					return s
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("turn %q never reached the session", text)
		return nil
	}

	sess := send("first")
	sess.emitContext(50_000, 967_000)
	sess.completeTurn()
	waitTurnOver(t, eng, th.ID)
	waitContextCompactAt(t, eng, th.ID, 967_000)

	// After the turn: /autocompact 600k answered by get_context_usage.
	sub := eng.Hub().Subscribe(EventFilter{})
	defer sub.Close()
	sess.emitContext(50_000, 567_000)
	if !threadHintWithin(sub, th.ID, 2*time.Second) {
		t.Fatal("post-turn ContextUsage change emitted no TableThreads hint")
	}
	waitContextCompactAt(t, eng, th.ID, 567_000)

	sess = send("second")
	// Let the turn's own thread hints pass before watching for ours.
	for threadHintWithin(sub, th.ID, 200*time.Millisecond) {
	}
	sess.emitContext(60_000, 567_000)
	if threadHintWithin(sub, th.ID, 300*time.Millisecond) {
		t.Fatal("mid-turn token-only ContextUsage change emitted a TableThreads hint")
	}
	sess.emitContext(60_000, 367_000)
	if !threadHintWithin(sub, th.ID, 2*time.Second) {
		t.Fatal("mid-turn CompactAtTokens change emitted no TableThreads hint")
	}
	waitContextCompactAt(t, eng, th.ID, 367_000)
	sess.completeTurn()
	waitThreadIdle(t, st, th.ID)

	// First context update of a new turn moving CompactAtTokens still emits a hint
	// even though turn dispatch clears latestContext.
	sess = send("third")
	for threadHintWithin(sub, th.ID, 200*time.Millisecond) {
	}
	sess.emitContext(70_000, 190_000)
	if !threadHintWithin(sub, th.ID, 2*time.Second) {
		t.Fatal("first turn ContextUsage with changed CompactAtTokens emitted no TableThreads hint")
	}
	waitContextCompactAt(t, eng, th.ID, 190_000)
	sess.completeTurn()
	waitThreadIdle(t, st, th.ID)
}

// A get_context_usage answer after the turn that changes only the category
// breakdown persists it and reaches the UI at once.
func TestEngineContextSegmentsUpdateEmitsThreadHint(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	ad := &manualTurnAdapter{recordingSpeedAdapter: recordingSpeedAdapter{driverID: provider.ClaudeDriverID}}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(ad)})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Context segments",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    provider.ClaudeDriverID + "-model",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	var sess *manualTurnSession
	deadline := time.Now().Add(2 * time.Second)
	for sess == nil && time.Now().Before(deadline) {
		if s := ad.session(); s != nil {
			s.mu.Lock()
			if s.input.TurnID != "" {
				sess = s
			}
			s.mu.Unlock()
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sess == nil {
		t.Fatal("turn never reached the session")
	}
	segs := []protocol.ContextSegment{{ID: "system_prompt", Label: "System prompt", Tokens: 2_000}}
	sess.emitSegments(50_000, 967_000, segs)
	sess.completeTurn()
	waitTurnOver(t, eng, th.ID)
	waitContextCompactAt(t, eng, th.ID, 967_000)

	sub := eng.Hub().Subscribe(EventFilter{})
	defer sub.Close()
	segs = append(slices.Clone(segs), protocol.ContextSegment{ID: "messages", Label: "Messages", Tokens: 48_000})
	sess.emitSegments(50_000, 967_000, segs)
	if !threadHintWithin(sub, th.ID, 2*time.Second) {
		t.Fatal("post-turn segments-only ContextUsage change emitted no TableThreads hint")
	}
	got, err := eng.store.GetThread(ctx, th.ID)
	if err != nil || got.ContextUsage == nil || !slices.Equal(got.ContextUsage.Segments, segs) {
		t.Fatalf("stored ContextUsage = %+v (err %v), want segments %+v", got.ContextUsage, err, segs)
	}
}
