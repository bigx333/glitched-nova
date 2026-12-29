package state

import (
	"context"
	"errors"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// todoHub keeps the to-dos of thread "t" and answers one call at a time.
type todoHub struct {
	BaseBackend
	todos   []protocol.TodoItem
	sent    [][]protocol.TodoItem
	fail    error // what thread.update answers
	failGet bool
	// after runs once, right after the next thread.update, as the agent does.
	after func()
}

func (h *todoHub) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodThreadUpdate:
		p := params.(ThreadTodosUpdateParams)
		h.sent = append(h.sent, p.Todos)
		if h.fail == nil {
			h.todos = p.Todos
		}
		if h.after != nil {
			h.after()
			h.after = nil
		}
		if h.fail != nil {
			return h.fail
		}
	case protocol.MethodThreadGet:
		if h.failGet {
			return ErrBackendUnavailable
		}
	}
	*result.(*protocol.Thread) = protocol.Thread{ID: "t", Todos: slices.Clone(h.todos)}
	return nil
}

func todoList(status ...string) (out []protocol.TodoItem) {
	for i, s := range status {
		id := string(rune('a' + i))
		out = append(out, protocol.TodoItem{ID: id, Title: "Do " + id, Status: s})
	}
	return out
}

// todoApp shows thread "t" in the thread list and in a Captain's crew. Answers
// of the hub wait in the channel until they are run.
func todoApp(hub *todoHub) (*AppState, chan func()) {
	s := NewAppState(hub)
	s.Threads = []protocol.Thread{{ID: "t", Todos: slices.Clone(hub.todos)}}
	s.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "t", Todos: slices.Clone(hub.todos)}}}
	answers := make(chan func(), 1)
	s.asyncDispatch = func(fn func()) { answers <- fn }
	return s, answers
}

func wantTodos(t *testing.T, s *AppState, want []protocol.TodoItem) {
	t.Helper()
	for where, th := range map[string]protocol.Thread{"the thread list": s.Threads[0], "the crew": s.CaptainRosters["cap"][0]} {
		if got := s.ThreadTodos(&th); !slices.Equal(got, want) {
			t.Errorf("%s shows %+v, want %+v", where, got, want)
		}
	}
}

// syncTodos shows a list that was read from the hub.
func syncTodos(s *AppState, todos []protocol.TodoItem) {
	s.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Todos = slices.Clone(todos) })
}

func TestTodoChangesReachTheHubInOrder(t *testing.T) {
	hub := &todoHub{todos: todoList("pending", "in_progress")}
	s, answers := todoApp(hub)
	old := slices.Clone(hub.todos)

	s.SetThreadTodoDone("t", 0, old[0], true)
	wantTodos(t, s, todoList("completed", "in_progress")) // before the answer
	// A list the hub read before the first change must not undo it.
	syncTodos(s, old)
	wantTodos(t, s, todoList("completed", "in_progress"))
	s.SetThreadTodoDone("t", 1, old[1], true)
	(<-answers)()
	(<-answers)()
	both := todoList("completed", "completed")
	wantTodos(t, s, both)
	if len(hub.sent) != 2 || !slices.Equal(hub.todos, both) || s.TodoSaveError("t") != "" || len(s.todoEdits) != 0 {
		t.Errorf("sent %+v, hub has %+v, error %q", hub.sent, hub.todos, s.TodoSaveError("t"))
	}

	s.DeleteThreadTodo("t", 0, both[0])
	(<-answers)()
	s.DeleteThreadTodo("t", 0, both[1])
	(<-answers)()
	wantTodos(t, s, nil)
	if hub.todos == nil || len(hub.todos) != 0 {
		t.Errorf("an empty list must be sent as one, got %#v", hub.todos)
	}
}

