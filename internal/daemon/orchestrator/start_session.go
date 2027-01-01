package orchestrator

import (
	"context"
	"errors"
	"strings"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
)

const (
	startRetryDelay = time.Second            // Before an agent that quit as it started gets its second try.
	startTimeout    = 3 * time.Minute        // For an agent to start; loading a long conversation takes a while.
	startStopPoll   = 100 * time.Millisecond // How often a start that waits looks for a stop.
)

// startSession starts an agent for runID. After a stop, no turn may reach it: a
// process that raced with the stop may briefly run its startup code, and is
// ended at once. With again set, an agent that quit before it had begun, for a
// reason that may pass, is started once more. Each start is made with no more
// access than the thread has by then, and req tells which.
func (e *Engine) startSession(ctx, parent context.Context, adapter provider.ProviderAdapter, req *provider.SessionRequest, runID string, again bool) (provider.Session, *provider.TurnControl, error) {
	try := func() (provider.Session, *provider.TurnControl, error) {
		started, err := e.beginStart(ctx, adapter.DriverID(), req.ThreadID, runID)
		if err != nil {
			return nil, nil, err
		}
		defer started()
		if !e.mayStart(ctx, req.ThreadID, runID) {
			return nil, nil, errRunRefused
		}
		startCtx, cancel := context.WithTimeout(ctx, startTimeout)
		defer cancel()
		e.workersWG.Go(func() {
			e.waitToStart(startCtx, req.ThreadID, runID, nil)
			cancel()
		})
		ctrl := provider.NewTurnControl(parent)
		ctrl.Redact = func(s string) string { return secrets.RedactTail(s, e.redactValues(req.ThreadID)) }
		defer context.AfterFunc(startCtx, ctrl.Cancel)() // Also ends a blocked write.
		if mode := e.cappedAccess(ctx, req.ThreadID, req.PermissionMode); mode != req.PermissionMode {
			req.PermissionMode, req.Rights = mode, provider.SessionRights{} // Those are for the other mode.
		}
		req.Access = provider.NewSessionAccess(req.PermissionMode, ctrl)
		sess, err := adapter.StartSession(startCtx, *req, ctrl)
		if err != nil {
			ctrl.Cancel()
			return nil, nil, err
		}
		return sess, ctrl, nil
	}
	sess, ctrl, err := try()
	var early *provider.StartError
	if !again || !errors.As(err, &early) || !early.Temporary || !e.waitToStart(ctx, req.ThreadID, runID, time.After(startRetryDelay)) {
		return sess, ctrl, err
	}
	return try()
}

// mayStart reports whether an agent may still be started for runID, or for no
// run in particular.
func (e *Engine) mayStart(ctx context.Context, threadID, runID string) bool {
	if ctx.Err() != nil || e.closed.Load() {
		return false
	}
	if runID == "" {
		return true
	}
	defer e.threadLocks.Lock(threadID)()
	return e.runMayBegin(ctx, threadID, runID)
}

// waitToStart waits for ready, and reports whether the start may go on.
func (e *Engine) waitToStart(ctx context.Context, threadID, runID string, ready <-chan time.Time) bool {
	poll := time.NewTicker(startStopPoll)
	defer poll.Stop()
	for e.mayStart(ctx, threadID, runID) {
		select {
		case <-ready:
			return e.mayStart(ctx, threadID, runID)
		case <-ctx.Done():
		case <-poll.C:
		}
	}
	return false
}

// countStart counts a start of providerID as its work until started is called.
func (e *Engine) countStart(providerID string) (started func()) {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	return e.countStartLocked(providerID)
}

// countStartLocked is countStart for who has sessionsMu.
func (e *Engine) countStartLocked(providerID string) (started func()) {
	key := strings.ToLower(strings.TrimSpace(providerID))
	e.starting[key]++
	return func() {
		e.sessionsMu.Lock()
		e.starting[key]--
		e.sessionsMu.Unlock()
	}
}

// beginStart counts a session or turn of providerID as starting until started is
// called. While Nova replaces the provider's program, it waits.
func (e *Engine) beginStart(ctx context.Context, providerID, threadID, runID string) (started func(), err error) {
	key := strings.ToLower(strings.TrimSpace(providerID))
	for {
		e.sessionsMu.Lock()
		updated := e.updating[key]
		if updated == nil {
			defer e.sessionsMu.Unlock()
			return e.countStartLocked(providerID), nil
		}
		e.waitUpdate[threadID]++
		e.sessionsMu.Unlock()
		e.liveFactsChanged(ctx, threadID)
		may := e.waitToStart(ctx, threadID, runID, updated)
		e.sessionsMu.Lock()
		if e.waitUpdate[threadID]--; e.waitUpdate[threadID] == 0 {
			delete(e.waitUpdate, threadID)
		}
		e.sessionsMu.Unlock()
		e.liveFactsChanged(ctx, threadID)
		if !may {
			return nil, errRunRefused
		}
	}
}

// HoldStarts keeps new sessions and turns of providerID waiting until release is called.
// It refuses while the provider is at work. Only one caller may hold a provider.
func (e *Engine) HoldStarts(providerID string) (release func(), ok bool) {
	key := strings.ToLower(strings.TrimSpace(providerID))
	updated := make(chan time.Time)
	e.sessionsMu.Lock()
	e.updating[key] = updated
	e.sessionsMu.Unlock()
	release = func() {
		e.sessionsMu.Lock()
		delete(e.updating, key)
		e.sessionsMu.Unlock()
		close(updated)
	}
	if e.ActiveRunCountForProvider(providerID) > 0 {
		release()
		return nil, false
	}
	return release, true
}
