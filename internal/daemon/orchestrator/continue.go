package orchestrator

import (
	"context"
	"log"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// So many of the runs that a restart cut off go on at once, and then, after a
// pause, the next.
const continuedAtOnce = 3

// continuePause is a variable for tests.
var continuePause = 10 * time.Second

// continueCutOff has each run that the restart cut off go on by itself, once: if that
// one is cut off too, its thread waits for the user. A few start at a time, and none
// while as many agents work as the user allows. Threads on other machines are left
// to the daemon there, so none is woken.
func (e *Engine) continueCutOff(ctx context.Context) {
	for ; ; e.wait(ctx, continuePause) {
		runs, err := e.store.RunsToContinue(ctx)
		if len(runs) == 0 || err != nil || ctx.Err() != nil {
			if err != nil && ctx.Err() == nil {
				log.Printf("orchestrator: read the runs that a restart cut off: %v", err)
			}
			return
		}
		for _, run := range runs[:min(len(runs), continuedAtOnce)] {
			if !e.roomForRun(ctx) {
				break
			}
			if err := e.continueRun(ctx, run); err != nil && ctx.Err() == nil {
				log.Printf("orchestrator: continue thread %s: %v", run.ThreadID, err)
				_ = e.store.LeaveCutOff(ctx, run.ID)
				e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, run.ThreadID, protocol.HintScopes{ThreadID: run.ThreadID})
			}
		}
	}
}

// roomForRun reports whether fewer agents work, or are about to, than the user allows.
func (e *Engine) roomForRun(ctx context.Context) bool {
	prefs, err := e.store.GetPreferences(ctx)
	if err != nil || prefs.MaxConcurrentAgents <= 0 {
		return err == nil
	}
	busy, err := e.store.ThreadsWithRuns(ctx)
	return err == nil && len(busy) < prefs.MaxConcurrentAgents
}

func (e *Engine) wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (e *Engine) continueRun(ctx context.Context, run protocol.Run) error {
	defer e.threadLocks.Lock(run.ThreadID)()
	runs, err := e.store.RunsToContinue(ctx)
	if err != nil || e.closed.Load() || !slices.ContainsFunc(runs, func(r protocol.Run) bool { return r.ID == run.ID }) {
		return err // The user was faster.
	}
	_, err = e.sendMessageWithExistingUserLocked(ctx, protocol.ContinueID(run.ID), protocol.MessageSendParams{
		ThreadID: run.ThreadID, Text: protocol.ContinuePrompt, StartedBy: run.StartedBy, Continues: run.ID,
	}, nil)
	return err
}
