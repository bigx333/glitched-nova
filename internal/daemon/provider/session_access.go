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
	mu                 sync.Mutex
	current, requested protocol.PermissionMode
	stopping           bool
	ctrl               *TurnControl
}

// Limit bounds calls through Nova. Upper is what the process might still do
// while a reduction is in flight or the session is stopping.
type AccessState struct {
	Limit, Upper protocol.PermissionMode
	Stopping     bool
	current      protocol.PermissionMode // last confirmed mode, for interpreting status reports
}

func NewSessionAccess(mode protocol.PermissionMode, ctrl *TurnControl) *SessionAccess {
	return &SessionAccess{current: mode, ctrl: ctrl}
}

func (a *SessionAccess) State() AccessState {
	if a == nil {
		return AccessState{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stateLocked()
}

// Until confirmation, Nova's calls have the lesser access and the process
// might have the greater. A status report alone cannot confirm a change.
func (a *SessionAccess) stateLocked() AccessState {
	s := AccessState{Limit: a.current, Upper: a.current, current: a.current, Stopping: a.stopping}
	if a.requested != "" {
		if a.requested.AllowsLess(a.current) {
			s.Limit = a.requested
		} else {
			s.Upper = a.requested
		}
	}
	return s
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
	if !a.stopping {
		a.stopping = true
		if a.ctrl != nil {
			a.ctrl.cancelSession()
		}
	}
}

// Confirm applies the agent's reply to a request on the reader, before any
// later tool request or notification.
func (a *SessionAccess) Confirm(mode protocol.PermissionMode) AccessState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.stopping && a.requested == mode {
		a.current, a.requested = mode, ""
		return a.stateLocked()
	}
	return a.reportLocked(mode)
}

// Report applies a mode that the agent names on its own. While a change is
// under way it can only stop the session: the reply to the request decides.
func (a *SessionAccess) Report(mode protocol.PermissionMode) AccessState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reportLocked(mode)
}

func (a *SessionAccess) reportLocked(mode protocol.PermissionMode) AccessState {
	if !a.stopping && mode != a.requested {
		switch {
		case a.current.AllowsLess(mode):
			a.requested, a.current = a.stateLocked().Limit, mode
			a.stopLocked()
		case a.requested == "":
			a.current = mode
		}
	}
	return a.stateLocked()
}

// Lower accepts only the exact confirmation recorded by the reader.
func (a *SessionAccess) Lower(ctx context.Context, agent PermissionLowerer, mode protocol.PermissionMode) {
	_ = a.change(mode, false, func(m protocol.PermissionMode) error {
		return agent.LowerPermission(ctx, m)
	})
}

// DeliverPlan bounds calls before the agent can act on the answer.
func (a *SessionAccess) DeliverPlan(mode protocol.PermissionMode, tell func(protocol.PermissionMode) error) error {
	return a.change(mode, true, tell)
}

func (a *SessionAccess) change(mode protocol.PermissionMode, plan bool, send func(protocol.PermissionMode) error) error {
	a.mu.Lock()
	if a.stopping || a.requested != "" || a.current.AllowsLess(mode) && !(plan && a.current == protocol.PermissionPlan) {
		a.stopLocked()
		a.mu.Unlock()
		return ErrPlanAccess
	}
	a.requested = mode
	a.mu.Unlock()

	err := send(mode)
	a.mu.Lock()
	defer a.mu.Unlock()
	// Claude Code and ACP confirm a change on the reader before releasing
	// a plan. For a plan that starts a new turn, delivery sets its mode.
	if err == nil && !a.stopping {
		if plan && a.requested == mode {
			a.current, a.requested = mode, ""
		}
		if a.current == mode && a.requested == "" {
			return nil
		}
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
