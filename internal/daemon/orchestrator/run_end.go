package orchestrator

import (
	"context"
	"strings"

	"glitched-nova/internal/protocol"
)

// maxRunAnswer is how much of an answer is kept for its notification, in bytes.
const maxRunAnswer = 600

// answerFrom is the start of what text has from at on.
func answerFrom(text string, at int) string {
	said := strings.TrimSpace(text[min(at, len(text)):])
	return strings.ToValidUTF8(said[:min(len(said), maxRunAnswer)], "")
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
