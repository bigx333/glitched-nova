package state_test

import (
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestTodoProgressLeavesCanceledOut(t *testing.T) {
	done, total := state.TodoProgress([]protocol.TodoItem{
		{ID: "a", Status: "completed"},
		{ID: "b", Status: "pending"},
		{ID: "c", Status: "canceled"},
		{ID: "d", Status: "in_progress"},
	})
	if done != 1 || total != 3 {
		t.Fatalf("progress = %d/%d, want 1/3", done, total)
	}
}

// todoSaves records each save the queue sends and finishes it when the
// test says, so saves can complete in any order a slow network allows.
type todoSaves struct {
	sent []sentTodos
}

type sentTodos struct {
	todos []protocol.TodoItem
	done  func(error)
}

func (q *todoSaves) send(_ string, todos []protocol.TodoItem, done func(error)) {
	q.sent = append(q.sent, sentTodos{todos, done})
}

func toggle(id string) func([]protocol.TodoItem) []protocol.TodoItem {
	return func(todos []protocol.TodoItem) []protocol.TodoItem {
		for i := range todos {
			if todos[i].ID == id {
				todos[i].Status = "completed"
			}
		}
		return todos
	}
}

func statuses(todos []protocol.TodoItem) string {
	var out string
	for _, td := range todos {
		out += td.ID + "=" + td.Status + " "
	}
	return out
}

func todoState(t *testing.T) (*state.AppState, func() []protocol.TodoItem) {
	t.Helper()
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: "th", Todos: []protocol.TodoItem{
		{ID: "a", Status: "pending"},
		{ID: "b", Status: "pending"},
	}})
	return st, func() []protocol.TodoItem {
		th, _ := st.FindThread("th")
		return th.Todos
	}
}

// Two quick toggles: the second waits for the first save, then goes out as
// the latest snapshot, so the first save finishing late never undoes it.
func TestSaveThreadTodosKeepsOneSaveInFlight(t *testing.T) {
	st, todos := todoState(t)
	q := &todoSaves{}
	st.SaveThreadTodos("th", toggle("a"), q.send)
	st.SaveThreadTodos("th", toggle("b"), q.send)
	if len(q.sent) != 1 {
		t.Fatalf("sent %d saves while one was in flight, want 1", len(q.sent))
	}
	if got := statuses(todos()); got != "a=completed b=completed " {
		t.Fatalf("local todos = %q, want both toggles applied", got)
	}
	q.sent[0].done(nil)
	if len(q.sent) != 2 || statuses(q.sent[1].todos) != "a=completed b=completed " {
		t.Fatalf("second save = %+v, want the latest snapshot", q.sent)
	}
	q.sent[1].done(nil)
	if got := statuses(todos()); got != "a=completed b=completed " {
		t.Fatalf("todos after both saves = %q", got)
	}
	// The queue is idle again: the next edit sends at once.
	st.SaveThreadTodos("th", toggle("a"), q.send)
	if len(q.sent) != 3 {
		t.Fatalf("sent %d saves, want a fresh save once idle", len(q.sent))
	}
}

// A failed last save rolls back to what the server last confirmed and
// says so; a failure followed by a newer edit sends that edit instead.
func TestSaveThreadTodosRollsBackToConfirmed(t *testing.T) {
	st, todos := todoState(t)
	q := &todoSaves{}
	st.SaveThreadTodos("th", toggle("a"), q.send)
	q.sent[0].done(nil)
	st.SaveThreadTodos("th", toggle("b"), q.send)
	q.sent[1].done(errors.New("offline"))
	if got := statuses(todos()); got != "a=completed b=pending " {
		t.Fatalf("todos after failed save = %q, want the confirmed a=completed", got)
	}
	if n := len(st.Toasts); n != 1 || st.Toasts[0].Kind != state.ToastError {
		t.Fatalf("toasts = %+v, want one error", st.Toasts)
	}

	st2, todos2 := todoState(t)
	q2 := &todoSaves{}
	st2.SaveThreadTodos("th", toggle("a"), q2.send)
	st2.SaveThreadTodos("th", toggle("b"), q2.send)
	q2.sent[0].done(errors.New("timeout"))
	if len(q2.sent) != 2 || len(st2.Toasts) != 0 {
		t.Fatalf("a failure with a newer edit pending must send it, not roll back: sent=%d toasts=%d", len(q2.sent), len(st2.Toasts))
	}
	q2.sent[1].done(nil)
	if got := statuses(todos2()); got != "a=completed b=completed " {
		t.Fatalf("todos = %q, want both toggles kept", got)
	}
}

