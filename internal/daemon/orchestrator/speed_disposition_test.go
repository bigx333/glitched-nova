package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

type recordingSpeedAdapter struct {
	driverID string

	mu            sync.Mutex
	startRequests []provider.SessionRequest
	turnInputs    []provider.TurnInput
	turnGate      <-chan struct{}
}

func (a *recordingSpeedAdapter) DriverID() string { return a.driverID }

func (a *recordingSpeedAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{
		Streaming:         true,
		ResumeSession:     true,
		PromptSuggestions: true,
	}
}

func (a *recordingSpeedAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: a.driverID, Name: a.driverID, Available: true, Authenticated: true}, nil
}

func (a *recordingSpeedAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{
		ID:         a.driverID + "-model",
		ProviderID: a.driverID,
		Name:       a.driverID + "-model",
		Speeds:     []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast},
		Enabled:    true,
	}}, nil
}

func (a *recordingSpeedAdapter) StartSession(_ context.Context, req provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.startRequests = append(a.startRequests, req)
	sid := req.ProviderSessionID
	if sid == "" {
		sid = "sess_" + a.driverID
	}
	a.mu.Unlock()

	s := &recordingSpeedSession{
		adapter: a,
		sid:     sid,
		events:  make(chan provider.AgentEvent, 32),
	}
	s.events <- provider.AgentEvent{
		Kind: provider.EventSessionStarted,
		SessionStarted: &provider.SessionStartedEvent{
			ProviderID:        a.driverID,
			ProviderSessionID: sid,
			Model:             req.Model,
		},
	}
	return s, nil
}

type recordingSpeedSession struct {
	adapter *recordingSpeedAdapter
	sid     string
	emitMu  sync.Mutex
	closed  bool
	events  chan provider.AgentEvent
}

func (s *recordingSpeedSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *recordingSpeedSession) ProviderSessionID() string          { return s.sid }
func (s *recordingSpeedSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return provider.ErrUnsupported
}
func (s *recordingSpeedSession) StopTurn(context.Context) error { return nil }
func (s *recordingSpeedSession) RespondRequest(context.Context, string, map[string]any) error {
	return nil
}
func (s *recordingSpeedSession) emit(ev provider.AgentEvent) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if s.closed {
		return
	}
	s.events <- ev
}
func (s *recordingSpeedSession) Close() error {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}
func (s *recordingSpeedSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.adapter.mu.Lock()
	s.adapter.turnInputs = append(s.adapter.turnInputs, input)
	gate := s.adapter.turnGate
	s.adapter.mu.Unlock()

	go func() {
		if gate != nil {
			<-gate
		}
		s.emit(provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "ok", Done: true},
		})
		s.emit(provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		})
	}()
	return nil
}

func waitThreadIdle(t *testing.T, st *store.Store, threadID string) protocol.Thread {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		th, err := st.GetThread(context.Background(), threadID)
		if err == nil && th.Status == protocol.ThreadStatusIdle && th.ActiveRunID == "" {
			return th
		}
		time.Sleep(20 * time.Millisecond)
	}
	th, _ := st.GetThread(context.Background(), threadID)
	t.Fatalf("timed out waiting for thread idle; last state=%+v", th)
	return th
}

func TestEngineSpeedSessionRecreationAndDispositionAutoReopen(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	releaseCodexTurn1 := make(chan struct{})
	claudeAd := &recordingSpeedAdapter{driverID: provider.ClaudeDriverID}
	codexAd := &recordingSpeedAdapter{driverID: provider.CodexDriverID, turnGate: releaseCodexTurn1}

	reg := provider.NewRegistry()
	reg.Register(claudeAd)
	reg.Register(codexAd)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())

	// 1. Claude thread: settled -> SendMessage reopens to open; changing Speed recreates Claude session.
	claudeTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Claude Speed Thread",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    "claude-model",
		Speed:      protocol.ModelSpeedStandard,
	})
	if err != nil {
		t.Fatalf("CreateThread claude: %v", err)
	}
	settled := protocol.DispositionSettled
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: claudeTh.ID, Disposition: &settled}); err != nil {
		t.Fatalf("settle thread: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{
		ThreadID: claudeTh.ID,
		Text:     "first standard turn",
	}); err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	after1 := waitThreadIdle(t, st, claudeTh.ID)
	if after1.Disposition != protocol.DispositionOpen || after1.Settled {
		t.Fatalf("expected settled thread reopened to open, got disp=%q settled=%v", after1.Disposition, after1.Settled)
	}

	// Second turn switches Speed to fast -> must recreate Claude session with Speed=fast.
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{
		ThreadID: claudeTh.ID,
		Text:     "second fast turn",
		Speed:    protocol.ModelSpeedFast,
	}); err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitThreadIdle(t, st, claudeTh.ID)

	claudeAd.mu.Lock()
	claudeStarts := append([]provider.SessionRequest(nil), claudeAd.startRequests...)
	claudeAd.mu.Unlock()
	if len(claudeStarts) != 2 {
		t.Fatalf("expected Claude session recreated on speed change (2 starts), got %d", len(claudeStarts))
	}
	if claudeStarts[0].Speed != protocol.ModelSpeedStandard || claudeStarts[1].Speed != protocol.ModelSpeedFast {
		t.Fatalf("unexpected Claude start speeds: %q -> %q", claudeStarts[0].Speed, claudeStarts[1].Speed)
	}

	// 2. Codex thread: reuses session across speed changes, passes Speed on TurnInput,
	// and auto-reopens when snoozed mid-turn and turn finishes!
	codexTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Codex Speed Thread",
		ProviderID: provider.CodexDriverID,
		ModelID:    "codex-model",
		Speed:      protocol.ModelSpeedFast,
	})
	if err != nil {
		t.Fatalf("CreateThread codex: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{
		ThreadID: codexTh.ID,
		Text:     "codex fast turn",
	}); err != nil {
		t.Fatalf("SendMessage codex 1: %v", err)
	}

	// Snooze the thread while the turn is running; when it settles it should reset to open!
	snoozed := protocol.DispositionSnoozed
	until := time.Now().UTC().Add(time.Hour)
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:           codexTh.ID,
		Disposition:  &snoozed,
		SnoozedUntil: &until,
	}); err != nil {
		t.Fatalf("snooze codex thread: %v", err)
	}
	close(releaseCodexTurn1)

	codexAfter1 := waitThreadIdle(t, st, codexTh.ID)
	if codexAfter1.Disposition != protocol.DispositionOpen || codexAfter1.SnoozedUntil != nil {
		t.Fatalf("expected turn completion to clear snooze, got disp=%q until=%v", codexAfter1.Disposition, codexAfter1.SnoozedUntil)
	}

	// Second turn switches to ultrafast -> reuses existing Codex session and sends TurnInput.Speed = ultrafast.
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{
		ThreadID: codexTh.ID,
		Text:     "codex ultrafast turn",
		Speed:    protocol.ModelSpeedUltrafast,
	}); err != nil {
		t.Fatalf("SendMessage codex 2: %v", err)
	}
	waitThreadIdle(t, st, codexTh.ID)

	codexAd.mu.Lock()
	codexStarts := len(codexAd.startRequests)
	codexTurns := append([]provider.TurnInput(nil), codexAd.turnInputs...)
	codexAd.mu.Unlock()
	if codexStarts != 1 {
		t.Fatalf("expected Codex session reused across speed change (1 start), got %d", codexStarts)
	}
	if len(codexTurns) != 2 || codexTurns[0].Speed != protocol.ModelSpeedFast || codexTurns[1].Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("unexpected Codex turn speeds: %+v", codexTurns)
	}
}
