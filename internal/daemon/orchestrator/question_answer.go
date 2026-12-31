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
	if as := e.liveSession(req.ThreadID); as != nil && req.Resolution != nil {
		e.questionAnswered(ctx, as, req, *req.Resolution)
	}
}

// questionAnswered shows the questions of req in the chat with the user's
// answers: in place of the call that asked them, or as an item of their own if
// that call did something else too, or isn't known.
func (e *Engine) questionAnswered(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, answer protocol.RuntimeRequestResolution) {
	if req.Kind != protocol.RequestKindClarify || answer.Decision == "deny" { // Nova's own no, see refuseAgentRequest.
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
		// What the agent writes next comes after it, as after a call.
		as.streamingBlock = ""
		as.splitBeforeOutput, as.interleavedAt = true, now
		as.activeMsgItems++
		as.toolSinceText = true
		as.itemOrdinal++
		item = &protocol.TurnItem{
			ID: "answer_" + req.ID, ThreadID: as.threadID, RunID: as.activeRunID, MessageID: as.activeMessageID, Ordinal: as.itemOrdinal,
			Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: req.ToolName, Title: req.Title, CreatedAt: now,
		}
	}
	item.Meta, item.UpdatedAt = meta, now
	shown := *item
	as.mu.Unlock()
	_, _ = e.store.UpsertTurnItem(ctx, shown)
	e.publishToolActivity(ctx, shown.RunID, shown, now)
}
