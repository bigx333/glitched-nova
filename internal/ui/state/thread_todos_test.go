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
	todos []protocol.TodoItem
	calls int
	whole [][]protocol.TodoItem // lists sent as a whole
	old   bool                  // a daemon that knows only those
	fail  error
	after func() // runs once a change is made, before the answer is read
}

func (h *todoHub) Call(_ context.Context, _ string, params, result any) error {
	h.calls++
	if h.fail != nil {
		return h.fail
	}
	done := false
	switch p := params.(type) {
	case protocol.ThreadUpdateParams:
		if !h.old {
			h.todos, done = p.TodoChange.Apply(h.todos), true
		}
	case ThreadTodosUpdateParams:
		h.whole = append(h.whole, p.Todos)
		h.todos = p.Todos
	}
	if h.after != nil {
		h.after()
	}
	*result.(*protocol.Thread) = protocol.Thread{ID: "t", Todos: slices.Clone(h.todos), TodoChangeDone: done}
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

// Changes show at once and reach the hub in order, also a daemon that takes
// only whole lists. What the agent did meanwhile stays.
func TestTodoChangesReachTheHub(t *testing.T) {
	for name, old := range map[string]bool{"daemon": false, "older daemon": true} {
		t.Run(name, func(t *testing.T) {
			hub := &todoHub{todos: todoList("pending", "in_progress"), old: old}
			s, answers := todoApp(hub)
			was := slices.Clone(hub.todos)
			hub.todos = todoList("in_progress", "in_progress", "pending") // The app has yet to hear of it.

			s.SetThreadTodoDone("t", 0, was[0], true)
			wantTodos(t, s, todoList("completed", "in_progress"))
			syncTodos(s, was) // read before the change
			wantTodos(t, s, todoList("completed", "in_progress"))
			s.SetThreadTodoDone("t", 1, was[1], true)
			s.SetThreadTodoDone("t", 1, was[1], false)
			for range 3 {
				(<-answers)()
			}
			want := todoList("completed", "pending", "pending")
			wantTodos(t, s, want)
			if !slices.Equal(hub.todos, want) || s.TodoSaveError("t") != "" || len(s.todoEdits) != 0 {
				t.Errorf("hub has %+v, error %q", hub.todos, s.TodoSaveError("t"))
			}
			if !old && len(hub.whole) != 0 {
				t.Errorf("sent whole lists: %+v", hub.whole)
			}

			for _, td := range want {
				s.ChangeThreadTodo("t", protocol.TodoChange{Op: protocol.TodoChangeRemove, Item: td})
				(<-answers)()
			}
			wantTodos(t, s, nil)
			if hub.todos == nil || len(hub.todos) != 0 {
				t.Errorf("an empty list must be sent as one, got %#v", hub.todos)
			}
			s.ChangeThreadTodo("t", protocol.TodoChange{Op: protocol.TodoChangeAdd, Index: -1, Item: was[0]})
			(<-answers)()
			wantTodos(t, s, was[:1])
		})
	}
}

func TestTodoChangeThatFailsGoesBack(t *testing.T) {
	was := todoList("pending", "pending")
	for err, reason := range map[error]string{
		errors.New("not yours"):  "not yours",
		ErrBackendUnavailable:    "The app isn't connected to the hub.",
		context.DeadlineExceeded: "The hub didn't answer in time.",
	} {
		hub := &todoHub{todos: slices.Clone(was), fail: err}
		s, answers := todoApp(hub)
		s.SetThreadTodoDone("t", 0, was[0], true)
		answer := <-answers
		s.SetThreadTodoDone("t", 1, was[1], true) // goes back with it
		answer()
		wantTodos(t, s, was)
		if len(s.Toasts) != 1 || s.Toasts[0].Body != reason || s.TodoSaveError("t") != reason {
			t.Errorf("toasts %+v, error %q, want %q", s.Toasts, s.TodoSaveError("t"), reason)
		}

		hub.fail = nil
		s.SetThreadTodoDone("t", 1, was[1], true)
		(<-answers)()
		if s.TodoSaveError("t") != "" || hub.todos[1].Status != "completed" {
			t.Errorf("after a change that was saved: error %q, hub has %+v", s.TodoSaveError("t"), hub.todos)
		}
	}
}

// The agent rewrote the list just before the tap: the item is found by what it
// is, and one that is gone changes nothing.
func TestTodoTickedInAListThatChanged(t *testing.T) {
	hub := &todoHub{todos: todoList("pending", "pending")}
	s, answers := todoApp(hub)
	was := slices.Clone(hub.todos)
	s.SetThreadTodoDone("t", 1, protocol.TodoItem{ID: "x", Title: "Gone"}, true)
	if hub.calls != 0 {
		t.Fatal("sent an item that is not in the list")
	}
	s.SetThreadTodoDone("t", 0, was[1], true) // moved
	(<-answers)()
	wantTodos(t, s, todoList("pending", "completed"))

	hub.todos = was[1:] // The app has yet to hear of it.
	s.SetThreadTodoDone("t", 0, was[0], true)
	(<-answers)()
	wantTodos(t, s, was[1:])
	if len(hub.whole) != 0 || !slices.Equal(hub.todos, was[1:]) {
		t.Errorf("the hub has %+v, sent %+v", hub.todos, hub.whole)
	}
}

// What the agent writes right after a tick, even the list as it was, stays
// when the answer to the tick comes later than that list.
func TestTodosTheAgentWritesLast(t *testing.T) {
	was := todoList("pending", "pending")
	for name, last := range map[string][]protocol.TodoItem{"cleared": nil, "as it was": was, "new": todoList("completed", "in_progress", "pending")} {
		hub := &todoHub{todos: slices.Clone(was)}
		s, answers := todoApp(hub)
		s.SetThreadTodoDone("t", 0, was[0], true)
		answer := <-answers
		hub.todos = slices.Clone(last)
		syncTodos(s, last)
		answer()
		t.Log(name)
		wantTodos(t, s, last)
	}
}

// The agent takes the tick back before the hub reads its answer. That is not
// an older daemon, which would need the whole list.
func TestTodoTheAgentTakesBackAtOnce(t *testing.T) {
	was := todoList("pending", "pending")
	hub := &todoHub{todos: slices.Clone(was)}
	hub.after = func() { hub.todos = was }
	s, answers := todoApp(hub)
	s.SetThreadTodoDone("t", 0, was[0], true)
	(<-answers)()
	wantTodos(t, s, was)
	if len(hub.whole) != 0 {
		t.Errorf("sent whole lists: %+v", hub.whole)
	}
}

// While one of several items with one ID and title is being removed, the list
// may show any of the others as gone.
func TestTodoTwinsWaitForARemoval(t *testing.T) {
	twins := todoList("completed", "in_progress", "pending")
	for i := range twins {
		twins[i].ID, twins[i].Title = "a", "Do a"
	}
	hub := &todoHub{todos: slices.Clone(twins)}
	s, answers := todoApp(hub)
	remove := protocol.TodoChange{Op: protocol.TodoChangeRemove, Item: twins[0]}
	s.ChangeThreadTodo("t", remove)
	answer := <-answers
	syncTodos(s, hub.todos)
	s.ChangeThreadTodo("t", remove)
	answer()
	wantTodos(t, s, twins[1:])
	if hub.calls != 1 || !slices.Equal(hub.todos, twins[1:]) {
		t.Errorf("%d calls, the hub has %+v", hub.calls, hub.todos)
	}
}

func TestTodoProgress(t *testing.T) {
	if done, total := TodoProgress(todoList("completed", "pending", "canceled", "in_progress", "completed")); done != 2 || total != 4 {
		t.Errorf("%d of %d, want 2 of 4", done, total)
	}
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
	if hub.calls != 2 || other.calls != 0 {
		t.Errorf("%d calls to their hub and %d to the other", hub.calls, other.calls)
	}
}
