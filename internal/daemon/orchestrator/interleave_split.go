package orchestrator

import (
	"context"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

// markItemInterleaved records that a non-agent timeline item (a crew
// notification card) landed on threadID while runID's turn was streaming, so
// the next agent output starts a new assistant message below it. runID is the
// item's run; an item stamped with a run other than the active one is ignored.
func (e *Engine) markItemInterleaved(threadID, runID string, itemAt time.Time) {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.activeRunID == "" || (runID != "" && runID != as.activeRunID) {
		return
	}
	as.splitBeforeOutput = true
	if itemAt.After(as.interleavedAt) {
		as.interleavedAt = itemAt
	}
}

// splitAfterInterleavedItem runs before agent output is recorded. When an item
// was interleaved since the active assistant message started, it completes
// that message and streams the rest of the run into a new one created after
// the item. A message nothing has streamed into yet is moved below the item
// instead. Output with no interleaved item keeps streaming into one message.
// Callers skip it for empty deltas, which would leave an empty message.
func (e *Engine) splitAfterInterleavedItem(ctx context.Context, as *activeSession, redactVals map[string]string) {
	as.mu.Lock()
	if !as.splitBeforeOutput {
		as.mu.Unlock()
		return
	}
	as.splitBeforeOutput = false
	interleavedAt := as.interleavedAt
	as.interleavedAt = time.Time{}
	runID, oldMsgID := as.activeRunID, as.activeMessageID
	if runID == "" || oldMsgID == "" {
		as.mu.Unlock()
		return
	}
	// Held redaction tails don't count: they may start a secret, so they
	// carry into whichever message streams next.
	empty := as.assistantText.Len() == 0 && as.assistantReason.Len() == 0 && as.activeMsgItems == 0
	as.mu.Unlock()

	now := e.nowFn()
	if !interleavedAt.IsZero() && !now.After(interleavedAt) {
		now = interleavedAt.Add(time.Nanosecond)
	}
	scopes := protocol.HintScopes{ThreadID: as.threadID, RunID: runID}
	if empty {
		if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{
			SQL:  `UPDATE messages SET created_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{now.UnixNano(), now.UnixNano(), oldMsgID},
		}}); err == nil {
			e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, oldMsgID, scopes)
		}
		return
	}

	newMsg, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:        uuid.NewString(),
		ThreadID:  as.threadID,
		RunID:     runID,
		Role:      protocol.RoleAssistant,
		Status:    "streaming",
		ModelID:   as.modelID,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		return
	}

	as.mu.Lock()
	if as.activeRunID != runID || as.activeMessageID != oldMsgID {
		// The turn settled meanwhile; nothing will stream into the new message.
		as.mu.Unlock()
		_, _ = e.store.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM messages WHERE id = ?`, Args: []any{newMsg.ID}}})
		return
	}
	// textRedactHeld and reasonRedactHeld stay put: the next delta joins
	// them, so a secret straddling the split is still redacted whole.
	textSnap := as.assistantText.String()
	reasonSnap := as.assistantReason.String()
	as.activeMessageID = newMsg.ID
	as.activeMsgItems = 0
	as.assistantText.Reset()
	as.assistantReason.Reset()
	as.lastFlush = now
	as.mu.Unlock()

	if len(redactVals) > 0 {
		textSnap = secrets.Redact(textSnap, redactVals)
		reasonSnap = secrets.Redact(reasonSnap, redactVals)
	}
	e.flushAssistantMessage(ctx, as.threadID, runID, oldMsgID, "complete", textSnap, reasonSnap, as.modelID, nil)
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaTextDelta,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		Text:      &protocol.TextDelta{MessageID: oldMsgID, Done: true},
	})
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, oldMsgID, scopes)
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, newMsg.ID, scopes)
}
