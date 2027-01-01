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

// unsentStarts returns the starts of those of a thread's runs that a restart ended
// before their turns began, by run ID. What the user has stopped since isn't among them.
func (e *Engine) unsentStarts(ctx context.Context, runs ...protocol.Run) (map[string]*turnStartEffectPayload, error) {
	runs = slices.DeleteFunc(slices.Clone(runs), func(run protocol.Run) bool {
		return run.Status != protocol.RunStatusAborted || run.Error != protocol.RunErrorRestarted || run.Continues == protocol.ContinuesStopped
	})
	if len(runs) == 0 {
		return nil, nil
	}
	raw, err := e.store.StartsThatNeverBegan(ctx, runs[0].ThreadID)
	starts := make(map[string]*turnStartEffectPayload)
	for _, run := range runs {
		if raw[run.ID] == nil {
			continue
		}
		start := new(turnStartEffectPayload)
		if err := json.Unmarshal(raw[run.ID], start); err != nil {
			return nil, err
		}
		starts[run.ID] = start
	}
	return starts, err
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
	starts, err := e.unsentStarts(ctx, run)
	start := starts[runID]
	if err != nil || start == nil || start.CwdOverride != "" { // That folder was for the run only.
		return nil, nil, err
	}
	if start.UserMessageID == "" {
		return start, nil, nil
	}
	if in, err := e.store.RunOfShownMessage(ctx, start.UserMessageID); err != nil || in == "" {
		return nil, nil, err // The chat shows another version.
	}
	msg, err := e.store.GetMessage(ctx, start.UserMessageID)
	if err != nil {
		return nil, nil, err
	}
	return start, &msg, nil
}

// isOld says whether a run was cut off so long ago that it doesn't go on by itself.
func (e *Engine) isOld(run protocol.Run) bool {
	return run.CompletedAt == nil || e.nowFn().Sub(*run.CompletedAt) > store.GoesOnWithin
}

// An unsentRun never told its agent what its start has.
type unsentRun struct {
	protocol.Run
	start *turnStartEffectPayload
}

// unsentIn returns which of the runs have something that is still to go out, in order,
// other than the message messageID and the content of the run inPlaceOf. A user's
// message waits until a run sends it, and only while the chat shows it. Anything else
// waits for the next turn only. What is old goes with a message only, not by itself.
func (e *Engine) unsentIn(ctx context.Context, runs []protocol.Run, withMessage bool, messageID, inPlaceOf string) []unsentRun {
	starts, err := e.unsentStarts(ctx, runs...)
	if err != nil {
		log.Printf("orchestrator: read what thread %s has yet to send: %v", runs[0].ThreadID, err)
	}
	if len(starts) == 0 {
		return nil
	}
	var out []unsentRun
	began := false
	has := map[string]bool{messageID: true, inPlaceOf: true}
	for _, run := range slices.Backward(runs) {
		start := starts[run.ID]
		if start == nil {
			began = true
			continue
		}
		skip := has[run.ID]
		has[start.InPlaceOf] = true
		switch {
		case skip, !withMessage && e.isOld(run), start.CwdOverride != "", start.Text == protocol.ContinuePrompt, start.Text == protocol.LimitContinuePrompt:
			continue
		case start.News, isAnswer(start.UserMessageID):
			continue // They are still unread, or owed, and go out by themselves.
		case start.UserMessageID == "":
			if began {
				continue
			}
		default:
			if has[start.UserMessageID] {
				continue
			}
			has[start.UserMessageID] = true
			if in, err := e.store.RunOfShownMessage(ctx, start.UserMessageID); err != nil || starts[in] == nil {
				continue
			}
		}
		out = append(out, unsentRun{run, start})
	}
	slices.Reverse(out)
	return out
}

func isAnswer(messageID string) bool {
	return strings.HasPrefix(messageID, protocol.AnswerMessageID(""))
}

// accessForUnsent is mode, or less if a turn about to be stored sends something that
// was to get less: a message with an access of its own, and anything if Nova sends it
// by itself.
func (e *Engine) accessForUnsent(ctx context.Context, runs []protocol.Run, mode protocol.PermissionMode, withMessage, byItself bool) protocol.PermissionMode {
	for _, u := range e.unsentIn(ctx, runs, withMessage, "", "") {
		if had := protocol.PermissionMode(u.start.Permission); (u.start.Limited || byItself) && had.AllowsLess(mode) {
			mode = had
		}
	}
	return mode
}

// isUnsent says whether the user's message msg has yet to go out.
func (e *Engine) isUnsent(ctx context.Context, msg protocol.Message) (bool, error) {
	runs, err := e.store.ListRuns(ctx, msg.ThreadID)
	return slices.ContainsFunc(e.unsentIn(ctx, runs, true, "", ""), func(u unsentRun) bool { return u.start.UserMessageID == msg.ID }), err
}

// carryUnsent adds to a turn about to start what runs before it were to send, if a
// restart ended them before their agent got it.
func (e *Engine) carryUnsent(ctx context.Context, thread protocol.Thread, p *turnStartEffectPayload) {
	if p.CwdOverride != "" {
		return // Another conversation.
	}
	runs, err := e.store.ListRuns(ctx, thread.ID)
	if err != nil {
		log.Printf("orchestrator: read what thread %s has yet to send: %v", thread.ID, err)
		return
	}
	runs = runs[:max(0, slices.IndexFunc(runs, func(r protocol.Run) bool { return r.ID == p.RunID }))]
	var texts, attachments []string
	var shown []sqlite.Statement
	for _, u := range e.unsentIn(ctx, runs, p.UserMessageID != "" && !isAnswer(p.UserMessageID), p.UserMessageID, p.InPlaceOf) {
		text := u.start.Text
		if !u.start.Notification {
			text = e.appendLinkedThreadContext(ctx, thread.ID, text)
		}
		texts = append(texts, "Nova restarted before you got this:\n\n"+text)
		attachments = append(attachments, u.start.AttachmentIDs...)
		if u.start.UserMessageID != "" { // It is this run's now, not history.
			shown = append(shown, sqlite.Statement{SQL: `UPDATE messages SET run_id = ? WHERE id = ?`, Args: []any{p.RunID, u.start.UserMessageID}})
		}
		if u.StartedBy == protocol.RunByUser {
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
	if p.carried != "" {
		texts = append(texts, p.carried)
	}
	p.carried = strings.Join(texts, "\n\n---\n\n")
	p.AttachmentIDs = append(attachments, p.AttachmentIDs...)
}
