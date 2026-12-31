package provider

import (
	"context"
	"errors"
	"io"
	"sync"

	"glitched-nova/internal/protocol"
)

// SessionAccess belongs to one provider process. The reader, the callers
// waiting for replies and the run all consult the same record. In particular
// an event is only a wakeup: its mode may already have been superseded.
type SessionAccess struct {
	mu          sync.Mutex
	state       AccessState
	planPending bool
}

// Limit bounds what Nova will let the agent do. Upper is what the process
// might still do, including during a change or while it is being stopped.
type AccessState struct {
	Limit, Upper protocol.PermissionMode
	Stopping     bool
}

func NewSessionAccess(mode protocol.PermissionMode) *SessionAccess {
	return &SessionAccess{state: AccessState{Limit: mode, Upper: mode}}
}

func (a *SessionAccess) State() AccessState {
	if a == nil {
		return AccessState{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// Report records a mode confirmed by the provider, including a reply to
// a settings or message change. Do this before publishing the event.
func (a *SessionAccess) Report(mode protocol.PermissionMode) AccessState {
	state, _ := a.change(mode, nil)
	return state
}

// DeliverPlan is the only change allowed to lift a limit. Bound calls before
// the agent can act on the plan, keeping both possible modes visible.
func (a *SessionAccess) DeliverPlan(mode protocol.PermissionMode, tell func(protocol.PermissionMode) error) error {
	_, err := a.change(mode, tell)
	return err
}

// change is the sole writer of the session limit. A breach is terminal,
// even if a delayed reply or another notification arrives afterwards.
func (a *SessionAccess) change(mode protocol.PermissionMode, plan func(protocol.PermissionMode) error) (AccessState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := &a.state
	if s.Stopping {
		return *s, ErrSessionClosed
	}
	if plan == nil {
		if s.Limit.AllowsLess(mode) {
			s.Stopping = true
			if s.Upper.AllowsLess(mode) {
				s.Upper = mode
			}
		} else {
			s.Limit = mode
			if !a.planPending {
				s.Upper = mode
			}
		}
		return *s, nil
	}

	if a.planPending || s.Limit != protocol.PermissionPlan && s.Limit.AllowsLess(mode) {
		s.Stopping = true
		return *s, ErrPlanAccess
	}
	before := *s
	a.planPending = true
	s.Limit = mode
	if s.Upper.AllowsLess(mode) {
		s.Upper = mode
	}
	a.mu.Unlock()
	err := plan(mode)
	a.mu.Lock()
	a.planPending = false
	switch {
	case s.Stopping:
		return *s, ErrPlanAccess
	case err == nil:
		s.Upper = s.Limit
	case planRefused(err):
		if s.Limit == mode {
			*s = before
		}
	default:
		// Lost replies and write failures cannot prove that the process
		// is still in its old mode. Stop before recording the failure.
		s.Stopping = true
	}
	return *s, err
}

// A transport error is never proof of refusal.
func planRefused(err error) bool {
	_, refused := errors.AsType[*codexRPCError](err)
	return refused || errors.Is(err, ErrRequestNotFound) || errors.Is(err, ErrTurnStopped) || errors.Is(err, ErrUnsupported)
}

// A child that stops reading can fill the pipe before we even start waiting
// for a reply. Close only during the write. A missing reply alone needn't
// tear down an otherwise healthy session.
func writeWithContext(ctx context.Context, input io.Closer, write func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = input.Close() })
	err := write()
	if !stop() {
		return ctx.Err()
	}
	return err
}
