package orchestrator

import (
	"context"
	"log/slog"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// maxRunAnswer is how much of an answer is kept for its notification, in bytes.
const maxRunAnswer = 600

// answerFrom is the start of what text has from at on.
func answerFrom(text string, at int) string {
	said := strings.TrimSpace(text[min(at, len(text)):])
	return strings.ToValidUTF8(said[:min(len(said), maxRunAnswer)], "")
}

type starterKey struct{}

// startedFor has a message that goes to an agent again count as whose it was.
func startedFor(ctx context.Context, by protocol.RunStarter) context.Context {
	return context.WithValue(ctx, starterKey{}, by)
}

// starterOf tells whose words go to an agent without a user message of their
// own: a notification, or else a message that is delivered again.
func starterOf(ctx context.Context, notification bool) protocol.RunStarter {
	if by, _ := ctx.Value(starterKey{}).(protocol.RunStarter); notification || by == protocol.RunByItself {
		return protocol.RunByItself
	}
	return protocol.RunByUser
}

// steersByLocked tells whose a run is that answers these steers.
func (as *activeSession) steersByLocked(ids ...string) protocol.RunStarter {
	for _, id := range ids {
		if !as.automaticSteers[id] {
			return protocol.RunByUser
		}
	}
	return protocol.RunByItself
}

func (as *activeSession) steersBy(ids ...string) protocol.RunStarter {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.steersByLocked(ids...)
}

// joinRun is joins for a run that began without the user's message.
func (e *Engine) joinRun(ctx context.Context, by protocol.RunStarter, runID string) {
	if by != protocol.RunByUser || runID == "" {
		return
	}
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{joins(by, runID)}); err != nil {
		slog.Error("who a run is for", "run", runID, "err", err)
	}
}

// runEnd describes the end of a run, with what the store knows of it.
func (e *Engine) runEnd(ctx context.Context, runID string, status protocol.RunStatus, errMsg string, usage *protocol.TokenUsage) *protocol.RunEndDelta {
	end := &protocol.RunEndDelta{RunID: runID, Status: status, Error: errMsg, Usage: usage}
	if run, err := e.store.GetRun(ctx, runID); err == nil {
		end.StartedBy, end.Answer = run.StartedBy, run.Answer
		if usage == nil {
			end.Usage = run.Usage
		}
	}
	return end
}
