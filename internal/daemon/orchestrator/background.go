package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// An agent can start work in the background, such as a helper agent or a test
// suite, and end its turn until that work wakes it. Its run is held open
// meanwhile and the thread is in ThreadStatusBackground: it takes messages as
// an idle one does, but nobody is told that it is done.

// backgroundWorkLimit is how long work in the background may hold a run open,
// from the start of that work. What runs longer may never end.
const backgroundWorkLimit = 2 * time.Hour

// stopWaitLimit is how long a stop waits for a run that is just being held.
const stopWaitLimit = 5 * time.Second

const agentGone = "the agent's process ended while its background work was running"

// waitingRun is a run whose turn has ended while work of it still runs.
type waitingRun struct {
	runID           string
	thread          protocol.Thread
	stopEpoch       uint64
	managedSubagent bool
	since           time.Time
	timer           *time.Timer
	ending          bool // Taken to store its end, under as.mu.
	timed           int    // How often timer was set. An older one says nothing.
	dequeued        func() // Set if someone waits until the queue has been looked at.
}

// mayHold reports whether a run may wait for w: not for a server, nor for what
// was left running by a stop.
func (as *activeSession) mayHold(w provider.BackgroundWork) bool {
	return !w.Endless && w.Started.After(as.stoppedAt)
}

// workLeftLocked is how much longer the session's background work can hold a
// run open; 0 if none does.
func (e *Engine) workLeftLocked(as *activeSession) time.Duration {
	var left time.Duration
	for _, w := range as.work {
		if as.mayHold(w) {
			left = max(left, time.Until(w.Started.Add(e.workLimit)))
		}
	}
	return left
}

// backgroundWorkChanged takes note of what runs in the background now.
func (e *Engine) backgroundWorkChanged(as *activeSession, work []provider.BackgroundWork) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if slices.ContainsFunc(as.work, func(w provider.BackgroundWork) bool { return as.mayHold(w) && !slices.Contains(work, w) }) {
		as.wakeBy = time.Now().Add(e.followUpWindow)
	}
	as.work = work
	if as.waiting != nil {
		e.timeWaitLocked(as, as.waiting)
	}
}

// holdRun keeps w open until its work is over and the agent has gone on.
func (e *Engine) holdRun(as *activeSession, w *waitingRun) {
	as.mu.Lock()
	switch {
	case as.stoppedAt.After(w.since):
		as.mu.Unlock()
		e.endWait(as, w, protocol.RunStatusInterrupted, "", false)
		return
	case as.closed:
		as.mu.Unlock()
		e.endWait(as, w, protocol.RunStatusFailed, agentGone, true)
		return
	case as.activeRunID != "":
		as.mu.Unlock()
		e.endWait(as, w, protocol.RunStatusCompleted, "", false)
		return
	}
	dequeued := w.dequeued
	w.dequeued = nil // It is ours, whoever ends the wait from now on.
	w.ending = false
	as.waiting = w
	e.timeWaitLocked(as, w)
	as.mu.Unlock()
	e.syncKeepAwake()
	// What was queued during the turn doesn't wait for the work.
	e.drainNextQueued(as.threadID, w.thread.ProjectID, "", w.stopEpoch, w.managedSubagent, func(bool) {
		if dequeued != nil {
			dequeued()
		}
	})
}

// timeWaitLocked ends the wait when the work has reached its limit or, once
// it is over, when the agent doesn't go on by itself.
func (e *Engine) timeWaitLocked(as *activeSession, w *waitingRun) {
	if w.timer != nil {
		w.timer.Stop()
	}
	w.timed++
	timed, wait := w.timed, e.workLeftLocked(as)
	if wait <= 0 {
		wait = time.Until(as.wakeBy)
	}
	w.timer = time.AfterFunc(wait, func() {
		defer e.awaitChat(as.threadID)()
		as.mu.Lock()
		if as.waiting != w || w.timed != timed {
			as.mu.Unlock()
			return
		}
		if e.workLeftLocked(as) > 0 {
			e.timeWaitLocked(as, w)
			as.mu.Unlock()
			return
		}
		takeWaitLocked(as)
		as.mu.Unlock()
		e.endWait(as, w, protocol.RunStatusCompleted, "", true)
	})
}

// takeWaitLocked takes the held run off the session, also from a turn that
// the agent has begun but said nothing in. The caller ends the run.
func takeWaitLocked(as *activeSession) *waitingRun {
	if fu := as.followUp; fu != nil && fu.wait != nil {
		return takeFollowUpLocked(as).wait
	}
	w := as.waiting
	as.waiting = nil
	if w != nil {
		w.ending = true
		if w.timer != nil {
			w.timer.Stop()
		}
	}
	return w
}

