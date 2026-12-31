package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The agent's own plan is the thread's list. A new one replaces all of it, and
// a turn without one leaves it as it is.
func TestAgentsPlanIsTheToDoList(t *testing.T) {
	ctx := context.Background()
	plan := func(steps ...provider.PlanStep) provider.PlanUpdatedEvent {
		return provider.PlanUpdatedEvent{Steps: steps}
	}
	turn := func(plans ...provider.PlanUpdatedEvent) provider.MockTurnScript {
		return provider.MockTurnScript{TextChunks: []string{"ok"}, Plans: plans}
	}
	eng, st, _ := newMockEngine(t,
		turn(plan(provider.PlanStep{Title: "One", Status: "in_progress"}, provider.PlanStep{Title: "Two", Status: "pending"}),
			plan(provider.PlanStep{Title: "One", Status: "completed"}, provider.PlanStep{Title: "Two", Status: "in_progress"})),
		turn(),
		turn(plan(provider.PlanStep{Title: "New", Status: "pending"})),
		turn(plan()))
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	before := []protocol.TodoItem{{ID: "x", Title: "From before", Status: "pending"}}
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &before}); err != nil {
		t.Fatal(err)
	}
	first := []protocol.TodoItem{{ID: "todo-1", Title: "One", Status: "completed"}, {ID: "todo-2", Title: "Two", Status: "in_progress"}}
	for i, want := range [][]protocol.TodoItem{first, first, {{ID: "todo-1", Title: "New", Status: "pending"}}, nil} {
		runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}, i+1)
		if got, err := st.GetThread(ctx, th.ID); err != nil || !slices.Equal(got.Todos, want) {
			t.Errorf("after turn %d the list is %+v (%v), want %+v", i+1, got.Todos, err, want)
		}
	}
}

func TestPlanHidesSecrets(t *testing.T) {
	ev := redactAgentEvent(provider.AgentEvent{Kind: provider.EventPlanUpdated, PlanUpdated: &provider.PlanUpdatedEvent{
		Steps: []provider.PlanStep{{Title: "Log in with hunter2-hunter2"}}}}, map[string]string{"PASSWORD": "hunter2-hunter2"})
	if title := ev.PlanUpdated.Steps[0].Title; strings.Contains(title, "hunter2") {
		t.Errorf("the step says %q", title)
	}
}
