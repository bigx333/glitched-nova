package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// An agent wants to send a message to a thread that may do more than its own.
// The user is asked on a card in the agent's thread, and the message goes out
// only if they allow it (42).
//
// What would be sent is kept here and nowhere else: a card alone, such as one
// an agent made itself or one from before a restart, sends nothing. The card
// goes with the agent's turn.
//
// Two threads take part, and their locks are never held together. The card is
// asked and answered under the asker's. The message is sent under the
// target's, after one more look at whether everything is as the user saw it.

const (
	maxAskedText = 4000 // So that the card can show all of it.
	maxAsks      = 3    // Cards a thread may have open.

	notWaiting = "no message was waiting for this any more: the turn that asked was over, or the agent could send it itself by then"
)

// ThreadRights says how much a thread may do now. ok is false if that isn't known.
type ThreadRights func(context.Context, protocol.Thread) (rank int, mode protocol.PermissionMode, ok bool)

// askToSend is a message that waits for the user's word, or for its sending.
type askToSend struct {
	requestID string
	askerID   string
	runID     string // The run that asked, and the thread's stops until then.
	stopEpoch uint64
	targetID  string
	text      string
	delivery  string
	rank      int // How much the target could do when the user was asked.
	rights    ThreadRights

	// Once it is answered, until the run that asked is over:
	allowed bool
	failed  bool // It was allowed and couldn't be sent.
}

func refuseAsk(code protocol.ErrorCode, format string, args ...any) error {
	return protocol.NewRPCError(code, fmt.Sprintf(format, args...), false)
}

func errTurnOver() error {
	return refuseAsk(protocol.ErrCodeConflict, "the turn is over, so the user can't be asked any more")
}

// AskToSend shows the user a card with the message p that the agent of askerID
// may not send by itself. The same message again gives the same card.
func (e *Engine) AskToSend(ctx context.Context, askerID string, p protocol.MessageSendParams, rights ThreadRights) (protocol.RuntimeRequest, error) {
	none := protocol.RuntimeRequest{}
	defer e.threadLocks.Lock(askerID)()
	asker, err := e.store.GetThread(ctx, askerID)
	if err != nil {
		return none, err
	}
	if asker.Subagent != nil || asker.ParentThreadID != "" || asker.CaptainID != "" {
		return none, refuseAsk(protocol.ErrCodeForbidden, "only a thread of the user's own can ask to send there. Report to the thread you work for, and let it ask")
	}
	delivery, err := checkAsked(p)
	if err != nil {
		return none, err
	}
	target, err := e.store.GetThread(ctx, strings.TrimSpace(p.ThreadID))
	switch {
	case err != nil:
		return none, err
	case target.ID == asker.ID:
		return none, refuseAsk(protocol.ErrCodeInvalidRequest, "this is your own thread")
	case target.Archived:
		return none, refuseAsk(protocol.ErrCodeConflict, "that thread is archived, so nothing can be sent to it")
	case !isLocalThread(target):
		return none, refuseAsk(protocol.ErrCodeForbidden, "that thread is on another machine. Ask the user to send it there themselves")
	}
	rank, mode, ok := rights(ctx, target)
	if !ok {
		return none, refuseAsk(protocol.ErrCodeForbidden, "it isn't known what that thread may do. Ask the user to send it there themselves")
	}

	// The card shows what will be sent, so a secret of the asker's isn't in either.
	given := strings.TrimSpace(p.Text)
	text := e.redactFor(asker.ID, given)
	if utf8.RuneCountInString(text) > maxAskedText {
		return none, refuseAsk(protocol.ErrCodeInvalidRequest, "a message that the user has to allow may have at most %d characters. Shorten it", maxAskedText)
	}
	ask := &askToSend{
		requestID: "req_" + uuid.NewString(), askerID: asker.ID, runID: asker.ActiveRunID, stopEpoch: e.threadStopEpoch(asker.ID),
		targetID: target.ID, text: text, delivery: delivery, rank: rank, rights: rights,
	}
	if same, err := e.keepAsk(ask); err != nil {
		return none, err
	} else if same != "" {
		return e.store.GetRuntimeRequest(ctx, same)
	}

	title, description := sendCardWords(asker, target, mode, text, text != given, delivery)
	created, err := e.store.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{
		ID: ask.requestID, ThreadID: asker.ID, RunID: ask.runID, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		ToolName: protocol.ToolCrossThreadSend, Title: e.redactFor(asker.ID, title), Description: e.redactFor(asker.ID, description), CreatedAt: e.nowFn(),
	})
	if err != nil {
		e.takeAsks(func(a *askToSend) bool { return a == ask })
		return none, err
	}
	// The turn may have ended before the card was there to be taken away.
	if !e.runGoesOn(ask) {
		e.takeAsks(func(a *askToSend) bool { return a == ask })
		e.withdrawCards(ctx, []*askToSend{ask})
		return none, errTurnOver()
	}
	e.ClearPromptSuggestion(asker.ID)
	e.publishRequest(ctx, created, protocol.HintInsert, e.nowFn())
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, asker.ID, protocol.HintScopes{ProjectID: asker.ProjectID, ThreadID: asker.ID})
	return created, nil
}

