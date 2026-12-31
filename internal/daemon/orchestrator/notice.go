package orchestrator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// notice tells the user something about the agent of as, once in a thread: its
// process ends and starts again without the user knowing. See protocol.PartNotice.
func (e *Engine) notice(ctx context.Context, as *activeSession, text string) {
	if text == "" {
		return
	}
	sum := sha256.Sum256([]byte(as.threadID + "\n" + text))
	id := fmt.Sprintf("msg_notice_%x", sum[:12])
	if _, err := e.store.GetMessage(ctx, id); !errors.Is(err, store.ErrNotFound) {
		return
	}
	as.mu.Lock()
	runID := as.activeRunID
	as.mu.Unlock()
	at := e.nowFn()
	msg, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:        id,
		ThreadID:  as.threadID,
		RunID:     runID,
		Role:      protocol.RoleSystem,
		Status:    "complete",
		Text:      text,
		Parts:     []protocol.ContentPart{{Type: protocol.PartNotice}},
		CreatedAt: at,
	})
	if err != nil {
		log.Printf("orchestrator: a notice was not saved on thread %s: %v", as.threadID, err)
		return
	}
	e.markItemInterleaved(as.threadID, runID, at)
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, protocol.HintScopes{ThreadID: as.threadID, RunID: runID})
}
