package orchestrator

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// SaveThreadSettings puts the write in the same order as AnswerRequest,
// which holds the thread lock through delivery. Release it before waiting
// for an agent to switch modes, so Stop still works.
func (e *Engine) SaveThreadSettings(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	if p.PermissionMode == nil {
		return e.store.UpdateThread(ctx, p)
	}
	unlock, err := e.LockThread(ctx, p.ID)
	if err != nil {
		return protocol.Thread{}, err
	}
	before, err := e.store.GetThread(ctx, p.ID)
	if err != nil {
		unlock()
		return protocol.Thread{}, err
	}
	th, err := e.store.UpdateThread(ctx, p)
	as := e.session(p.ID)
	unlock()
	if err == nil && cmp.Or(th.PermissionMode, th.DefaultAccess).AllowsLess(cmp.Or(before.PermissionMode, before.DefaultAccess)) {
		e.lowerSessionAccess(ctx, as, th)
	}
	return th, err
}

// SavePreferences also orders a change to the default that a plan inherits.
func (e *Engine) SavePreferences(ctx context.Context, patch []byte) (protocol.AppPreferences, error) {
	e.defaultAccessMu.Lock()
	defer e.defaultAccessMu.Unlock()
	return e.store.UpdatePreferences(ctx, patch)
}

// LowerDefaultAccess applies a drop in the machine default to turns of
// threads following it. A slow agent must not delay the others.
func (e *Engine) LowerDefaultAccess(ctx context.Context) {
	e.sessionsMu.Lock()
	ids := slices.Collect(maps.Keys(e.sessions))
	e.sessionsMu.Unlock()
	var pending sync.WaitGroup
	for _, id := range ids {
		if th, err := e.store.GetThread(ctx, id); err == nil && th.PermissionMode == "" {
			pending.Go(func() { e.LowerRunningAccess(ctx, th) })
		}
	}
	pending.Wait()
}

// LowerRunningAccess follows a stored reduction. A starting turn either sees
// it at dispatch or has registered its session by the time we take the lock.
// Leave Stop free while the agent answers.
func (e *Engine) LowerRunningAccess(ctx context.Context, th protocol.Thread) {
	unlock := e.threadLocks.Lock(th.ID)
	as := e.session(th.ID)
	unlock()
	e.lowerSessionAccess(ctx, as, th)
}

func (e *Engine) lowerSessionAccess(ctx context.Context, as *activeSession, th protocol.Thread) {
	if as == nil {
		return
	}
	as.accessMu.Lock()
	defer as.accessMu.Unlock()
	mode := cmp.Or(th.PermissionMode, th.DefaultAccess, protocol.PermissionSupervised).OrPlan()
	as.mu.Lock()
	agent, ok := as.session.(provider.PermissionLowerer)
	run, turn := as.activeRunID, as.activeTurnID
	lower := ok && !as.closed && as.stop == stopNothing && (run != "" || as.followUp != nil) && mode.AllowsLess(as.permissionMode)
	as.mu.Unlock()
	if !lower {
		return
	}

	// Keep the old ceiling for steering, other agents and the UI until the
	// process confirms. A late answer must never change a replacement turn.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if agent.LowerPermission(ctx, mode) != nil || ctx.Err() != nil || e.session(th.ID) != as {
		return
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	// An independent mode notification may already have lowered it further.
	if !as.closed && as.stop == stopNothing && as.activeRunID == run && as.activeTurnID == turn && mode.AllowsLess(as.permissionMode) {
		e.setAccessOfRunLocked(as, mode)
	}
}