func isLocalThread(t protocol.Thread) bool {
	return t.HostID == "" || t.HostID == string(protocol.HostKindLocal)
}

func (e *Engine) redactFor(threadID, text string) string {
	if e.vault == nil {
		return text
	}
	return secrets.Redact(text, e.vault.RedactValues(threadID))
}

// checkAsked refuses what the user couldn't see on the card, and says how the
// message is to arrive.
func checkAsked(p protocol.MessageSendParams) (string, error) {
	switch {
	case strings.TrimSpace(p.Text) == "":
		return "", refuseAsk(protocol.ErrCodeInvalidRequest, "message text is required")
	case len(p.AttachmentIDs) > 0:
		return "", refuseAsk(protocol.ErrCodeInvalidRequest, "a message that the user has to allow goes without attachments. Describe them in the text")
	case p.ProviderID != "" || p.ModelID != "" || p.Effort != "" || p.Speed != "" || p.PermissionMode != "":
		return "", refuseAsk(protocol.ErrCodeInvalidRequest, "a message that the user has to allow is only the text: leave out provider, model, effort, speed and permission mode")
	}
	switch d := strings.ToLower(strings.TrimSpace(p.Delivery)); d {
	case "", "auto":
		return "auto", nil
	case "queue", "steer":
		return d, nil
	}
	return "", refuseAsk(protocol.ErrCodeInvalidRequest, "a message that the user has to allow can't interrupt a turn. Use delivery auto, queue or steer")
}

// keepAsk keeps the message, if the run still goes on and may ask. It returns
// the card of the very same message if there is one.
func (e *Engine) keepAsk(ask *askToSend) (same string, err error) {
	if !e.runGoesOn(ask) {
		return "", errTurnOver()
	}
	e.asksMu.Lock()
	defer e.asksMu.Unlock()
	for _, a := range e.answeredAsks {
		if a.runID != ask.runID || a.targetID != ask.targetID || a.failed {
			continue
		}
		if !a.allowed {
			return "", refuseAsk(protocol.ErrCodeForbidden, "the user has said no to a message to that thread. Go on without it")
		}
		// Whoever waited may have missed the answer and ask again.
		if a.text == ask.text && a.delivery == ask.delivery {
			return a.requestID, nil
		}
	}
	open := 0
	for _, a := range e.asks {
		if a.askerID != ask.askerID {
			continue
		}
		open++
		if a.targetID != ask.targetID {
			continue
		}
		if a.runID == ask.runID && a.text == ask.text && a.delivery == ask.delivery {
			return a.requestID, nil
		}
		return "", refuseAsk(protocol.ErrCodeConflict, "a question about another message to that thread is still open. Wait for the user's answer")
	}
	if open >= maxAsks {
		return "", refuseAsk(protocol.ErrCodeConflict, "%d questions of this kind are open already. Wait for the user's answers", maxAsks)
	}
	e.asks = append(e.asks, ask)
	return "", nil
}

