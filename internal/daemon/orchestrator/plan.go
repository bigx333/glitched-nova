package orchestrator

import (
	"context"
	"fmt"
	"log"
	"slices"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// showPlan makes the agent's own plan the thread's to-do list, as todos_set
// does for agents without one.
func (e *Engine) showPlan(ctx context.Context, threadID string, plan *provider.PlanUpdatedEvent) {
	if plan == nil {
		return
	}
	todos := make([]protocol.TodoItem, len(plan.Steps))
	for i, st := range plan.Steps {
		todos[i] = protocol.TodoItem{ID: fmt.Sprintf("todo-%d", i+1), Title: st.Title, Status: st.Status}
	}
	th, err := e.store.GetThread(ctx, threadID)
	if err == nil && slices.Equal(th.Todos, todos) {
		return
	}
	if err == nil {
		th, err = e.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: threadID, Todos: &todos})
	}
	if err != nil {
		log.Printf("orchestrator: the agent's plan was not saved on thread %s: %v", threadID, err)
		return
	}
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, th.ID, protocol.HintScopes{ProjectID: th.ProjectID, ThreadID: th.ID})
}