// followWaitLocked has the turn fu, which the agent began by itself, go on
// with the held run.
func (e *Engine) followWaitLocked(as *activeSession, fu *followUpTurn) {
	w := takeWaitLocked(as)
	if w == nil {
		return
	}
	fu.runID = w.runID
	e.waitBehind(as, fu, w)
}

// waitBehind has w wait for the turn fu: it goes on with w's run or, if it
// doesn't come, leaves w to wait for the work.
func (e *Engine) waitBehind(as *activeSession, fu *followUpTurn, w *waitingRun) {
	fu.wait = w
	w.ending = false
	fu.finish = func(outcome, errMsg string, drain bool) { // It ended without output.
		as.mu.Lock()
		more := as.stoppedAt.After(w.since) || time.Now().Before(as.wakeBy) || e.workLeftLocked(as) > 0
		if dequeued := fu.dequeued; dequeued != nil {
			w.dequeued = func() { close(dequeued) }
		}
		as.mu.Unlock()
		switch outcome {
		case "error":
			e.endWait(as, w, protocol.RunStatusFailed, errMsg, drain)
			return
		case "interrupted":
			e.endWait(as, w, protocol.RunStatusInterrupted, "", drain)
			return
		}
		if drain && more {
			e.holdRun(as, w)
			return
		}
		e.endWait(as, w, protocol.RunStatusCompleted, "", drain)
	}
}

// carryWait ends the held run of a thread that begins another one. That one's
// end is the thread's.
func (e *Engine) carryWait(as *activeSession) {
	if as == nil {
		return
	}
	as.mu.Lock()
	var w *waitingRun
	if as.waiting != nil {
		w = takeWaitLocked(as)
	}
	as.mu.Unlock()
	if w != nil {
		e.endWait(as, w, protocol.RunStatusCompleted, "", false)
	}
}

// StopBackground never interrupts the turn or ends a wait. If the task
// already ended, its stop is a no-op, even if the agent reused its ID.
func (e *Engine) StopBackground(ctx context.Context, p protocol.ThreadStopBackgroundParams) error {
	leave, refused := e.AdmitChat(ctx, p.ThreadID)
	if refused != nil {
		return refused
	}
	defer leave()
	if strings.TrimSpace(p.ThreadID) == "" || strings.TrimSpace(p.StopID) == "" {
		return fmt.Errorf("%w: threadId and stopId are required", store.ErrInvalidInput)
	}
	return e.stopBackground(ctx, p.ThreadID, p.StopID)
}

// An empty stopID here is the group's Stop. An interrupt alone can leave
// background shell commands running. Never hold as.mu across agent I/O.
func (e *Engine) stopBackground(ctx context.Context, threadID, stopID string) error {
	as := e.liveSession(threadID)
	if as == nil {
		return nil
	}
	as.mu.Lock()
	stopper, ok := as.session.(provider.BackgroundStopper)
	work := as.work
	as.mu.Unlock()
	if !ok {
		if stopID != "" {
			return errors.New("this agent cannot stop individual background tasks")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if group, ok := stopper.(provider.BackgroundGroupStopper); ok && stopID == "" && len(work) > 0 {
		return group.StopAllBackground(ctx)
	}
	var err error
	for _, w := range work {
		if w.StopID != "" && (stopID == "" || w.StopID == stopID) {
			err = errors.Join(err, stopper.StopBackground(ctx, w.StopID))
		}
	}
	return err
}

// A wait accepts new input until someone takes it to end the run. The
// first write can block before untilStored knows that it needs to retry.
func (as *activeSession) endingWaitLocked() bool {
	return as.held != nil && as.held.ending
}

func (e *Engine) endingWait(threadID string) bool {
	as := e.session(threadID)
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.endingWaitLocked()
}

// stopWait takes the wait or follow-up before Stop reaches the provider.
// The caller runs the returned function after releasing the thread lock.
func (e *Engine) stopWait(as *activeSession) func(context.Context) {
	if as == nil {
		return nil
	}
	as.mu.Lock()
	as.stoppedAt = time.Now()
	as.stoppedRunID = as.activeRunID
	w, held := takeWaitLocked(as), as.held
	fu := takeFollowUpLocked(as)
	as.mu.Unlock()
	if w == nil && (fu == nil || fu.finish == nil) {
		if held == nil {
			return nil
		}
		return func(context.Context) { as.awaitRelease(held) }
	}

	// Give a healthy store time to finish before Stop returns. A blocked
	// first write and any retries continue independently of the request.
	e.unstoredEnds.Store(as.threadID, nil)
	return func(ctx context.Context) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer e.unstoredEnds.Delete(as.threadID)
			if w != nil {
				e.endWait(as, w, protocol.RunStatusInterrupted, "", false)
			} else if fu.started {
				fu.finish("interrupted", "", false)
			} else {
				fu.finish("settled", "", false)
			}
		}()
		select {
		case <-done:
		case <-ctx.Done():
		case <-time.After(storeRetry):
		}
	}
}

