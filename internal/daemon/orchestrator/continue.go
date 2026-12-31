package orchestrator

import (
	"context"
	"log"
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
	tried := make(map[string]bool)
	for {
		runs, err := e.store.RunsToContinue(ctx, "")
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("orchestrator: read the runs that a restart cut off: %v", err)
			}
			return
		}
		room := continuedAtOnce
		if prefs, err := e.store.GetPreferences(ctx); err == nil && prefs.MaxConcurrentAgents > 0 {
			room = min(room, prefs.MaxConcurrentAgents-e.ActiveRunCount())
		}
		left := false
		for _, run := range runs {
			if tried[run.ID] {
				continue
			}
			if room <= 0 {
				left = true
				break
			}
			tried[run.ID] = true
			room--
			if err := e.continueRun(ctx, run); err != nil {
				log.Printf("orchestrator: continue thread %s: %v", run.ThreadID, err) // It offers Continue.
			}
		}
		if !left {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(continuePause):
		}
	}
}

func (e *Engine) continueRun(ctx context.Context, run protocol.Run) error {
	defer e.threadLocks.Lock(run.ThreadID)()
	still, err := e.store.RunsToContinue(ctx, run.ThreadID)
	if err != nil || len(still) != 1 || still[0].ID != run.ID || e.closed.Load() {
		return err // The user was faster.
	}
	_, err = e.sendMessageWithExistingUserLocked(ctx, protocol.ContinueID(run.ID), protocol.MessageSendParams{
		ThreadID: run.ThreadID, Text: protocol.ContinuePrompt, StartedBy: run.StartedBy, Continues: run.ID,
	}, nil)
	return err
}
