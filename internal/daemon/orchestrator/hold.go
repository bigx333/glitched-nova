package orchestrator

import (
	"context"
	"errors"
	"time"
)

// HoldTurns pauses provider output as well as dispatch. Flush what the app
// has already seen before the store stops writes. TryLock lets us back out
// if a provider is stuck and doesn't block a turn waiting on its own events.
func (e *Engine) HoldTurns(ctx context.Context) (func(), error) {
	for !e.turns.TryLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	e.sessionsMu.Lock()
	active := make([]*activeSession, 0, len(e.sessions))
	for _, as := range e.sessions {
		active = append(active, as)
	}
	e.sessionsMu.Unlock()
	for _, as := range active {
		e.flushStreamedText(ctx, as, 0)
	}
	e.unstoredMu.Lock()
	pending := len(e.unstored) != 0
	e.unstoredMu.Unlock()
	if pending {
		e.turns.Unlock()
		return nil, errors.New("a reply has not been saved yet")
	}
	return e.turns.Unlock, nil
}