func TestTodoChangeThatFailsGoesBack(t *testing.T) {
	was := todoList("pending", "pending")
	other := todoList("completed", "in_progress", "pending")
	for _, tc := range []struct {
		name      string
		hub       *todoHub
		meanwhile []protocol.TodoItem // a list synced while the change waits
		want      []protocol.TodoItem
		reason    string
	}{
		{"refused", &todoHub{fail: errors.New("not yours")}, nil, was, "not yours"},
		{"offline", &todoHub{fail: ErrBackendUnavailable, failGet: true}, nil, was, "The app isn't connected to the hub."},
		{"timed out", &todoHub{fail: context.DeadlineExceeded, failGet: true}, nil, was, "The hub didn't answer in time."},
		{"offline, but the agent's new list came", &todoHub{fail: ErrBackendUnavailable, failGet: true}, other, other, "The app isn't connected to the hub."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.hub.todos = slices.Clone(was)
			s, answers := todoApp(tc.hub)
			s.SetThreadTodoDone("t", 0, was[0], true)
			if tc.meanwhile != nil {
				syncTodos(s, tc.meanwhile)
			}
			(<-answers)()
			wantTodos(t, s, tc.want)
			if len(s.Toasts) != 1 || s.Toasts[0].Body != tc.reason || s.TodoSaveError("t") != tc.reason {
				t.Errorf("toasts %+v, error %q, want %q", s.Toasts, s.TodoSaveError("t"), tc.reason)
			}

			tc.hub.fail = nil
			s.SetThreadTodoDone("t", 1, tc.want[1], true)
			(<-answers)()
			if s.TodoSaveError("t") != "" || tc.hub.todos[1].Status != "completed" {
				t.Errorf("after a change that was saved: error %q, hub has %+v", s.TodoSaveError("t"), tc.hub.todos)
			}
		})
	}
}

// The agent rewrote the list just before the tap: the item is found by what it
// is, and one that is gone changes nothing.
func TestTodoTickedInAListThatChanged(t *testing.T) {
	hub := &todoHub{todos: todoList("pending", "pending")}
	s, answers := todoApp(hub)
	gone := protocol.TodoItem{ID: "x", Title: "Gone"}
	s.SetThreadTodoDone("t", 1, gone, true)
	if len(hub.sent) != 0 {
		t.Fatalf("sent %+v", hub.sent)
	}
	s.SetThreadTodoDone("t", 0, hub.todos[1], true) // moved
	(<-answers)()
	wantTodos(t, s, todoList("pending", "completed"))
}

func TestTodoProgress(t *testing.T) {
	if done, total := TodoProgress(todoList("completed", "pending", "canceled", "in_progress", "completed")); done != 2 || total != 4 {
		t.Errorf("%d of %d, want 2 of 4", done, total)
	}
}

// The agent adds an item while a tick is being saved and another waits. The
// app may have its list before the answer, and no order of them loses anything.
func TestTodosTheAgentChangesMeanwhile(t *testing.T) {
	was := todoList("pending", "pending")
	for _, tc := range []struct {
		name   string
		fail   error
		synced bool // the agent's list is in the app before the answer
		want   []protocol.TodoItem
	}{
		{"saved", nil, false, todoList("completed", "completed", "pending")},
		{"saved, list came first", nil, true, todoList("completed", "completed", "pending")},
		{"refused", errors.New("no"), false, todoList("pending", "completed", "pending")},
		{"refused, list came first", errors.New("no"), true, todoList("pending", "completed", "pending")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := &todoHub{todos: slices.Clone(was), fail: tc.fail}
			s, answers := todoApp(hub)
			hub.after = func() { hub.todos = append(slices.Clone(hub.todos), todoList("", "", "pending")[2]) }
			s.SetThreadTodoDone("t", 0, was[0], true)
			first := <-answers
			s.SetThreadTodoDone("t", 1, was[1], true)
			if tc.synced {
				syncTodos(s, hub.todos)
			}
			hub.fail = nil
			first()
			for len(s.todoEdits) > 0 {
				(<-answers)()
			}
			wantTodos(t, s, tc.want)
			if !slices.Equal(hub.todos, tc.want) {
				t.Errorf("the hub has %+v, want %+v", hub.todos, tc.want)
			}
		})
	}
}

