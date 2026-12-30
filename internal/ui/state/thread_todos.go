package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
// protocol.MethodThreadUpdate, also an empty one, for daemons that don't know
// protocol.TodoChange.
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
// answered, oldest first. They go to the hub that the first was made on, one
// after another, so that the last tap of an item is what stays.
type todoEdits struct {
	call    func(context.Context, string, any, any) error
	epoch   uint64
	waiting []protocol.TodoChange
}

// ThreadTodos returns the to-dos of th, a cached thread, as they are shown:
// with the changes that the hub has not answered.
func (s *AppState) ThreadTodos(th *protocol.Thread) []protocol.TodoItem {
	todos := th.Todos
	if f := s.todoEdits[th.ID]; f != nil {
		for _, change := range f.waiting {
			todos = change.Apply(todos)
		}
	}
	return todos
}

// SetThreadTodoDone ticks td, item i of the thread's to-dos as shown, on or
// off and saves it.
func (s *AppState) SetThreadTodoDone(threadID string, i int, td protocol.TodoItem, done bool) {
	td.Status = todoPending
	if done {
		td.Status = todoCompleted
	}
	s.ChangeThreadTodo(threadID, protocol.TodoChange{Op: protocol.TodoChangeSet, Index: i, Item: td})
}

// AddThreadTodo adds a to-do at the end of the thread's, unless title is blank.
func (s *AppState) AddThreadTodo(threadID, title string) bool {
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	td := protocol.TodoItem{ID: fmt.Sprintf("todo-%d", time.Now().UnixNano()), Title: title, Status: todoPending}
	s.ChangeThreadTodo(threadID, protocol.TodoChange{Op: protocol.TodoChangeAdd, Index: -1, Item: td})
	return true
}

// RemoveThreadTodo deletes td, item i of the thread's to-dos as shown.
func (s *AppState) RemoveThreadTodo(threadID string, i int, td protocol.TodoItem) {
	s.ChangeThreadTodo(threadID, protocol.TodoChange{Op: protocol.TodoChangeRemove, Index: i, Item: td})
}

// ChangeThreadTodo shows the thread's to-dos with the change (see ThreadTodos)
// and saves it on the hub. If that fails, it and those made after it
// go away again and the reason is in a toast and in TodoSaveError.
func (s *AppState) ChangeThreadTodo(threadID string, change protocol.TodoChange) {
	var shown []protocol.TodoItem
	s.updateThreadCopies(threadID, func(t *protocol.Thread) { // Crew on other machines is only in the rosters.
		if shown == nil {
			shown = s.ThreadTodos(t)
		}
	})
	todos := change.Apply(shown)
	if slices.Equal(shown, todos) {
		return
	}
	f := s.todoEdits[threadID]
	if f != nil && slices.ContainsFunc(f.waiting, func(w protocol.TodoChange) bool {
		return w.Op == protocol.TodoChangeRemove && w.Item.ID == change.Item.ID && w.Item.Title == change.Item.Title
	}) {
		s.Touch(DomainThreads)
		return // Which of its twins this is can't be told until the hub has answered.
	}
	delete(s.todoErrors, threadID)
	if s.Backend == nil {
		s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { t.Todos = slices.Clone(todos) })
		return
	}
	if f != nil {
		f.waiting = append(f.waiting, change)
		s.Touch(DomainThreads)
		return
	}
	f = &todoEdits{call: PinCall(s.Backend), epoch: s.HubEpoch(), waiting: []protocol.TodoChange{change}}
	if s.todoEdits == nil {
		s.todoEdits = make(map[string]*todoEdits)
	}
	s.todoEdits[threadID] = f
	s.Touch(DomainThreads)
	s.sendTodoChange(threadID, f)
}

func (s *AppState) sendTodoChange(threadID string, f *todoEdits) {
	change := f.waiting[0]
	var before [][]protocol.TodoItem
	s.updateThreadCopies(threadID, func(t *protocol.Thread) { before = append(before, t.Todos) })
	var onHub protocol.Thread
	s.runAsync(threadTodosTimeout, func(ctx context.Context) error {
		err := f.call(ctx, protocol.MethodThreadUpdate, protocol.ThreadUpdateParams{ID: threadID, TodoChange: &change}, &onHub)
		if err != nil {
			return err
		}
		if onHub.TodoChangeDone {
			return nil
		}
		// An older daemon takes only whole lists and has answered with its own.
		if onHub.ID == "" && len(before) > 0 {
			onHub.Todos = before[0]
		}
		if todos := change.Apply(onHub.Todos); !slices.Equal(todos, onHub.Todos) {
			onHub.Todos = todos
			return f.call(ctx, protocol.MethodThreadUpdate, ThreadTodosUpdateParams{ID: threadID, Todos: todos}, &protocol.Thread{})
		}
		return nil
	}, func(err error) {
		if f.epoch != s.HubEpoch() {
			return
		}
		if err == nil {
			f.waiting = f.waiting[1:]
			s.updateThreadCopies(threadID, func(t *protocol.Thread) {
				// A list that a sync brought meanwhile can be newer than the answer.
				if slices.ContainsFunc(before, func(l []protocol.TodoItem) bool { return sameTodos(l, t.Todos) }) {
					t.Todos = slices.Clone(onHub.Todos)
				}
			})
		} else {
			f.waiting = nil // The later ones were made in a list that is not to be.
			reason := todoSaveReason(err)
			if s.todoErrors == nil {
				s.todoErrors = make(map[string]string)
			}
			s.todoErrors[threadID] = reason
			s.PushToast(ToastError, "Failed to save todos", reason)
		}
		if len(f.waiting) > 0 {
			s.sendTodoChange(threadID, f)
		} else {
			delete(s.todoEdits, threadID)
		}
		s.Touch(DomainThreads)
	})
}

// sameTodos reports whether a and b are one list, not just equal ones.
func sameTodos(a, b []protocol.TodoItem) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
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
