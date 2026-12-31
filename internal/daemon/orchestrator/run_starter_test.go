package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A run counts as the user's if their message started it or came into it.
// Reports, schedules and messages of agents don't make it theirs.
func TestWhoStartedARun(t *testing.T) {
	const user, itself = protocol.RunByUser, protocol.RunByItself
	report := AgentNotificationParams{FromTitle: "Crew", Status: "completed", Summary: "done"}
	for name, c := range map[string]struct {
		start func(*Engine, string) error
		then  func(*Engine, string) error // while that runs
		want  []protocol.RunStarter
	}{
		"the user":        {say("go", user), nil, []protocol.RunStarter{user}},
		"another agent":   {say("go", itself), nil, []protocol.RunStarter{itself}},
		"an older app":    {say("go", ""), nil, []protocol.RunStarter{""}},
		"a report":        {tell(report), nil, []protocol.RunStarter{itself}},
		"the user joins":  {tell(report), say("and this", user), []protocol.RunStarter{user}},
		"an agent joins":  {tell(report), say("and this", itself), []protocol.RunStarter{itself}},
		"a report joins":  {say("go", user), tell(report), []protocol.RunStarter{user}},
		"the user queues": {tell(report), queue("later", user), []protocol.RunStarter{itself, user}},
		"an agent queues": {say("go", user), queue("later", itself), []protocol.RunStarter{user, itself}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			slow := provider.MockTurnScript{TextChunks: []string{"One.", " Two."}, StepDelay: 150 * time.Millisecond}
			eng, st, _ := newMockEngine(t, slow, slow)
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			ends := eng.Hub().Subscribe(EventFilter{Kinds: map[protocol.DeltaKind]bool{protocol.DeltaRunEnd: true}, DeltasOnly: true})
			defer ends.Close()
			if err := c.start(eng, th.ID); err != nil {
				t.Fatal(err)
			}
			if c.then != nil {
				waitUntil(t, 5*time.Second, func() bool { _, text := activeSessionState(eng, th.ID); return text != "" }, "it never spoke")
				if err := c.then(eng, th.ID); err != nil {
					t.Fatal(err)
				}
			}
			for i, want := range c.want {
				select {
				case ev := <-ends.Events():
					if end := ev.Delta.RunEnd; end.StartedBy != want || end.Status != protocol.RunStatusCompleted || !strings.Contains(end.Answer, "Two.") {
						t.Errorf("run %d: %+v, want it by %q", i+1, end, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("run %d never ended", i+1)
				}
			}
			list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
			if err != nil || list.LastRun == nil || list.LastRun.StartedBy != c.want[len(c.want)-1] {
				t.Errorf("the last run is %+v, %v", list.LastRun, err)
			}
		})
	}
}

// The answer of a run is what the agent said after its last tool call, not how
// it announced its work.
func TestAnswerOfARun(t *testing.T) {
	ctx := t.Context()
	mock := provider.NewMockAdapter(longScript(nil))
	eng, th, as := startSteerTurn(t, mock, mock)
	waitUntil(t, 5*time.Second, func() bool { _, text := activeSessionState(eng, th.ID); return text != "" }, "it never spoke")
	ends := eng.Hub().Subscribe(EventFilter{Kinds: map[protocol.DeltaKind]bool{protocol.DeltaRunEnd: true}, DeltasOnly: true})
	defer ends.Close()
	text := func(block, delta string) {
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: block, Delta: delta}})
	}
	tool := func(id string) {
		for _, phase := range []protocol.TurnItemPhase{protocol.TurnPhaseRunning, protocol.TurnPhaseDone} {
			eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
				ItemID: id, ToolCallID: id, ToolName: "Bash", Phase: phase}})
		}
	}
	text("a", "I'll look into it.")
	tool("1")
	text("b", "Now the tests.")
	tool("2")
	text("c", "**All** green.")
	text("d", strings.Repeat("ä", maxRunAnswer))
	tool("3") // Nothing is said after it.
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
	select {
	case ev := <-ends.Events():
		if got := ev.Delta.RunEnd.Answer; !strings.HasPrefix(got, "**All** green.\n\nää") || len(got) > maxRunAnswer || strings.ContainsRune(got, '\uFFFD') {
			t.Errorf("the answer is %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run never ended")
	}
}