// awaitRelease waits until the store no longer has w, if any, as waiting. The
// limit is for a store that hangs.
func (as *activeSession) awaitRelease(w *waitingRun) {
	if w == nil {
		return
	}
	limit := time.NewTimer(stopWaitLimit)
	defer limit.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for as.isHeld(w) {
		select {
		case <-tick.C:
		case <-limit.C:
			return
		}
	}
}

func (as *activeSession) isHeld(w *waitingRun) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.held == w
}

// release lets go of w once the store no longer has it as waiting.
func (as *activeSession) release(w *waitingRun) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.held == w {
		as.held = nil
	}
}

// endWait ends a held run and, with drain, sends what is queued. If another run
// has the thread by now, that one reports for both. It is told so before the
// look at the thread: should they meet, the Captain gets two reports, not none.
func (e *Engine) endWait(as *activeSession, w *waitingRun, status protocol.RunStatus, errMsg string, drain bool) {
	giveUp := func() {
		as.release(w)
		if w.dequeued != nil {
			w.dequeued()
		}
	}
	if e.closed.Load() { // The next start aborts the run.
		giveUp()
		return
	}
	ctx, now := context.Background(), e.nowFn()
	if status == protocol.RunStatusCompleted {
		e.carryRun(as.threadID, w.runID)
		if th, err := e.store.GetThread(ctx, as.threadID); err == nil && th.ActiveRunID != "" && th.ActiveRunID != w.runID {
			drain = false
		} else {
			e.dropCarried(as.threadID, w.runID)
		}
	}
	if status == protocol.RunStatusFailed {
		e.noteRunLimit(ctx, as, w.runID, errMsg)
	}
	pending, _ := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: as.threadID, Status: protocol.RequestStatusPending})
	update := store.RunUpdate{ID: w.runID, Status: status, Error: errMsg, CompletedAt: &now}
	if len(pending) > 0 {
		update.ThreadStatus, update.NeedsAttention = protocol.ThreadStatusWaiting, true
	}
	hint := protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate, EntityID: as.threadID, Timestamp: now,
		Scopes: protocol.HintScopes{ProjectID: w.thread.ProjectID, ThreadID: as.threadID, RunID: w.runID}}
	if !e.commitEnd(ctx, as, update, hint) {
		giveUp()
		return
	}
	as.release(w)
	e.syncKeepAwake()
	e.finishSettledRun(ctx, as, w.thread, w.runID, status, errMsg, len(pending) > 0, drain, w.stopEpoch, w.managedSubagent, w.dequeued)
}

// carryRun leaves it to the thread's next run to report what runID said.
func (e *Engine) carryRun(threadID, runID string) {
	e.carriedMu.Lock()
	defer e.carriedMu.Unlock()
	if e.carriedRuns == nil {
		e.carriedRuns = make(map[string][]string)
	}
	e.carriedRuns[threadID] = append(e.carriedRuns[threadID], runID)
}

func (e *Engine) dropCarried(threadID string, runIDs ...string) {
	e.carriedMu.Lock()
	defer e.carriedMu.Unlock()
	if left := slices.DeleteFunc(e.carriedRuns[threadID], func(id string) bool { return slices.Contains(runIDs, id) }); len(left) > 0 {
		e.carriedRuns[threadID] = left
	} else {
		delete(e.carriedRuns, threadID)
	}
}

// carriedBy are the runs that the thread's next report is about as well.
func (e *Engine) carriedBy(threadID string) []string {
	e.carriedMu.Lock()
	defer e.carriedMu.Unlock()
	return slices.Clone(e.carriedRuns[threadID])
}

// RestingStatus is the status of a thread that has no turn and needs nobody.
func (e *Engine) RestingStatus(threadID string) protocol.ThreadStatus {
	if as := e.session(threadID); as != nil {
		as.mu.Lock()
		defer as.mu.Unlock()
		if as.waiting != nil || as.followUp != nil && as.followUp.wait != nil {
			return protocol.ThreadStatusBackground
		}
	}
	return protocol.ThreadStatusIdle
}

func (e *Engine) session(threadID string) *activeSession {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	return e.sessions[threadID]
}

// stillRunning names what the thread's agent has left running, for a report.
func (e *Engine) stillRunning(threadID string) string {
	as := e.session(threadID)
	if as == nil {
		return ""
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	var names []string
	for _, w := range as.work {
		names = append(names, truncateRunes(oneLine(firstNonEmpty(w.Name, "a command")), 80))
	}
	if len(names) == 0 {
		return ""
	}
	return truncateRunes("Still running in the background: "+strings.Join(names, ", "), 240)
}
