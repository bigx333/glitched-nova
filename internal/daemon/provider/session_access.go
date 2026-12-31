package provider

import (
	"context"
	"io"
	"sync"

	"glitched-nova/internal/protocol"
)

// SessionAccess belongs to one process. Reader and run consult the same
// record: by the time an event is delivered its mode may be out of date.
type SessionAccess struct {
	mu    sync.Mutex
	state AccessState
	ctrl  *TurnControl
}

// Limit bounds calls through Nova. Upper is what the process might still do
// while a reduction is in flight or the session is stopping.
type AccessState struct {
	Limit, Upper protocol.PermissionMode
	Stopping     bool
	planFrom     protocol.PermissionMode // while the agent is taking a plan answer
}

func NewSessionAccess(mode protocol.PermissionMode, ctrl *TurnControl) *SessionAccess {
	return &SessionAccess{state: AccessState{Limit: mode, Upper: mode}, ctrl: ctrl}
}

func (a *SessionAccess) State() AccessState {
	if a == nil {
		return AccessState{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// No unconfirmed change leaves a usable process. Publish that fact before
// cancellation can close its input, wake another writer or end the turn.
func (a *SessionAccess) stop() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.stopLocked()
	a.mu.Unlock()
}

func (a *SessionAccess) stopLocked() {
	if !a.state.Stopping {
		a.state.Stopping = true
		if a.ctrl != nil {
			a.ctrl.cancelSession()
		}
	}
}

// Report applies a confirmed mode on the reader, before any later tool
// request or notification. Only a plan approval can lift the limit.
func (a *SessionAccess) Report(mode protocol.PermissionMode) AccessState {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := &a.state
	if s.Limit.AllowsLess(mode) {
		if s.Upper.AllowsLess(mode) {
			s.Upper = mode
		}
		a.stopLocked()
	} else if !s.Stopping {
		s.Limit = mode
		if s.planFrom == "" {
			s.Upper = mode
		}
	}
	return *s
}

// Lower accepts only the exact confirmation recorded by the reader.
func (a *SessionAccess) Lower(ctx context.Context, agent PermissionLowerer, mode protocol.PermissionMode) {
	_ = a.finish(mode, agent.LowerPermission(ctx, mode))
}

// DeliverPlan bounds calls before the agent can act on the answer. Keep
// both possible modes visible until delivery has succeeded.
func (a *SessionAccess) DeliverPlan(mode protocol.PermissionMode, tell func(protocol.PermissionMode) error) error {
	a.mu.Lock()
	s := &a.state
	if s.Stopping || s.planFrom != "" || s.Limit != protocol.PermissionPlan && s.Limit.AllowsLess(mode) {
		a.stopLocked()
		a.mu.Unlock()
		return ErrPlanAccess
	}
	s.planFrom = s.Limit
	s.Limit = mode
	if s.Upper.AllowsLess(mode) {
		s.Upper = mode
	}
	a.mu.Unlock()

	return a.finish(mode, tell(mode))
}

// A refusal, partial reply or lost write has the same outcome. We cannot
// safely make another call on this process, even under the previous limit.
func (a *SessionAccess) finish(mode protocol.PermissionMode, err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.planFrom = ""
	if err == nil && !a.state.Stopping && a.state.Limit == mode {
		a.state.Upper = mode
		return nil
	}
	a.stopLocked()
	if err != nil {
		return err
	}
	return ErrPlanAccess
}

// A deadline can expire waiting for a different writer on the same pipe.
// Never close that pipe while the process still counts as reusable.
func (a *SessionAccess) write(ctx context.Context, input io.Closer, write func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.State().Stopping {
		return ErrSessionClosed
	}
	stop := context.AfterFunc(ctx, func() {
		a.stop()
		_ = input.Close()
	})
	err := write()
	if !stop() {
		a.stop()
		return ctx.Err()
	}
	return err
}
