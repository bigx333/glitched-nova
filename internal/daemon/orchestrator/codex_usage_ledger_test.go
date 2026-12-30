package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// usageScriptAdapter replays, per turn, the UsageUpdate events the Codex
// session emits: run-scoped running totals, one per model response.
type usageScriptAdapter struct {
	recordingSpeedAdapter
	turns [][]provider.UsageUpdateEvent
	next  int
}

func (a *usageScriptAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	sess, err := a.recordingSpeedAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return &usageScriptSession{recordingSpeedSession: sess.(*recordingSpeedSession), adapter: a}, nil
}

type usageScriptSession struct {
	*recordingSpeedSession
	adapter *usageScriptAdapter
}

func (s *usageScriptSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.adapter.mu.Lock()
	updates := s.adapter.turns[s.adapter.next]
	s.adapter.next++
	s.adapter.mu.Unlock()
	go func() {
		for i := range updates {
			u := updates[i]
			s.emit(provider.AgentEvent{Kind: provider.EventUsageUpdate, UsageUpdate: &u})
		}
		s.emit(provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		})
	}()
	return nil
}

func TestEngineCodexUsageLedgerSumsRunsNotThreadTotals(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	ctxUsage := func(used int64) *protocol.ContextUsage {
		return &protocol.ContextUsage{UsedTokens: used, LimitTokens: 10000, PercentUsed: float64(used) / 100}
	}
	ad := &usageScriptAdapter{
		recordingSpeedAdapter: recordingSpeedAdapter{driverID: provider.CodexDriverID},
		turns: [][]provider.UsageUpdateEvent{
			// Run 1: two model responses.
			{
				{Usage: protocol.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}, ContextUsage: ctxUsage(1100)},
				{Usage: protocol.TokenUsage{InputTokens: 2300, OutputTokens: 150, TotalTokens: 2450}, ContextUsage: ctxUsage(1350)},
			},
			// Run 2: three model responses.
			{
				{Usage: protocol.TokenUsage{InputTokens: 1500, OutputTokens: 40, TotalTokens: 1540}, ContextUsage: ctxUsage(1540)},
				{Usage: protocol.TokenUsage{InputTokens: 3100, OutputTokens: 90, TotalTokens: 3190}, ContextUsage: ctxUsage(1650)},
				{Usage: protocol.TokenUsage{InputTokens: 4800, OutputTokens: 200, TotalTokens: 5000}, ContextUsage: ctxUsage(1810)},
			},
		},
	}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(ad)})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Codex usage",
		ProviderID: provider.CodexDriverID,
		ModelID:    provider.CodexDriverID + "-model",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for _, text := range []string{"first", "second"} {
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil {
			t.Fatalf("SendMessage %s: %v", text, err)
		}
		waitThreadIdle(t, st, th.ID)
	}

	// The engine stores a run's usage just after it shows the thread as idle.
	waitUntil(t, 5*time.Second, func() bool {
		rows, err := st.ReadQuery(ctx, `SELECT DISTINCT run_id FROM usage_ledger WHERE thread_id = ?`, th.ID)
		return err == nil && len(rows.Values) == 2
	}, "the ledger doesn't have the usage of both runs")
	got, err := st.GetThreadUsage(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThreadUsage: %v", err)
	}
	want := protocol.TokenUsage{InputTokens: 7100, OutputTokens: 350, TotalTokens: 7450}
	if got.Usage != want {
		t.Fatalf("thread ledger usage = %+v, want %+v", got.Usage, want)
	}

	final, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if cu := final.ContextUsage; cu == nil || cu.UsedTokens != 1810 || cu.PercentUsed != 18.1 {
		t.Fatalf("thread context usage = %+v, want 1810 tokens (18.1%%)", cu)
	}
}
