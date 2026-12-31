package orchestrator

import (
	"context"
	"encoding/json"
	"strings"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

// showAnswer shows the answer to a card that a tool call of the running turn has
// collected. One that goes to the agent as a message is read there.
func (e *Engine) showAnswer(ctx context.Context, req protocol.RuntimeRequest) {
	answer := protocol.RuntimeRequestResolution{Decision: "dismiss"}
	if req.Resolution != nil {
		answer = *req.Resolution
	}
	if as := e.liveSession(req.ThreadID); as != nil {
		e.questionAnswered(ctx, as, req, answer)
	}
}

// questionAnswered shows the questions of req in the chat with the user's
// answers: in place of the call that asked them, or as an item of their own if
// that call did something else too, or isn't known.
func (e *Engine) questionAnswered(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, answer protocol.RuntimeRequestResolution) {
	if req.Kind != protocol.RequestKindClarify || answer.Note == questionNotStored {
		return
	}
	asked := req.Asked(answer)
	if vals := e.redactValues(req.ThreadID); len(vals) > 0 {
		asked.Note = secrets.Redact(asked.Note, vals)
		for i := range asked.Asked {
			q := &asked.Asked[i]
			q.Question = secrets.Redact(q.Question, vals)
			for j := range q.Answers {
				q.Answers[j] = secrets.Redact(q.Answers[j], vals)
			}
		}
	}
	meta, _ := json.Marshal(asked)
	now := e.nowFn()
	as.mu.Lock()
	var item *protocol.TurnItem
	if strings.EqualFold(req.ToolName, protocol.ToolAskUser) && req.ToolCallID != "" {
		for _, it := range as.openItems {
			if it.ToolCallID == req.ToolCallID {
				item = it
			}
		}
	}
	if item == nil {
		// It has its place in time, like a crew's report: what the agent writes
		// next starts a message below it.
		as.splitBeforeOutput, as.interleavedAt = true, now
		as.itemOrdinal++
		item = &protocol.TurnItem{
			ID: protocol.AnswerItemID(req.ID), ThreadID: as.threadID, RunID: as.activeRunID, Ordinal: as.itemOrdinal,
			Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: req.ToolName, Title: req.Title, CreatedAt: now,
		}
	}
	item.Meta, item.UpdatedAt = meta, now
	shown := *item
	_, _ = e.store.UpsertTurnItem(ctx, shown) // With the lock, so that no older state overwrites a newer one.
	as.mu.Unlock()
	e.publishToolActivity(ctx, shown.RunID, shown, now)
}
