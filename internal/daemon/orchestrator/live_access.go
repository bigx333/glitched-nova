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
	lower := ok && !as.closed && (run != "" || as.followUp != nil) && mode.AllowsLess(as.permissionMode)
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
	if !as.closed && as.activeRunID == run && as.activeTurnID == turn {
		e.setAccessOfRunLocked(as, mode)
	}
}
