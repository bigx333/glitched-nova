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

// todoEdit changes a list of to-dos of its own. It can run more than once, on
// newer lists too.
type todoEdit func([]protocol.TodoItem) []protocol.TodoItem

// todoEdits are the changes of one thread's to-dos that the hub has not
// answered. The copies of the thread keep the hub's list meanwhile, and
// ThreadTodos lays the changes over it. The hub takes only whole lists, so they
// are sent one after another, each made from the list the hub has just then.
type todoEdits struct {
	// call and epoch are of the hub the first change was made on.
	call    func(context.Context, string, any, any) error
	epoch   uint64
	waiting []todoEdit
	onHub   []protocol.TodoItem // the newest list known to be on the hub
	// seen has the hub's lists that led to onHub. A sync read earlier can bring
	// one back; any other list is somebody else's change.
	seen [][]protocol.TodoItem
}

func (f *todoEdits) knows(todos []protocol.TodoItem) bool {
	return slices.ContainsFunc(f.seen, func(l []protocol.TodoItem) bool { return slices.Equal(l, todos) })
}

func (f *todoEdits) setHub(todos []protocol.TodoItem) {
	f.onHub, f.seen = todos, append(f.seen, todos)
}

// over returns todos with the waiting changes.
func (f *todoEdits) over(todos []protocol.TodoItem) []protocol.TodoItem {
	return editTodos(todos, f.waiting)
}

func editTodos(todos []protocol.TodoItem, edits []todoEdit) []protocol.TodoItem {
	todos = append([]protocol.TodoItem{}, todos...)
	for _, edit := range edits {
		todos = edit(todos)
	}
	return todos
}

// ThreadTodos returns the to-dos of th, a cached thread, as they are shown:
// with the changes that the hub has not answered.
func (s *AppState) ThreadTodos(th *protocol.Thread) []protocol.TodoItem {
	f := s.todoEdits[th.ID]
	if f == nil {
		return th.Todos
	}
	if f.knows(th.Todos) {
		return f.over(f.onHub)
	}
	return f.over(th.Todos)
}

// SetThreadTodoDone ticks td, item i of the thread's to-dos as shown, on or
// off and saves the list.
func (s *AppState) SetThreadTodoDone(threadID string, i int, td protocol.TodoItem, done bool) {
	s.EditThreadTodos(threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
		if i := findTodo(todos, i, td); i >= 0 {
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
		if i := findTodo(todos, i, td); i >= 0 {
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

// EditThreadTodos shows the thread's to-dos as edit changes them (see
// ThreadTodos) and saves them on the hub. If that fails, the change goes away
// again and the reason is in a toast and in TodoSaveError.
func (s *AppState) EditThreadTodos(threadID string, edit func([]protocol.TodoItem) []protocol.TodoItem) {
	f, sending := s.todoEdits[threadID]
	if !sending {
		f = &todoEdits{call: PinCall(s.Backend), epoch: s.HubEpoch()}
		s.updateThreadCopies(threadID, func(t *protocol.Thread) {
			if f.seen == nil {
				f.onHub = t.Todos // the copy that is shown
			}
			f.seen = append(f.seen, t.Todos)
		})
		if f.seen == nil {
			return
		}
	}
	s.noteTodos(threadID, f)
	if before := f.over(f.onHub); slices.Equal(before, edit(slices.Clone(before))) {
		return
	}
	f.waiting = append(f.waiting, edit)
	delete(s.todoErrors, threadID)
	if s.Backend == nil {
		todos := f.over(f.onHub)
		s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { t.Todos = slices.Clone(todos) })
		return
	}
	if s.todoEdits == nil {
		s.todoEdits = make(map[string]*todoEdits)
	}
	s.todoEdits[threadID] = f
	s.Touch(DomainThreads)
	if !sending {
		s.sendTodos(threadID, f)
	}
}

// noteTodos takes over a list that somebody else made and a sync brought, and
// reports whether there was one.
func (s *AppState) noteTodos(threadID string, f *todoEdits) (news bool) {
	s.updateThreadCopies(threadID, func(t *protocol.Thread) {
		if !f.knows(t.Todos) {
			f.setHub(t.Todos)
			news = true
		}
	})
	return news
}

// sendTodos saves the hub's list with all waiting changes.
func (s *AppState) sendTodos(threadID string, f *todoEdits) {
	s.noteTodos(threadID, f)
	base, edits, sent := f.onHub, slices.Clone(f.waiting), len(f.waiting)
	var list []protocol.TodoItem
	var onHub protocol.Thread
	read := func(ctx context.Context) error {
		onHub = protocol.Thread{}
		return f.call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: threadID}, &onHub)
	}
	// settle ends the sent changes once onHub, if it was read, is what the hub
	// has. If somebody else's list came meanwhile, either can be the newer one:
	// a list read now is newer than both.
	var settle func()
	settle = func() {
		if news := s.noteTodos(threadID, f); onHub.ID != "" {
			if news {
				s.runAsync(threadTodosTimeout, read, func(err error) {
					if f.epoch != s.HubEpoch() {
						return
					}
					if err != nil {
						onHub.ID = ""
					}
					settle()
				})
				return
			}
			f.setHub(onHub.Todos)
		}
		f.waiting = f.waiting[sent:]
		if len(f.waiting) > 0 {
			s.Touch(DomainThreads)
			s.sendTodos(threadID, f)
			return
		}
		delete(s.todoEdits, threadID)
		s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { t.Todos = slices.Clone(f.onHub) })
	}
	s.runAsync(threadTodosTimeout, func(ctx context.Context) error {
		// The agent may have changed its list since the app last got it.
		fresh := read(ctx) == nil && onHub.ID != ""
		if fresh {
			base = onHub.Todos
		}
		list = editTodos(base, edits)
		if fresh && slices.Equal(list, base) {
			return nil
		}
		onHub = protocol.Thread{}
		err := f.call(ctx, protocol.MethodThreadUpdate, ThreadTodosUpdateParams{ID: threadID, Todos: list}, &onHub)
		if err != nil && read(ctx) != nil {
			onHub.ID = ""
		}
		return err
	}, func(err error) {
		if f.epoch != s.HubEpoch() {
			return
		}
		f.seen = append(f.seen, base, list)
		if err == nil && onHub.ID == "" {
			onHub = protocol.Thread{ID: threadID, Todos: list}
		}
		if err != nil {
			f.waiting, sent = f.waiting[sent:], 0
			reason := todoSaveReason(err)
			if s.todoErrors == nil {
				s.todoErrors = make(map[string]string)
			}
			s.todoErrors[threadID] = reason
			s.PushToast(ToastError, "Failed to save todos", reason)
			s.Touch(DomainThreads)
		}
		settle()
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