// The agent takes back the user's tick, which makes the list what it was. That
// is not an old list, so the next tick keeps it.
func TestTodoTheAgentTakesBack(t *testing.T) {
	was := todoList("pending", "pending")
	hub := &todoHub{todos: slices.Clone(was)}
	s, answers := todoApp(hub)
	hub.after = func() { hub.todos = slices.Clone(was) }
	s.SetThreadTodoDone("t", 0, was[0], true)
	first := <-answers
	s.SetThreadTodoDone("t", 1, was[1], true)
	syncTodos(s, hub.todos)
	first()
	(<-answers)()
	want := todoList("pending", "completed")
	wantTodos(t, s, want)
	if !slices.Equal(hub.todos, want) {
		t.Errorf("the hub has %+v, want %+v", hub.todos, want)
	}
}

// A tick is made in the list the hub has, not in the one on screen, which can
// be old.
func TestTodoTickedInAnOldList(t *testing.T) {
	hub := &todoHub{todos: todoList("completed", "in_progress", "pending")}
	s, answers := todoApp(hub)
	old := todoList("pending", "pending")
	syncTodos(s, old)
	s.SetThreadTodoDone("t", 1, old[1], true)
	(<-answers)()
	want := todoList("completed", "completed", "pending")
	wantTodos(t, s, want)
	if !slices.Equal(hub.todos, want) {
		t.Errorf("the hub has %+v, want %+v", hub.todos, want)
	}

	hub.todos, hub.sent = todoList("pending"), nil // the item is gone
	s.SetThreadTodoDone("t", 2, want[2], true)
	(<-answers)()
	wantTodos(t, s, hub.todos)
	if len(hub.sent) != 0 {
		t.Errorf("sent %+v for an item that is gone", hub.sent)
	}
}

// A list that the agent clears, or writes anew, right after a change is what
// shows in the end, whatever the answer to the change has.
func TestTodosTheAgentWritesLast(t *testing.T) {
	was := todoList("pending")
	for name, last := range map[string][]protocol.TodoItem{"cleared": nil, "new": todoList("completed", "in_progress")} {
		for _, fail := range []error{nil, errors.New("no")} {
			hub := &todoHub{todos: slices.Clone(was), fail: fail}
			s, answers := todoApp(hub)
			hub.after = func() { hub.todos = last }
			s.SetThreadTodoDone("t", 0, was[0], true)
			(<-answers)()
			wantTodos(t, s, last)
			if len(s.todoEdits) != 0 {
				t.Errorf("%s, %v: still waits", name, fail)
			}
		}
	}

	// The read after a refusal is older than the list the app got since.
	hub := &todoHub{todos: slices.Clone(was), fail: errors.New("no")}
	s, answers := todoApp(hub)
	s.SetThreadTodoDone("t", 0, was[0], true)
	answer := <-answers
	hub.todos = todoList("in_progress", "pending")
	syncTodos(s, hub.todos)
	answer()
	(<-answers)()
	wantTodos(t, s, hub.todos)
}

// pinnedHub is a backend whose hub the user can switch.
type pinnedHub struct {
	BaseBackend
	active *todoHub
}

func (p *pinnedHub) PinCall() func(context.Context, string, any, any) error { return p.active.Call }

// Changes go to the hub they were made on, also those sent after a switch that
// the app has yet to notice.
func TestTodoChangesStayOnTheirHub(t *testing.T) {
	was := todoList("pending", "pending")
	hub, other := &todoHub{todos: slices.Clone(was)}, &todoHub{todos: slices.Clone(was)}
	s, answers := todoApp(hub)
	backend := &pinnedHub{active: hub}
	s.Backend = backend
	s.SetThreadTodoDone("t", 0, was[0], true)
	s.SetThreadTodoDone("t", 1, was[1], true)
	backend.active = other
	(<-answers)()
	(<-answers)()
	if len(hub.sent) != 2 || len(other.sent) != 0 {
		t.Errorf("sent %+v to their hub and %+v to the other", hub.sent, other.sent)
	}
}
