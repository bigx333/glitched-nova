package orchestrator

import (
	"context"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// What an agent waits for is known only while its process runs, so the store
// doesn't have it. The server adds it to each thread that it answers with.

// AddLiveFacts says of a thread of this machine what its agent waits for.
func (e *Engine) AddLiveFacts(th *protocol.Thread) {
	th.Retry, th.Background = nil, nil
	e.sessionsMu.Lock()
	th.WaitsForUpdate = e.waitUpdate[th.ID] > 0
	e.sessionsMu.Unlock()
	as := e.session(th.ID)
	if as == nil {
		return
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	th.Retry = as.retry
	_, canStop := as.session.(provider.BackgroundStopper)
	for _, w := range as.work {
		// A stop ends the wait. Keep live controls until the agent
		// confirms the end, including for work that never held a run.
		if !as.mayHold(w) && (!canStop || w.StopID == "") {
			continue
		}
		task := protocol.BackgroundTask{Name: w.Name, StartedAt: w.Started}
		if canStop {
			task.StopID = w.StopID
		}
		th.Background = append(th.Background, task)
	}
}

// liveFactsChanged has the apps read the thread again.
func (e *Engine) liveFactsChanged(ctx context.Context, threadID string) {
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, threadID, protocol.HintScopes{ThreadID: threadID})
}

// noteRetry notes that the provider is asked again or, with nil, that it has
// answered.
func (e *Engine) noteRetry(ctx context.Context, as *activeSession, r *protocol.ProviderRetry) {
	as.mu.Lock()
	changed := (r != nil || as.retry != nil) && (r == nil || as.activeRunID != "")
	if changed {
		as.retry = r
	}
	as.mu.Unlock()
	if changed {
		e.liveFactsChanged(ctx, as.threadID)
	}
}