// A daemon refresh arriving for save #1 while save #2 is queued must not
// clobber the queued edit, and a failed save must not overwrite a newer
// server list with stale confirmed state.
func TestSaveThreadTodosSurvivesInterveningDaemonRefresh(t *testing.T) {
	st, todos := todoState(t)
	q := &todoSaves{}
	st.SaveThreadTodos("th", toggle("a"), q.send)
	st.SaveThreadTodos("th", toggle("b"), q.send)
	// Daemon broadcasts A's completion before save #1's RPC callback fires.
	st.UpdateThreadCopies("th", func(th *protocol.Thread) {
		th.Todos = []protocol.TodoItem{
			{ID: "a", Status: "completed"},
			{ID: "b", Status: "pending"},
		}
	})
	q.sent[0].done(nil)
	if len(q.sent) != 2 || statuses(q.sent[1].todos) != "a=completed b=completed " {
		t.Fatalf("second save after daemon refresh = %+v, want a=completed b=completed", q.sent)
	}
	q.sent[1].done(nil)
	if got := statuses(todos()); got != "a=completed b=completed " {
		t.Fatalf("final todos = %q, want both completed", got)
	}

	// If a daemon pushes a newer list before a failing save returns, rollback
	// must keep the newer daemon list rather than restoring old confirmed state.
	st2, todos2 := todoState(t)
	q2 := &todoSaves{}
	st2.SaveThreadTodos("th", toggle("a"), q2.send)
	st2.UpdateThreadCopies("th", func(th *protocol.Thread) {
		th.Todos = []protocol.TodoItem{
			{ID: "a", Status: "completed"},
			{ID: "b", Status: "completed"},
		}
	})
	q2.sent[0].done(errors.New("timeout"))
	if got := statuses(todos2()); got != "a=completed b=completed " {
		t.Fatalf("failed save clobbered newer daemon list: %q", got)
	}
}

// Remote tasks added by another client while a local save is in flight must
// be preserved whether the daemon refresh lands before or after the queued
// local toggle.
func TestSaveThreadTodosPreservesRemoteTaskAddedWhileInFlight(t *testing.T) {
	// Case 1: daemon adds task C before the user toggles B.
	st, todos := todoState(t)
	q := &todoSaves{}
	st.SaveThreadTodos("th", toggle("a"), q.send)
	st.UpdateThreadCopies("th", func(th *protocol.Thread) {
		th.Todos = []protocol.TodoItem{
			{ID: "a", Status: "completed"},
			{ID: "b", Status: "pending"},
			{ID: "c", Status: "pending"},
		}
	})
	st.SaveThreadTodos("th", toggle("b"), q.send)
	q.sent[0].done(nil)
	if len(q.sent) != 2 || statuses(q.sent[1].todos) != "a=completed b=completed c=pending " {
		t.Fatalf("case 1 second save = %+v, want a=completed b=completed c=pending", q.sent)
	}
	q.sent[1].done(nil)
	if got := statuses(todos()); got != "a=completed b=completed c=pending " {
		t.Fatalf("case 1 final todos = %q", got)
	}

	// Case 2: user toggles B first, then daemon refreshes with remote task C.
	st2, todos2 := todoState(t)
	q2 := &todoSaves{}
	st2.SaveThreadTodos("th", toggle("a"), q2.send)
	st2.SaveThreadTodos("th", toggle("b"), q2.send)
	st2.UpdateThreadCopies("th", func(th *protocol.Thread) {
		th.Todos = []protocol.TodoItem{
			{ID: "a", Status: "completed"},
			{ID: "b", Status: "pending"},
			{ID: "c", Status: "pending"},
		}
	})
	q2.sent[0].done(nil)
	if len(q2.sent) != 2 || statuses(q2.sent[1].todos) != "a=completed b=completed c=pending " {
		t.Fatalf("case 2 second save = %+v, want a=completed b=completed c=pending", q2.sent)
	}
	q2.sent[1].done(nil)
	if got := statuses(todos2()); got != "a=completed b=completed c=pending " {
		t.Fatalf("case 2 final todos = %q", got)
	}

	// Case 3: add task D with a fixed ID, then complete D while save A is in
	// flight and a daemon refresh lands before A completes. Replaying both
	// queued mutations preserves D's ID so the toggle still completes D.
	st3, todos3 := todoState(t)
	q3 := &todoSaves{}
	st3.SaveThreadTodos("th", toggle("a"), q3.send)
	added := protocol.TodoItem{ID: "d", Title: "New task", Status: "pending"}
	st3.SaveThreadTodos("th", func(items []protocol.TodoItem) []protocol.TodoItem {
		return append(items, added)
	}, q3.send)
	st3.SaveThreadTodos("th", toggle(added.ID), q3.send)
	st3.UpdateThreadCopies("th", func(th *protocol.Thread) {
		th.Todos = []protocol.TodoItem{
			{ID: "a", Status: "completed"},
			{ID: "b", Status: "pending"},
		}
	})
	q3.sent[0].done(nil)
	if len(q3.sent) != 2 || statuses(q3.sent[1].todos) != "a=completed b=pending d=completed " {
		t.Fatalf("case 3 second save = %+v, want a=completed b=pending d=completed", q3.sent)
	}
	q3.sent[1].done(nil)
	if got := statuses(todos3()); got != "a=completed b=pending d=completed " {
		t.Fatalf("case 3 final todos = %q", got)
	}
}
