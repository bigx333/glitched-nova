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

// The next turn can also begin while the result of an earlier one is being
// handled, which was read when no turn ran.
func TestNextTurnBeginsWhileALateResultIsHandled(t *testing.T) {
	for _, outcome := range []string{"interrupted", "settled", "error"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, st := context.Background(), openTestStore(t)
			eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter()), EffectPollInterval: 20 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = eng.Shutdown(ctx) })
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Late", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			seen, begun, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
			turns, ends := 0, 0
			eng.beforeTurnSent = func(*activeSession) {
				if turns++; turns == 2 {
					close(begun)
					<-handled
				}
			}
			eng.afterTurnEndSeen = func() {
				if ends++; ends == 2 {
					close(seen)
					<-begun
				}
			}
			run := func(n int) protocol.Run {
				var runs []protocol.Run
				waitUntil(t, 5*time.Second, func() bool {
					runs, _ = st.ListRuns(ctx, th.ID)
					return len(runs) == n && runs[n-1].CompletedAt != nil && !eng.threadBusy(protocol.Thread{ID: th.ID})
				}, "the turn did not end")
				return runs[n-1]
			}
			send := func() {
				if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
					t.Fatal(err)
				}
			}
			eng.StartEffectWorkers(ctx)
			send()
			run(1)
			as := sessionFor(t, eng, th.ID)
			go func() {
				defer close(handled)
				eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: outcome, QueuedSteerIDs: []string{"old"}}})
			}()
			<-seen
			send()
			second := run(2)
			msgs := settledMessages(t, ctx, st, eng, th.ID)
			if last := msgs[len(msgs)-1]; second.Status != protocol.RunStatusCompleted || last.Role != protocol.RoleAssistant || last.Text == "" {
				t.Errorf("the next turn ended as %s with %q", second.Status, last.Text)
			}
		})
	}
}

// A failed result that ends nothing brings no follow-up turn either, whatever
// steers it names: its turn was over, or the wait for it ended meanwhile.
func TestDroppedResultAwaitsNoFollowUp(t *testing.T) {
	for _, ended := range []string{"before", "meanwhile"} {
		t.Run(ended, func(t *testing.T) {
			ctx, eng, as, th, _ := startUnackedSteerThread(t)
			steer := as.ctrl.PendingSteers()[0].ID
			failed := provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{
				Outcome: "error", Error: "error_max_turns", QueuedSteerIDs: []string{steer},
			}}
			eng.handleProviderEvent(ctx, as, failed)
			as.mu.Lock()
			fu := as.followUp
			as.mu.Unlock()
			if fu == nil {
				t.Fatal("the turn that failed awaits no follow-up")
			}
			if ended == "before" {
				eng.expireFollowUp(as, fu)
			} else {
				eng.afterTurnEndSeen = func() { eng.expireFollowUp(as, fu) }
			}
			eng.handleProviderEvent(ctx, as, failed)
			if eng.followUpPending(th.ID) {
				t.Error("a dropped result awaits a follow-up")
			}
		})
	}
}

// A stop while the failed turn settles also ends the wait for its follow-up.
func TestStopWhileAFailedTurnSettlesEndsItsFollowUp(t *testing.T) {
	ctx, eng, as, th, _ := startUnackedSteerThread(t)
	eng.AddOnThreadRunEnd(func(string, string, protocol.RunStatus, string) {
		if !eng.followUpPending(th.ID) {
			t.Error("the settled turn awaits no follow-up yet")
		}
		eng.finishThreadFollowUp(th.ID)
	})
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{
		Outcome: "error", Error: "error_max_turns", QueuedSteerIDs: []string{as.ctrl.PendingSteers()[0].ID},
	}})
	if eng.followUpPending(th.ID) {
		t.Error("the follow-up is awaited again")
	}
}
