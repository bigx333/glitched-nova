package state

import (
	"errors"
	"slices"

	"glitched-nova/internal/protocol"
)

// TodoProgress counts a thread's todos done and in total. Canceled todos
// count toward neither, so every surface shows the same progress.
func TodoProgress(todos []protocol.TodoItem) (done, total int) {
	for _, td := range todos {
		switch td.Status {
		case "canceled":
			continue
		case "completed":
			done++
		}
		total++
	}
	return done, total
}

// TodoSender persists threadID's whole todo list and calls done with the
// result on the UI thread.
type TodoSender func(threadID string, todos []protocol.TodoItem, done func(error))

// todoSave is one thread's save queue: confirmed is the list the server
// last accepted, optimistic is what this queue last wrote locally,
// externallyRefreshed marks that confirmed came from a newer server push
// while a save was in flight, and pending holds edits queued while in flight.
type todoSave struct {
	confirmed           []protocol.TodoItem
	optimistic          []protocol.TodoItem
	externallyRefreshed bool
	pending             []func([]protocol.TodoItem) []protocol.TodoItem
}

// SaveThreadTodos sets threadID's todos to update(current) at once and
// persists them through send. A thread keeps at most one save in flight:
// edits made meanwhile are queued as mutations and replayed onto the latest
// server state when it ends, so neither a slow earlier save nor an
// intervening daemon refresh drops local edits or remote additions. Callers
// must keep update deterministic across replays (construct any new item ID
// before calling SaveThreadTodos). When the last save fails with no newer edit
// pending, the todos roll back to what the server last confirmed unless a
// newer daemon list already replaced them. With no backend the edit stays
// local.
func (s *AppState) SaveThreadTodos(threadID string, update func([]protocol.TodoItem) []protocol.TodoItem, send TodoSender) {
	th, ok := s.FindThread(threadID)
	if !ok {
		return
	}
	if q := s.todoSaves[threadID]; q != nil {
		base := q.optimistic
		if !slices.Equal(th.Todos, q.optimistic) {
			// A daemon refresh arrived since our last local write; rebase
			// queued mutations onto the fresh server list so remote additions
			// are preserved.
			server := slices.Clone(th.Todos)
			q.confirmed = server
			q.externallyRefreshed = true
			base = applyTodoUpdates(server, q.pending)
		}
		q.pending = append(q.pending, update)
		next := update(slices.Clone(base))
		q.optimistic = slices.Clone(next)
		s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Todos = slices.Clone(next) })
		return
	}
	before := slices.Clone(th.Todos)
	next := update(slices.Clone(before))
	s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Todos = slices.Clone(next) })
	if s.Backend == nil {
		return
	}
	if s.todoSaves == nil {
		s.todoSaves = map[string]*todoSave{}
	}
	q := &todoSave{confirmed: before, optimistic: slices.Clone(next)}
	s.todoSaves[threadID] = q
	s.flushTodos(threadID, q, send)
}

func applyTodoUpdates(base []protocol.TodoItem, updates []func([]protocol.TodoItem) []protocol.TodoItem) []protocol.TodoItem {
	cur := slices.Clone(base)
	for _, fn := range updates {
		cur = fn(slices.Clone(cur))
	}
	return cur
}

func (s *AppState) flushTodos(threadID string, q *todoSave, send TodoSender) {
	if _, ok := s.FindThread(threadID); !ok {
		delete(s.todoSaves, threadID)
		return
	}
	todos := slices.Clone(q.optimistic)
	q.pending = nil
	q.externallyRefreshed = false
	send(threadID, slices.Clone(todos), func(err error) {
		th, exists := s.FindThread(threadID)
		refreshed := exists && !slices.Equal(th.Todos, q.optimistic)
		if refreshed {
			q.confirmed = slices.Clone(th.Todos)
		} else if err == nil && !q.externallyRefreshed {
			q.confirmed = todos
		}
		if len(q.pending) > 0 {
			if refreshed {
				next := applyTodoUpdates(q.confirmed, q.pending)
				q.optimistic = slices.Clone(next)
				s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Todos = slices.Clone(next) })
			}
			s.flushTodos(threadID, q, send)
			return
		}
		delete(s.todoSaves, threadID)
		if err == nil {
			return
		}
		if exists && slices.Equal(th.Todos, todos) {
			s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Todos = slices.Clone(q.confirmed) })
		}
		if !errors.Is(err, ErrBackendUnavailable) {
			s.PushToast(ToastError, "Couldn’t save tasks", err.Error())
		}
	})
}
