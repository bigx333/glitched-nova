package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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
	asked := req.Asked(req.Shown(answer))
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

// asksNow reports whether the agent's own process waits for the answer to req.
func (e *Engine) asksNow(req protocol.RuntimeRequest) bool {
	as := e.liveSession(req.ThreadID)
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	_, ok := as.requestNames[req.ID]
	return ok
}

// hideAnswers has what the user said to the secret questions of req hidden
// wherever the agent repeats it, until the daemon ends. Like any secret, it has
// to be redact.MinLength long. The thread's lock is held.
func (e *Engine) hideAnswers(req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) {
	vals := make(map[string]string)
	if had, ok := e.secretAnswers.Load(req.ThreadID); ok {
		maps.Copy(vals, had.(map[string]string))
	}
	for _, q := range req.Questions {
		for _, v := range res.Answers[q.ID] {
			if q.Secret && !slices.ContainsFunc(q.Options, func(o protocol.ClarifyOption) bool { return o.ID == v }) {
				vals[fmt.Sprintf("hidden answer %d", len(vals)+1)] = v
			}
		}
	}
	e.secretAnswers.Store(req.ThreadID, vals)
}
