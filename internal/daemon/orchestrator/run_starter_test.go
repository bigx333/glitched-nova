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
