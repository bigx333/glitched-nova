package orchestrator

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// Admission and reservation are mutually exclusive. The empty key covers a
// whole sandbox, including chats and terminals that don't exist yet.
type chatAdmission struct {
	mu     sync.Mutex
	active map[string]int
	held   map[string]*DeletionReservation
}

type DeletionReservation struct {
	gate *chatAdmission
	done chan struct{}
}

type deletingKey struct{}

func (r *DeletionReservation) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, deletingKey{}, r)
}

func (r *DeletionReservation) Release() {
	g := r.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, h := range g.held {
		if h == r {
			delete(g.held, id)
		}
	}
	close(r.done)
}

func (g *chatAdmission) enter(id string, owner *DeletionReservation) (func(), <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.held[""]
	if r == nil {
		r = g.held[id]
	}
	if r != nil && r != owner {
		return nil, r.done
	}
	if g.active == nil {
		g.active = make(map[string]int)
	}
	g.active[id]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active[id]--
		if g.active[id] == 0 {
			delete(g.active, id)
		}
	}, nil
}

func deletingError() error {
	return protocol.NewRPCError(protocol.ErrCodePrecondition, "this chat or its sandbox is being deleted", true)
}

// AdmitChat refuses new input before taking a thread lock or touching the session.
func (e *Engine) AdmitChat(ctx context.Context, id string) (func(), error) {
	owner, _ := ctx.Value(deletingKey{}).(*DeletionReservation)
	leave, wait := e.admission.enter(id, owner)
	if wait != nil {
		return nil, deletingError()
	}
	return leave, nil
}

// A provider event or queued send already belongs to the chat. Keep it in
// order until the deletion is given up or the thread record is gone.
func (e *Engine) awaitChat(id string) func() {
	for {
		leave, wait := e.admission.enter(id, nil)
		if wait == nil {
			return leave
		}
		<-wait
	}
}

func (g *chatAdmission) reserve(ids []string) (*DeletionReservation, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held[""] != nil {
		return nil, deletingError()
	}
	for _, id := range ids {
		if g.held[id] != nil || id == "" && len(g.held) > 0 {
			return nil, deletingError()
		}
		if g.active[id] > 0 || id == "" && len(g.active) > 0 {
			return nil, nil
		}
	}
	if g.held == nil {
		g.held = make(map[string]*DeletionReservation)
	}
	r := &DeletionReservation{gate: g, done: make(chan struct{})}
	for _, id := range ids {
		g.held[id] = r
	}
	return r, nil
}

// ReserveDeletion waits for admitted calls without holding any thread locks.
// A failed preparation never stops the agent or takes ownership of its end.
func (e *Engine) ReserveDeletion(ctx context.Context, ids []string, whole bool) (*DeletionReservation, error) {
	if whole {
		ids = []string{""}
	}
	var r *DeletionReservation
	for r == nil {
		var err error
		r, err = e.admission.reserve(ids)
		if err != nil {
			return nil, err
		}
		if r == nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	e.sessionsMu.Lock()
	var active []*activeSession
	for id, as := range e.sessions {
		if whole || slices.Contains(ids, id) {
			active = append(active, as)
		}
	}
	e.sessionsMu.Unlock()
	for _, as := range active {
		e.flushStreamedText(ctx, as, 0)
	}
	e.unstoredMu.Lock()
	defer e.unstoredMu.Unlock()
	for _, texts := range e.unstored {
		if len(texts) > 0 && (whole || slices.Contains(ids, texts[0].ThreadID)) {
			r.Release()
			return nil, errors.New("a reply has not been saved yet")
		}
	}
	return r, nil
}
