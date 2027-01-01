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

// unsentStarts returns the starts of those of a thread's runs whose agents haven't taken
// their turns, by run ID, if a restart ended any of them.
func (e *Engine) unsentStarts(ctx context.Context, runs ...protocol.Run) (map[string]*turnStartEffectPayload, error) {
	if !slices.ContainsFunc(runs, mayBeUnsent) {
		return nil, nil
	}
	raw, err := e.store.UnsentStarts(ctx, runs[0].ThreadID)
	starts := make(map[string]*turnStartEffectPayload)
	for _, run := range runs {
		if raw[run.ID] == nil || run.Status == protocol.RunStatusCompleted {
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

// mayBeUnsent says whether a restart ended the run and the user hasn't stopped it since.
// Any other that didn't reach its agent tells the user so itself.
func mayBeUnsent(run protocol.Run) bool {
	return run.Status == protocol.RunStatusAborted && run.Error == protocol.RunErrorRestarted && run.Continues != protocol.ContinuesStopped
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
	if !mayBeUnsent(run) {
		return nil, nil, nil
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
// other than the message messageID and the content of the run inPlaceOf. It waits until
// the agent has got it from the run that took it, and a user's message only while the
// chat shows it. What is old goes with a message only, not by itself.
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
		if start == nil || !mayBeUnsent(run) {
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
			if began && !start.Unsent { // Of an older Nova, which didn't note who took it.
				continue
			}
			// The run that is about to start isn't among runs, and has sent nothing yet.
			if by := takenBy(starts, start); by != "" && starts[by] == nil && slices.ContainsFunc(runs, func(r protocol.Run) bool { return r.ID == by }) {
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

// noteTaken notes that the agent of a session has taken the turn of p, or that it didn't
// after all, so that another session gets it. Nothing that comes later changes that.
func (e *Engine) noteTaken(as *activeSession, p turnStartEffectPayload, taken bool) {
	as.gaveBackMu.Lock()
	defer as.gaveBackMu.Unlock()
	if as.gaveBack {
		return
	}
	as.gaveBack = !taken
	if err := e.store.StartSent(context.Background(), p.startID, taken); err != nil {
		log.Printf("orchestrator: note whether the agent has run %s: %v", p.RunID, err)
	}
}

// takenBy returns the run that was the last to take what start has, if any.
func takenBy(starts map[string]*turnStartEffectPayload, start *turnStartEffectPayload) (by string) {
	for start != nil && start.TakenBy != "" {
		by = start.TakenBy
		start = starts[by]
	}
	return by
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
	if card, ok := strings.CutPrefix(msg.ID, protocol.AnswerMessageID("")); ok {
		state, err := e.store.RequestAnswerState(ctx, card)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return state == store.AnswerOwed || state == store.AnswerCarry || state == store.AnswerSent, err
	}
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
		} else {
			shown = append(shown, store.StartTaken(thread.ID, u.ID, p.RunID))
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