// runGoesOn reports whether the thread's session still works on the run that asked.
func (e *Engine) runGoesOn(a *askToSend) bool {
	if e.closed.Load() || a.runID == "" || e.threadStopEpoch(a.askerID) != a.stopEpoch {
		return false
	}
	e.sessionsMu.Lock()
	as := e.sessions[a.askerID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return !as.closed && as.activeRunID == a.runID
}

// takeAsks takes the messages out that which chooses. Whoever gets one is the
// only one to act on it.
func (e *Engine) takeAsks(which func(*askToSend) bool) []*askToSend {
	e.asksMu.Lock()
	defer e.asksMu.Unlock()
	return e.takeAsksLocked(which)
}

func (e *Engine) takeAsksLocked(which func(*askToSend) bool) []*askToSend {
	var out []*askToSend
	e.asks = slices.DeleteFunc(e.asks, func(a *askToSend) bool {
		if which(a) {
			out = append(out, a)
			return true
		}
		return false
	})
	return out
}

// --- The answer ---

// checkSendAnswer says what of an answer to a card counts: a yes for this
// once, or a no.
func (e *Engine) checkSendAnswer(req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) (protocol.RuntimeRequestResolution, error) {
	if req.ToolName != protocol.ToolCrossThreadSend {
		return res, nil
	}
	switch d := strings.ToLower(strings.TrimSpace(res.Decision)); d {
	case "allow", "deny", "rejected", "cancel", "later", "dismiss":
		return protocol.RuntimeRequestResolution{Decision: d}, nil
	}
	return res, refuseAsk(protocol.ErrCodeInvalidRequest, "this question can only be answered with allow or deny")
}

// answerAsk acts on the stored answer to a card. The asker's lock is held, so
// the sending is left to a worker of its own.
func (e *Engine) answerAsk(req protocol.RuntimeRequest, allowed bool) {
	if req.ToolName != protocol.ToolCrossThreadSend {
		return
	}
	e.asksMu.Lock()
	taken := e.takeAsksLocked(func(a *askToSend) bool { return a.requestID == req.ID })
	for _, a := range taken {
		a.allowed = allowed
		e.answeredAsks = append(e.answeredAsks, a)
	}
	e.asksMu.Unlock()
	if !allowed {
		return
	}
	if len(taken) == 0 {
		e.noteSendOutcome(req.ID, protocol.SendOutcomeFailed, notWaiting)
		return
	}
	e.workersWG.Add(1)
	go func() {
		defer e.workersWG.Done()
		if err := e.sendAsked(taken[0]); err != nil {
			e.asksMu.Lock()
			taken[0].failed = true
			e.asksMu.Unlock()
			e.noteSendOutcome(req.ID, protocol.SendOutcomeFailed, err.Error())
			return
		}
		e.noteSendOutcome(req.ID, protocol.SendOutcomeSent, "")
	}()
}

// sendAsked sends a message that the user has allowed, or says why not.
func (e *Engine) sendAsked(a *askToSend) error {
	ctx := context.Background()
	defer e.threadLocks.Lock(a.targetID)()
	// This can take seconds, and has to be over before the last look.
	e.preemptIdleCompaction(a.targetID)
	target, err := e.store.GetThread(ctx, a.targetID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errors.New("the thread is no longer there")
	case err != nil:
		return err
	case target.Archived:
		return errors.New("the thread is archived by now")
	case !isLocalThread(target):
		return errors.New("the thread is on another machine by now")
	}
	if rank, _, ok := a.rights(ctx, target); !ok || rank > a.rank {
		return errors.New("the thread may do more by now than when you were asked")
	}
	if !e.runGoesOn(a) {
		return errors.New("the turn that asked was stopped or is over")
	}
	_, err = e.sendMessageWithExistingUserLocked(ctx, "", protocol.MessageSendParams{ThreadID: a.targetID, Text: a.text, Delivery: a.delivery, StartedBy: protocol.RunByItself}, nil)
	return err
}

// noteSendOutcome writes on the card what came of the yes, where the user and
// the agent that waits both read it.
func (e *Engine) noteSendOutcome(requestID, outcome, note string) {
	ctx := context.Background()
	req, err := e.store.GetRuntimeRequest(ctx, requestID)
	if err != nil {
		return // It's gone with the asker's thread.
	}
	res := protocol.RuntimeRequestResolution{}
	if req.Resolution != nil {
		res = *req.Resolution
	}
	res.Outcome, res.Note = outcome, note
	if err := e.store.SetRequestResolution(ctx, req.ID, res); err != nil {
		log.Printf("orchestrator: say what came of request %s: %v", req.ID, err)
		return
	}
	req.Resolution = &res
	e.publishRequest(ctx, req, protocol.HintUpdate, e.nowFn())
}

// BeforeAgentSend is called as the agent of askerID is about to send text to
// the thread by itself, as it may by now. A card about a message to that
// thread is taken back, so that a late yes doesn't send it again. If the user
// has already allowed this very text, this one is refused.
func (e *Engine) BeforeAgentSend(ctx context.Context, askerID, targetID, text string) error {
	own, target := e.redactFor(askerID, strings.TrimSpace(text)), strings.TrimSpace(targetID)
	e.asksMu.Lock()
	for _, a := range e.answeredAsks {
		// A report has a line of its own above the text.
		if a.allowed && !a.failed && a.askerID == askerID && a.targetID == target && (a.text == own || strings.HasPrefix(a.text, "[agent report from ") && strings.HasSuffix(a.text, "]\n"+own)) {
			e.asksMu.Unlock()
			return refuseAsk(protocol.ErrCodeConflict, "the user has allowed this very message, so it's already sent or on its way. Don't send it again")
		}
	}
	open := e.takeAsksLocked(func(a *askToSend) bool { return a.askerID == askerID && a.targetID == target })
	e.asksMu.Unlock()
	e.withdrawCards(ctx, open)
	return nil
}

// --- The end ---

// withdrawAsksOf takes back what the thread's agent has asked in the run, or in
// any for "": it is over, or stopped.
func (e *Engine) withdrawAsksOf(ctx context.Context, askerID, runID string) {
	mine := func(a *askToSend) bool { return a.askerID == askerID && (runID == "" || a.runID == runID) }
	e.asksMu.Lock()
	gone := e.takeAsksLocked(mine)
	if runID != "" {
		e.answeredAsks = slices.DeleteFunc(e.answeredAsks, mine)
	}
	e.asksMu.Unlock()
	e.withdrawCards(ctx, gone)
}

// WithdrawAsksAbout takes back all that has to do with a thread that is deleted.
func (e *Engine) WithdrawAsksAbout(ctx context.Context, threadID string) {
	about := func(a *askToSend) bool { return a.askerID == threadID || a.targetID == threadID }
	e.withdrawCards(ctx, e.takeAsks(about))
}

// withdrawCards dismisses the cards of messages that were taken out. One that
// was answered at the same moment stays answered.
func (e *Engine) withdrawCards(ctx context.Context, all []*askToSend) {
	ctx = context.WithoutCancel(ctx)
	for _, a := range all {
		if done, err := e.store.WithdrawRuntimeRequest(ctx, a.requestID, a.askerID); err != nil || !done {
			continue
		}
		if req, err := e.store.GetRuntimeRequest(ctx, a.requestID); err == nil {
			e.publishRequest(ctx, req, protocol.HintUpdate, e.nowFn())
		}
		e.scheduleSubagentWake(ctx, a.askerID)
	}
}

// recoverSentAsks says on cards that were allowed right before the daemon
// ended that nobody knows whether the message went out.
func (e *Engine) recoverSentAsks(ctx context.Context) {
	all, err := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{Status: protocol.RequestStatusResolved})
	if err != nil {
		return
	}
	for _, r := range all {
		if r.ToolName == protocol.ToolCrossThreadSend && r.Resolution != nil && r.Resolution.Decision == "allow" && r.Resolution.Outcome == "" {
			res := *r.Resolution
			res.Outcome = protocol.SendOutcomeUnknown
			res.Note = "Nova ended while the message was being sent, so it isn't known whether it was. Look in the other thread"
			_ = e.store.SetRequestResolution(ctx, r.ID, res)
		}
	}
}

