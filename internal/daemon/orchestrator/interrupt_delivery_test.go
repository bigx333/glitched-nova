package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// TestEngine_InterruptDeliveryWaitsForBusyTurnToSettle covers interrupt delivery
// (used by "Send now" fallbacks, message edits and Captain interrupts) while the
// agent is mid-turn and the provider is slow to wind down: the busy run must
// settle as interrupted and the new message must run to completion.
func TestEngine_InterruptDeliveryWaitsForBusyTurnToSettle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	reg := provider.NewRegistry()
	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true, StopDelay: 150 * time.Millisecond},
		provider.MockTurnScript{TextChunks: []string{"follow-up answered"}},
	)
	reg.Register(mock)

	eng, err := NewEngine(Config{Store: st, Registry: reg, EffectPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	thread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Busy",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	first, err := eng.SendMessage(ctx, "first", protocol.MessageSendParams{ThreadID: thread.ID, Text: "long task"})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) == 1 && len(sessions[0].SentTurns()) == 1
	}, "first turn never reached the provider")

	second, err := eng.SendMessage(ctx, "interrupt", protocol.MessageSendParams{ThreadID: thread.ID, Text: "follow-up", Delivery: "interrupt"})
	if err != nil || second.Run == nil {
		t.Fatalf("interrupt SendMessage: res=%+v err=%v", second, err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		run, err := st.GetRun(ctx, second.Run.ID)
		return err == nil && run.Status != protocol.RunStatusStarting && run.Status != protocol.RunStatusRunning
	}, "interrupting run never settled")

	firstRun, _ := st.GetRun(ctx, first.Run.ID)
	if firstRun.Status != protocol.RunStatusInterrupted {
		t.Fatalf("busy run status = %q, want interrupted", firstRun.Status)
	}
	secondRun, _ := st.GetRun(ctx, second.Run.ID)
	if secondRun.Status != protocol.RunStatusCompleted {
		t.Fatalf("interrupting run status = %q (err %q), want completed", secondRun.Status, secondRun.Error)
	}
	msgs, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: thread.ID, Limit: 50})
	var answered bool
	for _, m := range msgs.Messages {
		if m.RunID == second.Run.ID && m.Role == protocol.RoleAssistant && m.Text == "follow-up answered" && m.Status == "complete" {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("interrupting run has no completed assistant answer; messages: %+v", msgs.Messages)
	}
	got, _ := st.GetThread(ctx, thread.ID)
	if got.Status != protocol.ThreadStatusIdle || got.ActiveRunID != "" {
		t.Fatalf("thread status=%q activeRun=%q, want idle with no active run", got.Status, got.ActiveRunID)
	}
}

// An agent's message that interrupts waits for the turn's end like the user's.
// Sent before, the provider refuses it, and the message is lost.
func TestAgentInterruptWaitsForBusyTurnToSettle(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false,
		provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true, StopDelay: 300 * time.Millisecond},
		provider.MockTurnScript{TextChunks: []string{"follow-up answered"}},
	)
	r.start()
	res, err := r.eng.DeliverAgentNotification(ctx, AgentNotificationParams{TargetThreadID: r.th.ID, Summary: "Use more red", Delivery: "interrupt"})
	if err != nil || res.Result.Run == nil {
		t.Fatalf("interrupt: %+v, %v", res, err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		run, err := r.st.GetRun(ctx, res.Result.Run.ID)
		return err == nil && run.Status != protocol.RunStatusStarting && run.Status != protocol.RunStatusRunning
	}, "the interrupting run never settled")
	runs, err := r.st.ListRuns(ctx, r.th.ID)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs: %+v, %v", runs, err)
	}
	for _, run := range runs {
		want := protocol.RunStatusInterrupted
		if run.ID == res.Result.Run.ID {
			want = protocol.RunStatusCompleted
		}
		if run.Status != want {
			t.Errorf("run %d is %s (%q), want %s", run.Ordinal, run.Status, run.Error, want)
		}
	}
	if turns := r.mock.Sessions()[0].SentTurns(); len(turns) != 2 || !strings.Contains(turns[1].Text, "Use more red") {
		t.Errorf("the agent got %+v", turns)
	}
}

// What crew tells its Captain comes as news, and interrupts in the same way.
func TestCrewInterruptWaitsForCaptainsTurnToSettle(t *testing.T) {
	w := newNewsWorld(t,
		provider.MockTurnScript{TextChunks: []string{"working..."}, WaitUntilStopped: true, StopDelay: 300 * time.Millisecond},
		provider.MockTurnScript{TextChunks: []string{"answered"}},
	)
	send(t, w.eng, w.captain.ID)
	w.waitTurns(1)
	if _, err := w.eng.DeliverAgentNotification(t.Context(), AgentNotificationParams{TargetThreadID: w.captain.ID, FromThreadID: w.crew.ID,
		State: "working", Summary: "Look now.", Delivery: "interrupt"}); err != nil {
		t.Fatal(err)
	}
	var runs []protocol.Run
	waitUntil(t, 5*time.Second, func() bool {
		runs, _ = w.st.ListRuns(context.Background(), w.captain.ID)
		return len(runs) == 2 && runs[0].CompletedAt != nil && runs[1].CompletedAt != nil
	}, "the runs never ended")
	for _, run := range runs {
		if want := map[int]protocol.RunStatus{1: protocol.RunStatusInterrupted, 2: protocol.RunStatusCompleted}[run.Ordinal]; run.Status != want {
			t.Errorf("run %d is %s (%q), want %s", run.Ordinal, run.Status, run.Error, want)
		}
	}
	w.quiet(2)
	if turns := w.turns(); !strings.Contains(turns[len(turns)-1], "Look now.") || w.unread() != 0 {
		t.Errorf("the Captain got %q, %d unread", turns, w.unread())
	}
}
