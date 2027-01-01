package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A restart can end a run before its agent has got the turn. The agent knows nothing of
// it then, so to go on means to send what the run was to send. If another turn comes
// first, that one takes it along.

// unsentStart returns the start of a run that a restart ended before its turn began,
// or nil for any other, also if the user has stopped it since.
func (e *Engine) unsentStart(ctx context.Context, run protocol.Run) (*turnStartEffectPayload, error) {
	if run.Status != protocol.RunStatusAborted || run.Error != protocol.RunErrorRestarted || run.Continues == protocol.ContinuesStopped {
		return nil, nil
	}
	raw, err := e.store.StartThatNeverBegan(ctx, run.ThreadID, run.ID)
	if err != nil || raw == nil {
		return nil, err
	}
	var start turnStartEffectPayload
	if err := json.Unmarshal(raw, &start); err != nil {
		return nil, err
	}
	return &start, nil
}

// neverSent returns what a run that is to go on was to send, with the user's message
// that shows it, if there is one. It returns nil if the agent had got it.
func (e *Engine) neverSent(ctx context.Context, threadID, runID string) (*turnStartEffectPayload, *protocol.Message, error) {
	if runID == "" {
		return nil, nil, nil
	}
	run, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) || err == nil && run.ThreadID != threadID {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	start, err := e.unsentStart(ctx, run)
	if err != nil || start == nil || start.CwdOverride != "" { // That folder was for the run only.
		return nil, nil, err
	}
	if start.UserMessageID == "" {
		return start, nil, nil
	}
	msg, err := e.store.GetMessage(ctx, start.UserMessageID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	return start, &msg, nil
}

// carryUnsent adds to a turn about to start what the runs right before it were to send,
// if a restart ended them before their agent got it.
func (e *Engine) carryUnsent(ctx context.Context, thread protocol.Thread, p *turnStartEffectPayload) {
	if p.CwdOverride != "" {
		return // Another conversation.
	}
	runs, err := e.store.ListRuns(ctx, thread.ID)
	if err != nil {
		log.Printf("orchestrator: read what thread %s has yet to send: %v", thread.ID, err)
		return
	}
	has := map[string]bool{p.InPlaceOf: true} // The runs whose content is in the turn already.
	var texts, attachments []string
	var shown []sqlite.Statement
	for i := slices.IndexFunc(runs, func(r protocol.Run) bool { return r.ID == p.RunID }) - 1; i >= 0; i-- {
		start, err := e.unsentStart(ctx, runs[i])
		if err != nil {
			log.Printf("orchestrator: read what run %s was to send: %v", runs[i].ID, err)
		}
		if start == nil {
			break
		}
		skip := has[start.RunID]
		has[start.InPlaceOf] = true
		switch {
		case skip, start.CwdOverride != "", start.Text == protocol.ContinuePrompt:
			continue
		case start.News, strings.HasPrefix(start.UserMessageID, protocol.AnswerMessageID("")):
			continue // They are still unread, or owed, and go out by themselves.
		}
		text := start.Text
		if !start.Notification {
			text = e.appendLinkedThreadContext(ctx, thread.ID, text)
		}
		texts = append(texts, "Nova restarted before you got this:\n\n"+text)
		attachments = append(slices.Clone(start.AttachmentIDs), attachments...)
		if start.UserMessageID != "" { // It is this run's now, not history.
			shown = append(shown, sqlite.Statement{SQL: `UPDATE messages SET run_id = ? WHERE id = ?`, Args: []any{p.RunID, start.UserMessageID}})
		}
		if runs[i].StartedBy == protocol.RunByUser {
			shown = append(shown, store.RunIsByUser(p.RunID))
		}
	}
	if len(texts) == 0 {
		return
	}
	if len(shown) > 0 {
		if _, err := e.store.WriteTx(ctx, shown); err != nil {
			log.Printf("orchestrator: note what run %s sends too: %v", p.RunID, err)
		}
	}
	slices.Reverse(texts)
	if p.carried != "" {
		texts = append(texts, p.carried)
	}
	p.carried = strings.Join(texts, "\n\n---\n\n")
	p.AttachmentIDs = append(attachments, p.AttachmentIDs...)
}