// --- The words ---

// sendCardWords gives the card's title and text. Titles are set by agents, so
// they stand on lines of their own, never in a sentence of Nova's, and can't
// close its quotes. The message comes last, with a mark at each line, so that
// nothing in it can pass for its end or for Nova's words.
func sendCardWords(asker, target protocol.Thread, mode protocol.PermissionMode, text string, redacted bool, delivery string) (title, description string) {
	how := "It goes into the turn that thread is running, or waits for that turn to end; if the thread is idle, it starts one."
	switch delivery {
	case "steer":
		how = "It goes into the turn that thread is running now."
	case "queue":
		how = "It waits and runs after that thread's current turn."
	}
	note := ""
	if redacted {
		note = " Secrets in it are shown as [NAME] and are not sent in clear."
	}
	name, to := "", threadLabel(target)
	if strings.TrimSpace(target.Title) != "" {
		name, _, _ = strings.Cut(to, " (")
	}
	return "Send a message to " + cmp.Or(name, to) + "?", fmt.Sprintf(
		"An agent asks to send the message below to a thread of this machine that may do more than it. %s Nothing is sent unless you allow it.%s\n\nFrom: %s\nTo: %s, which may: %s\n\nEverything below is the message, down to the buttons.\n\n│ %s",
		how, note, threadLabel(asker), to, modeWords(mode), strings.ReplaceAll(showHidden(text), "\n", "\n│ "))
}

// modeWords is a permission mode as the composer names it.
func modeWords(mode protocol.PermissionMode) string {
	switch mode {
	case protocol.PermissionPlan:
		return "only plan"
	case protocol.PermissionSupervised, "":
		return "act once you approve"
	case protocol.PermissionAutoEdit:
		return "edit files without asking"
	case protocol.PermissionFullAccess:
		return "do anything without asking (full access)"
	}
	return showHidden(string(mode))
}

func threadLabel(t protocol.Thread) string {
	title := []rune(strings.Join(strings.Fields(t.Title), " "))
	if len(title) == 0 {
		return "thread " + cmp.Or(t.Code, t.ID)
	}
	if len(title) > 40 {
		title = append(title[:40], '…')
	}
	return "“" + showHidden(plainQuotes(string(title))) + "” (" + cmp.Or(t.Code, t.ID) + ")"
}
