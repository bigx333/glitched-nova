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
// to the daemon there, so none is woken, and one that was cut off long ago to the user.
func (e *Engine) continueCutOff(ctx context.Context) {
	var before []protocol.Run
	for ; ; e.wait(ctx, continuePause) {
		runs, err := e.store.RunsToContinue(ctx)
		for _, was := range before { // Apps showed that it goes on soon.
			if err == nil && !slices.ContainsFunc(runs, func(r protocol.Run) bool { return r.ID == was.ID }) {
				e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, was.ThreadID, protocol.HintScopes{ThreadID: was.ThreadID})
			}
		}
		before = runs
		if len(runs) == 0 || err != nil || ctx.Err() != nil {
			if err != nil && ctx.Err() == nil {
				log.Printf("orchestrator: read the runs that a restart cut off: %v", err)
			}
			return
		}
		for _, run := range runs[:min(len(runs), continuedAtOnce)] {
			if may, err := e.store.MayContinue(ctx, run.ID); err != nil || !may {
				continue
			}
			_, err := e.SendMessage(ctx, protocol.ContinueID(run.ID), protocol.MessageSendParams{
				ThreadID: run.ThreadID, Text: protocol.ContinuePrompt, StartedBy: run.StartedBy, Continues: run.ID,
			})
			if err == nil {
				continue
			}
			if may, still := e.store.MayContinue(ctx, run.ID); still != nil || !may {
				continue // Something else came first.
			}
			log.Printf("orchestrator: continue thread %s: %v", run.ThreadID, err)
			_ = e.store.LeaveCutOff(ctx, run.ID)
			e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, run.ThreadID, protocol.HintScopes{ThreadID: run.ThreadID})
		}
	}
}

func (e *Engine) wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
