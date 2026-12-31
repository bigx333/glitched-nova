package orchestrator

import (
	"context"
	"log"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// compactionNote is the message about a compaction that runs within a turn.
type compactionNote struct{ messageID, runID string }

// takeCompactionLocked is for whoever ends the turn of as or the compaction in it.
// Whoever ends the turn has to drop the note.
func (as *activeSession) takeCompactionLocked() compactionNote {
	note := as.compaction
	as.compaction = compactionNote{}
	return note
}

// noteTurnCompacts puts a message into the chat where the agent has begun to
// compact its conversation by itself. What it writes afterwards goes below.
func (e *Engine) noteTurnCompacts(ctx context.Context, as *activeSession) {
	e.openFollowUpTurn(ctx, as) // The agent may compact before it answers.
	as.mu.Lock()
	runID, open := as.activeRunID, as.compaction
	as.mu.Unlock()
	if runID == "" || open.runID == runID {
		return
	}
	if msg, ok := e.insertCompactionNote(ctx, as, runID, "streaming", ""); ok {
		note := compactionNote{messageID: msg.ID, runID: runID}
		as.mu.Lock()
		ended := as.activeRunID != runID
		if !ended {
			as.compaction = note
		}
		as.mu.Unlock()
		if ended { // Somebody has stopped the turn meanwhile.
			e.dropCompactionNote(ctx, as.threadID, note)
		}
	}
}

// noteTurnCompacted says how that went.
func (e *Engine) noteTurnCompacted(ctx context.Context, as *activeSession, how *provider.CompactedEvent) {
	if how == nil {
		return
	}
	e.openFollowUpTurn(ctx, as)
	as.mu.Lock()
	runID, open := as.activeRunID, as.takeCompactionLocked()
	as.mu.Unlock()
	if runID == "" {
		return
	}
	text := protocol.CompactionText(how.Before, how.After, how.Error != "", how.Error)
	if open.runID != runID { // Its beginning wasn't told.
		e.insertCompactionNote(ctx, as, runID, "complete", text)
		return
	}
	_, err := e.store.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE messages SET status = 'complete', text = ?, updated_at = ? WHERE id = ?`,
		Args: []any{text, e.nowFn().UnixNano(), open.messageID},
	}})
	if err != nil {
		log.Printf("orchestrator: the end of a compaction was not saved on thread %s: %v", as.threadID, err)
		return
	}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, open.messageID, protocol.HintScopes{ThreadID: as.threadID, RunID: runID})
}

func (e *Engine) insertCompactionNote(ctx context.Context, as *activeSession, runID, status, text string) (protocol.Message, bool) {
	at := e.nowFn() // As for the messages around it, not when the agent said so.
	msg, err := e.store.CreateMessage(ctx, protocol.Message{
		ThreadID:  as.threadID,
		RunID:     runID,
		Role:      protocol.RoleSystem,
		Status:    status,
		Text:      text,
		Parts:     []protocol.ContentPart{{Type: protocol.PartCompact}},
		CreatedAt: at,
	})
	if err != nil {
		log.Printf("orchestrator: a compaction was not noted on thread %s: %v", as.threadID, err)
		return msg, false
	}
	e.markItemInterleaved(as.threadID, runID, at)
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, protocol.HintScopes{ThreadID: as.threadID, RunID: runID})
	return msg, true
}

// dropCompactionNote hides the message about a compaction that was still going on
// as its turn ended, as a restart does. A chat that is open keeps a message that
// is only deleted, as long as it streams.
func (e *Engine) dropCompactionNote(ctx context.Context, threadID string, note compactionNote) {
	if note.messageID == "" {
		return
	}
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE messages SET status = 'aborted', updated_at = ? WHERE id = ?`,
		Args: []any{e.nowFn().UnixNano(), note.messageID},
	}}); err == nil {
		e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, note.messageID, protocol.HintScopes{ThreadID: threadID, RunID: note.runID})
	}
}
