package state

import (
	"context"
	"errors"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

const threadTodosTimeout = 15 * time.Second

const (
	todoPending   = "pending"
	todoCompleted = "completed"
	todoCanceled  = "canceled"
)

// ThreadTodosUpdateParams carries a thread's whole to-do list over
// protocol.MethodThreadUpdate, also an empty one.
type ThreadTodosUpdateParams struct {
	ID    string              `json:"id"`
	Todos []protocol.TodoItem `json:"todos"`
}

// TodoProgress counts the finished items of todos and all that count: a
// canceled one is no longer to be done.
func TodoProgress(todos []protocol.TodoItem) (done, total int) {
	for _, td := range todos {
		switch td.Status {
		case todoCompleted:
			done++
			total++
		case todoCanceled:
		default:
			total++
		}
	}
	return done, total
}

// todoEdits are the changes of one thread's to-dos that the hub has not
// answered. One list is sent after the other, the latest last, so that no
// older one stays on the hub.
type todoEdits struct {
	latest []protocol.TodoItem // the list with every change
	more   bool                // latest changed since it was last sent
	onHub  []protocol.TodoItem // the last list the hub is known to have
	// seen has the lists these changes started from or made. A sync can bring
	// one of them back; any other list is somebody else's change.
	seen [][]protocol.TodoItem
}

func (f *todoEdits) knows(todos []protocol.TodoItem) bool {
	return slices.ContainsFunc(f.seen, func(l []protocol.TodoItem) bool { return slices.Equal(l, todos) })
}

// SetThreadTodoDone ticks td, item i of the thread's to-dos as shown, on or
// off and saves the list.
func (s *AppState) SetThreadTodoDone(threadID string, i int, td protocol.TodoItem, done bool) {
	s.EditThreadTodos(threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
		if i = findTodo(todos, i, td); i >= 0 {
			todos[i].Status = todoPending
			if done {
				todos[i].Status = todoCompleted
			}
		}
		return todos
	})
}

// DeleteThreadTodo removes td, item i of the thread's to-dos as shown, and
// saves the list.
func (s *AppState) DeleteThreadTodo(threadID string, i int, td protocol.TodoItem) {
	s.EditThreadTodos(threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
		if i = findTodo(todos, i, td); i >= 0 {
			todos = slices.Delete(todos, i, i+1)
		}
		return todos
	})
}

// findTodo returns where td is in todos, or -1. Agents name the items, so two
// can have one ID: the place it was shown at goes first.
func findTodo(todos []protocol.TodoItem, i int, td protocol.TodoItem) int {
	same := func(t protocol.TodoItem) bool { return t.ID == td.ID && t.Title == td.Title }
	if i >= 0 && i < len(todos) && same(todos[i]) {
		return i
	}
	return slices.IndexFunc(todos, same)
}

// EditThreadTodos shows the thread's to-dos as edit changes them, in every copy
// of the thread, and saves them on the hub. If that fails, the hub's list shows
// again and the reason is in a toast and in TodoSaveError. edit gets a list of
// its own to change.
func (s *AppState) EditThreadTodos(threadID string, edit func([]protocol.TodoItem) []protocol.TodoItem) {
	var shown []protocol.TodoItem
	found := false
	s.updateThreadCopies(threadID, func(t *protocol.Thread) {
		if !found {
			shown, found = t.Todos, true
		}
	})
	if !found {
		return
	}
	f, waiting := s.todoEdits[threadID]
	switch {
	case !waiting:
		f = &todoEdits{onHub: shown, latest: shown, seen: [][]protocol.TodoItem{shown}}
	case !f.knows(shown): // News from the hub, as when the agent changed the list.
		f.onHub, f.latest, f.seen = shown, shown, append(f.seen, shown)
	}
	next := edit(slices.Clone(f.latest))
	if slices.Equal(next, f.latest) {
		return
	}
	f.latest, f.seen = next, append(f.seen, next)
	delete(s.todoErrors, threadID)
	s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { t.Todos = slices.Clone(next) })
	if s.Backend == nil {
		return
	}
	if waiting {
		f.more = true
		return
	}
	if s.todoEdits == nil {
		s.todoEdits = make(map[string]*todoEdits)
	}
	s.todoEdits[threadID] = f
	s.sendTodos(threadID, f)
}

func (s *AppState) sendTodos(threadID string, f *todoEdits) {
	list, backend, epoch := append([]protocol.TodoItem{}, f.latest...), s.Backend, s.HubEpoch()
	f.more = false
	var got protocol.Thread
	reread := false
	s.runAsync(threadTodosTimeout, func(ctx context.Context) error {
		err := backend.Call(ctx, protocol.MethodThreadUpdate, ThreadTodosUpdateParams{ID: threadID, Todos: list}, &got)
		if err != nil {
			got = protocol.Thread{}
			reread = backend.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: threadID}, &got) == nil && got.ID != ""
		}
		return err
	}, func(err error) {
		if epoch != s.HubEpoch() {
			return
		}
		switch {
		case reread, err == nil && len(got.Todos) > 0:
			f.onHub = got.Todos
		case err == nil:
			f.onHub = list
		}
		if f.more {
			s.sendTodos(threadID, f)
			return
		}
		delete(s.todoEdits, threadID)
		if err != nil {
			reason := todoSaveReason(err)
			if s.todoErrors == nil {
				s.todoErrors = make(map[string]string)
			}
			s.todoErrors[threadID] = reason
			s.PushToast(ToastError, "Failed to save todos", reason)
		}
		s.UpdateThreadCopies(threadID, func(t *protocol.Thread) {
			if reread || f.knows(t.Todos) {
				t.Todos = slices.Clone(f.onHub)
			}
		})
	})
}

func todoSaveReason(err error) string {
	switch {
	case errors.Is(err, ErrBackendUnavailable):
		return "The app isn't connected to the hub."
	case errors.Is(err, context.DeadlineExceeded):
		return "The hub didn't answer in time."
	}
	return err.Error()
}

// TodoSaveError returns why the last change of the thread's to-dos was not
// saved, or "" if it was or still waits. It changes with DomainThreads.
func (s *AppState) TodoSaveError(threadID string) string { return s.todoErrors[threadID] }
