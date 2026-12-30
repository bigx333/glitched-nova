package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The result of an earlier turn, such as one that the user stopped before it said
// anything, can come when the next turn has begun but the agent doesn't have its
// message yet. It says nothing about that turn (CAP-84).
func TestLateResultEndsNoUnsentTurn(t *testing.T) {
	for _, outcome := range []string{"interrupted", "settled", "error"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			st := openTestStore(t)
			eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter()), EffectPollInterval: 20 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = eng.Shutdown(ctx) })
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Late", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			turns := 0
			eng.beforeTurnSent = func(as *activeSession) {
				if turns++; turns == 2 {
					eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: outcome}})
				}
			}
			eng.StartEffectWorkers(ctx)
			for n := 1; n <= 2; n++ {
				if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
					t.Fatal(err)
				}
				var runs []protocol.Run
				waitUntil(t, 5*time.Second, func() bool {
					runs, _ = st.ListRuns(ctx, th.ID)
					return len(runs) == n && runs[n-1].CompletedAt != nil
				}, "the turn did not end")
				msgs := settledMessages(t, ctx, st, eng, th.ID)
				if last := msgs[len(msgs)-1]; runs[n-1].Status != protocol.RunStatusCompleted || last.Role != protocol.RoleAssistant || last.Text == "" {
					t.Errorf("turn %d ended as %s with %q", n, runs[n-1].Status, last.Text)
				}
			}
		})
	}
}