// A steer that the agent didn't take goes to it again, still as whose it was.
func TestWhoseALostSteerIs(t *testing.T) {
	for _, by := range []protocol.RunStarter{protocol.RunByUser, protocol.RunByItself} {
		steer := func(eng *Engine, id string) error {
			_, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: id, Text: redispatchSteerText, StartedBy: by})
			return err
		}
		lastRun := func(t *testing.T, eng *Engine, id string, n int) {
			t.Helper()
			var runs []protocol.Run
			waitUntil(t, 5*time.Second, func() bool { runs, _ = eng.store.ListRuns(t.Context(), id); return len(runs) == n }, "there is no new run")
			if got := runs[n-1].StartedBy; got != by {
				t.Errorf("the new run is by %q, want %q", got, by)
			}
		}
		t.Run("the session ends, "+string(by), func(t *testing.T) {
			noAck := false
			mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.AckSteers = &noAck }))
			eng, th, as := startSteerTurn(t, mock, mock)
			if err := steer(eng, th.ID); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].RecordedSteers()) == 1 }, "no steer")
			_ = mock.Sessions()[0].Close()
			waitPumpDone(t, as)
			lastRun(t, eng, th.ID, 2)
		})
		for name, adapter := range map[string]func(*provider.MockAdapter) provider.ProviderAdapter{
			"dropped": func(m *provider.MockAdapter) provider.ProviderAdapter { return m },
			"refused": func(m *provider.MockAdapter) provider.ProviderAdapter { return rejectingSteerAdapter{m} },
		} {
			t.Run(name+", "+string(by), func(t *testing.T) {
				mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
				eng, th, _ := startSteerTurn(t, mock, adapter(mock))
				if err := steer(eng, th.ID); err != nil {
					t.Fatal(err)
				}
				var queued []protocol.QueuedMessage
				waitUntil(t, 5*time.Second, func() bool { queued = queuedSteerRedispatches(t, eng, th.ID); return len(queued) == 1 }, "it isn't queued")
				if queued[0].StartedBy != by {
					t.Errorf("it is queued as by %q, want %q", queued[0].StartedBy, by)
				}
				if err := eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 5*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "it never stopped")
				if _, err := eng.QueueSendNow(t.Context(), "", th.ID, queued[0].ID); err != nil {
					t.Fatal(err)
				}
				lastRun(t, eng, th.ID, 2)
			})
		}
		t.Run("the turn fails, "+string(by), func(t *testing.T) {
			ctx, eng, as, th, _ := startUnackedSteerThread(t) // With one of the user's, which is taken.
			first := as.ctrl.PendingSteers()[0].ID
			if err := steer(eng, th.ID); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(as.ctrl.PendingSteers()) == 2 }, "no steer")
			second := as.ctrl.PendingSteers()[1].ID
			eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: first}})
			eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "error", Error: "error_max_turns", QueuedSteerIDs: []string{second}}})
			eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))
			lastRun(t, eng, th.ID, 2)
		})
	}
}

func say(text string, by protocol.RunStarter) func(*Engine, string) error {
	return func(e *Engine, id string) error {
		_, err := e.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: id, Text: text, StartedBy: by})
		return err
	}
}

func queue(text string, by protocol.RunStarter) func(*Engine, string) error {
	return func(e *Engine, id string) error {
		_, err := e.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: id, Text: text, StartedBy: by, Delivery: "queue"})
		return err
	}
}

func tell(p AgentNotificationParams) func(*Engine, string) error {
	return func(e *Engine, id string) error {
		p.TargetThreadID = id
		_, err := e.DeliverAgentNotification(context.Background(), p)
		return err
	}
}
