package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func todoList(status ...string) (out []protocol.TodoItem) {
	for _, s := range status {
		out = append(out, protocol.TodoItem{Title: "a " + s + " one", Status: s})
	}
	return out
}

func TestTodoProgress(t *testing.T) {
	if done, total := TodoProgress(todoList("completed", "pending", "canceled", "in_progress", "completed")); done != 2 || total != 4 {
		t.Errorf("%d of %d, want 2 of 4", done, total)
	}
}

// A list that the agent left open doesn't look like work that goes on.
func TestTodoLine(t *testing.T) {
	for _, tc := range []struct {
		todos         []protocol.TodoItem
		atWork, quiet string
	}{
		{todoList("completed", "pending", "in_progress"), "a in_progress one", "2 left"},
		{todoList("completed", "canceled", "pending"), "a pending one", "1 left"},
	} {
		if a, q := TodoLine(tc.todos, true), TodoLine(tc.todos, false); a != tc.atWork || q != tc.quiet {
			t.Errorf("%+v: %q and %q, want %q and %q", tc.todos, a, q, tc.atWork, tc.quiet)
		}
	}
	if TodosLeft(todoList("completed", "canceled")) || TodosLeft(nil) || !TodosLeft(todoList("completed", "in_progress")) {
		t.Error("a list with nothing left counts as open, or the other way round")
	}
	if _, word := TodoMark("in_progress", false); word != "Open" {
		t.Errorf("without a run the item is %q", word)
	}
}
