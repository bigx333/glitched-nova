package orchestrator

import (
	"context"
	"log"
	"strings"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// An agent's process that has had nothing to do for an hour is ended, as when
// its thread is archived, and the next message resumes the conversation, as
// after a restart of the daemon. Whatever leaves a doubt keeps the process.

const (
	// agentRestAfter is how long an agent must have had nothing to do.
	agentRestAfter = time.Hour
	// agentRestCheck is how often idle agents are looked at.
	agentRestCheck = 10 * time.Minute
)

// restedSession is what the next session of a thread has to know of the one
// that was ended.
type restedSession struct {
	providerID     string
	sessionID      string
	permissionMode protocol.PermissionMode
	rights         provider.SessionRights
}

func (e *Engine) restLoop(ctx context.Context) {
	defer e.workersWG.Done()
	tick := time.NewTicker(agentRestCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.restIdleAgents(ctx)
		}
	}
}

func (e *Engine) restIdleAgents(ctx context.Context) {
	e.sessionsMu.Lock()
	all := make([]*activeSession, 0, len(e.sessions))
	for _, as := range e.sessions {
		all = append(all, as)
	}
	e.sessionsMu.Unlock()
	for _, as := range all {
		if ctx.Err() == nil && as.idleFor(e.nowFn()) >= agentRestAfter {
			e.restAgent(ctx, as)
		}
	}
}

// restAgent ends the session if really nothing needs it. The thread's lock is
// held until the process is gone: a message comes either before, and the
// thread is busy, or after, and resumes the conversation, so that two
// processes never work on one.
func (e *Engine) restAgent(ctx context.Context, as *activeSession) {
	unlock := e.threadLocks.Lock(as.threadID)
	defer unlock()
	if !e.threadAtRest(ctx, as) || as.whyItStays(ctx) != "" {
		return
	}
	if as.idleFor(e.nowFn()) < agentRestAfter || !e.takeIdleSession(as) {
		return
	}
	e.keepRights(as)
	as.ctrl.Cancel()
	if err := as.session.Close(); err != nil {
		log.Printf("orchestrator: rest the agent of thread %s: %v", as.threadID, err)
	}
}

// idleFor is how long the session has had nothing to do; 0 if it has.
func (as *activeSession) idleFor(now time.Time) time.Duration {
	as.mu.Lock()
	defer as.mu.Unlock()
	if !as.idleLocked() || !as.turnEnded || as.idleSince.IsZero() {
		return 0
	}
	return now.Sub(as.idleSince)
}

func (as *activeSession) idleLocked() bool {
	return !as.closed && as.activeRunID == "" && !as.settling && as.followUp == nil &&
		as.pendingSteerID == "" && len(as.openItems) == 0 && len(as.openRequests) == 0 && len(as.ledgerNotifications) == 0 &&
		(as.ctrl == nil || len(as.ctrl.PendingSteers()) == 0)
}

// whyItStays says what speaks against ending the process of an idle session;
// it is empty if nothing does.
func (as *activeSession) whyItStays(ctx context.Context) string {
	if r, ok := as.session.(provider.Rester); ok {
		if why := r.Rest().Why; why != "" {
			return why
		}
	}
	as.mu.Lock()
	since := as.toolsSince
	as.mu.Unlock()
	if as.ctrl == nil {
		return ""
	}
	switch left, err := as.ctrl.LeftRunning(ctx, since); {
	case err != nil:
		return err.Error()
	case left:
		return "something it started still runs"
	}
	return ""
}

// takeIdleSession takes the session off its thread, unless it has got
// something to do meanwhile. The caller ends it.
func (e *Engine) takeIdleSession(as *activeSession) bool {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	as.mu.Lock()
	defer as.mu.Unlock()
	if e.closed.Load() || e.sessions[as.threadID] != as || !as.idleLocked() {
		return false
	}
	delete(e.sessions, as.threadID)
	return true
}

// keepRights keeps what the user allowed for a session that is about to end,
// for the one that resumes it.
func (e *Engine) keepRights(as *activeSession) {
	r, ok := as.session.(provider.Rester)
	if !ok {
		return
	}
	rest := r.Rest()
	if rest.Why != "" || (len(rest.Rights.Allowed) == 0 && rest.Rights.Mode == "") {
		return
	}
	as.mu.Lock()
	kept := restedSession{providerID: as.providerID, sessionID: strings.TrimSpace(as.providerSessionID), permissionMode: as.permissionMode, rights: rest.Rights}
	as.mu.Unlock()
	e.restedMu.Lock()
	e.rested[as.threadID] = kept
	e.restedMu.Unlock()
}

// takeRights hands out, once, what the user allowed for the session resume if
// it was ended here and goes on in the same permission mode. Another mode is
// another agreement.
func (e *Engine) takeRights(threadID, providerID, resume string, mode protocol.PermissionMode) provider.SessionRights {
	e.restedMu.Lock()
	defer e.restedMu.Unlock()
	kept, ok := e.rested[threadID]
	delete(e.rested, threadID)
	if !ok || resume == "" || kept.providerID != providerID || kept.sessionID != strings.TrimSpace(resume) || kept.permissionMode != mode {
		return provider.SessionRights{}
	}
	return kept.rights
}

// threadAtRest reports whether the thread waits for nothing, will do nothing
// by itself soon, and can go on with this very conversation later.
func (e *Engine) threadAtRest(ctx context.Context, as *activeSession) bool {
	// First, as one that ends meanwhile may leave a message, which is seen below.
	if e.hasWorkers(ctx, as.threadID, 0) {
		return false
	}
	t, err := e.store.GetThread(ctx, as.threadID)
	if err != nil || atWork(t) {
		return false
	}
	pending, err := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: t.ID, Status: protocol.RequestStatusPending})
	if err != nil || len(pending) > 0 {
		return false
	}
	queued, err := e.store.ListQueuedMessages(ctx, t.ID)
	if err != nil || len(queued) > 0 {
		return false
	}
	e.compactMu.Lock()
	compacting := e.activeCompactions[t.ID] != nil
	e.compactMu.Unlock()
	adapter, err := e.registry.Get(as.providerID)
	if compacting || err != nil || !adapter.Capabilities().ResumeSession {
		return false
	}
	as.mu.Lock()
	id, replaces, isolated := strings.TrimSpace(as.providerSessionID), as.replaces, as.isolatedWorktree
	as.mu.Unlock()
	return !isolated && replaces == "" && id != "" && id == e.latestProviderSessionID(ctx, t.ID, as.providerID)
}

func atWork(t protocol.Thread) bool {
	return t.Status == protocol.ThreadStatusWorking || t.Status == protocol.ThreadStatusWaiting || t.ActiveRunID != ""
}

// hasWorkers reports whether a subagent, side thread or crew thread of the
// thread is at work, or one of theirs.
func (e *Engine) hasWorkers(ctx context.Context, threadID string, depth int) bool {
	if depth > protocol.MaxSubagentDepth {
		return false
	}
	below, err := e.store.ListThreadChildren(ctx, threadID)
	if err != nil {
		return true
	}
	crew, err := e.store.ListThreads(ctx, protocol.ThreadListParams{CaptainID: threadID, IncludeSubagent: true})
	if err != nil {
		return true
	}
	for _, t := range append(below, crew.Threads...) {
		if t.ID != threadID && !t.Archived && (atWork(t) || e.hasWorkers(ctx, t.ID, depth+1)) {
			return true
		}
	}
	return false
}
