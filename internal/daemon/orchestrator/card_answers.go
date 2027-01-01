package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The user's answer to a card (clarify_questions, request_credentials) reaches
// the agent that posted it once:
//
//   - A tool call that waits for the answer collects it (CollectRequest).
//   - Otherwise it is a user message: steered into the running turn if the
//     provider can, or else the thread's next turn, before anything queued.
//   - A dismissed card starts no turn. It goes into the running one or along
//     with the next.
//
// The answer is owed from the moment it is stored until the provider shows
// that it has it, so neither a turn that fails nor a restart loses it. If the
// daemon or the turn ends after the provider got the answer but before it said
// anything, nobody knows, and the answer is sent again rather than lost. That
// goes for what a tool call collected too, unless its reply is lost just as
// another tool of the turn reports something. See store.AnswerState.
//
// Questions that the agent's own process asks are answered there instead, see
// giveOwnAnswer. If it doesn't get that far, the answer to a question is owed as
// any other. A secret isn't: it is nowhere but in memory, so its card closes.

// defaultAnswerCollectGrace is how long a tool call may take to collect the answer it
// waits for. It asks several times a second, so after this it is gone.
const defaultAnswerCollectGrace = 30 * time.Second

// answerDelivery is what may be done to a running turn to deliver an answer.
type answerDelivery int

const (
	answerSteers     answerDelivery = iota // Steer it into the turn.
	answerWaits                            // Leave the turn alone.
	answerInterrupts                       // End the turn first.
)

// answerSteer is a steer with an answer, and the thread's stops until then.
type answerSteer struct {
	threadID  string
	stopEpoch uint64
}

func isDismissDecision(decision string) bool {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "dismiss", "cancel", "deny", "rejected", "later":
		return true
	}
	return false
}

// CredentialsAnswer is all that is stored, published and told of an answer to a
// credentials card, besides the paths of what was saved. The client may have put
// a value into any text, so it has none: the names are those the card asked for.
func CredentialsAnswer(card protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) protocol.RuntimeRequestResolution {
	out := protocol.RuntimeRequestResolution{Decision: "submit"}
	if isDismissDecision(res.Decision) {
		out.Decision = strings.ToLower(strings.TrimSpace(res.Decision))
	}
	if slices.Contains([]protocol.EnvVarScope{protocol.EnvScopeThread, protocol.EnvScopeProject, protocol.EnvScopeGlobal}, res.EnvScope) {
		out.EnvScope = res.EnvScope
	}
	if strings.TrimSpace(res.Note) != "" {
		out.Note = "The user also wrote a note. Nova leaves it out, as it may hold a credential."
	}
	for _, f := range card.EnvFields {
		if _, ok := res.EnvValues[f.Key]; ok {
			out.SavedKeys = append(out.SavedKeys, f.Key)
		}
	}
	return out
}

// dismissed reports whether the user closed the card without an answer.
func dismissed(req protocol.RuntimeRequest) bool {
	return req.Resolution == nil || req.Status != protocol.RequestStatusResolved ||
		req.Kind != protocol.RequestKindPermission && isDismissDecision(req.Resolution.Decision)
}

// answerStateFor says how an answer to the pending card req reaches the agent.
func (e *Engine) answerStateFor(ctx context.Context, thread protocol.Thread, req protocol.RuntimeRequest) (store.AnswerState, error) {
	if req.ToolName == protocol.ToolCrossThreadSend {
		return store.AnswerNone, nil
	}
	if as := e.liveSession(req.ThreadID); as != nil {
		as.mu.Lock()
		_, own := as.requestNames[req.ID]
		as.mu.Unlock()
		if own {
			return store.AnswerSent, nil // giveOwnAnswer does it.
		}
	}
	if req.Kind != protocol.RequestKindClarify && req.Kind != protocol.RequestKindEnvRequest || req.AsksSecret() {
		return store.AnswerNone, nil
	}
	state, err := e.store.RequestAnswerState(ctx, req.ID)
	if err != nil {
		return "", err
	}
	// A tool call doesn't outlive the run that made it, nor a stop.
	if state == store.AnswerAwaited && (req.RunID == "" || req.RunID == thread.ActiveRunID && !e.stoppedTurnEnds(thread)) {
		return store.AnswerAwaited, nil
	}
	return store.AnswerOwed, nil
}

// giveOwnAnswer gives the stored answer to a question of the agent's own process
// there, and reports whether the process took it. Until this notes how it went, the
// answer goes out again if the daemon ends, unless it is a secret.
func (e *Engine) giveOwnAnswer(ctx context.Context, req protocol.RuntimeRequest, answer protocol.RuntimeRequestResolution) bool {
	as, runID := e.liveSession(req.ThreadID), e.activeRun(req.ThreadID)
	took := e.deliverRequestResolution(ctx, req.ThreadID, req.ID, answer)
	secret := req.AsksSecret() && !dismissed(req)
	from, to := store.AnswerSent, store.AnswerDelivered
	switch {
	case secret && !took:
		return false // The caller closes it.
	case secret:
		from = store.AnswerLost
	case took && req.Kind == protocol.RequestKindClarify && !dismissed(req) && runID != "" && !as.ownAnswerHeard(runID, req.ID):
		return true
	case took: // What was allowed can have run, and must not go out again.
	case req.Kind != protocol.RequestKindClarify:
		to = store.AnswerNone
	case dismissed(req):
		to = store.AnswerCarry
	default:
		to = store.AnswerOwed
	}
	if _, err := e.store.MoveRequestAnswer(ctx, req.ID, from, to); err != nil {
		log.Printf("orchestrator: note the answer to card %s as %s: %v", req.ID, to, err)
	}
	return took
}

// ownAnswerHeard reports whether the agent has shown already that it has the answer
// to the card id, which its process took: the run runID has ended properly since.
// Otherwise the run shows it later, or the next one gets the answer too.
func (as *activeSession) ownAnswerHeard(runID, id string) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.activeRunID == runID {
		// Only now, as what the agent said before the answer must not confirm it.
		as.unconfirmedOwn = append(as.unconfirmedOwn, id)
		return false
	}
	return as.lastSettledRunID == runID
}

// takeUnconfirmedLocked returns by what the answers were sent that the turn's
// output, or its proper end, now confirms.
func (as *activeSession) takeUnconfirmedLocked() []string {
	var via []string
	if as.activeRunID != "" {
		via, as.unconfirmedOwn = as.unconfirmedOwn, nil
		if as.unconfirmedAnswers == as.activeRunID {
			via, as.unconfirmedAnswers = append(via, as.activeRunID), ""
		}
	}
	return via
}

// closeUnusedAnswer closes a card whose answer the agent didn't take, and
// returns how it is then.
func (e *Engine) closeUnusedAnswer(ctx context.Context, req protocol.RuntimeRequest, at time.Time) protocol.RuntimeRequest {
	req.Status, req.Resolution = protocol.RequestStatusDismissed, &protocol.RuntimeRequestResolution{Decision: "dismiss"}
	raw, _ := json.Marshal(req.Resolution)
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{store.AnswerProjection(req.ID, req.Status, string(raw), at, store.AnswerNone)}); err != nil {
		log.Printf("orchestrator: close card %s, whose answer the agent didn't take: %v", req.ID, err)
	}
	return req
}

// cardAnsweredLocked sends the stored answer on its way, by the state that it
// has now: the turn may have ended while it was stored.
func (e *Engine) cardAnsweredLocked(ctx context.Context, req protocol.RuntimeRequest) {
	ctx = context.WithoutCancel(ctx)
	state, err := e.store.RequestAnswerState(ctx, req.ID)
	if err != nil {
		log.Printf("orchestrator: read the state of the answer to card %s: %v", req.ID, err)
		state = store.AnswerAwaited // releaseAnswer looks again.
	}
	switch state {
	case store.AnswerAwaited:
		e.afterFunc(e.answerCollectGrace, func() { e.releaseAnswer(req) })
	case store.AnswerOwed:
		_, _ = e.deliverAnswersLocked(ctx, req.ThreadID, answerSteers)
	}
}

// releaseAnswer delivers an answer that no tool call has collected.
func (e *Engine) releaseAnswer(req protocol.RuntimeRequest) {
	if e.closed.Load() {
		return // The next start delivers it.
	}
	ctx := context.Background()
	defer e.threadLocks.Lock(req.ThreadID)()
	// The run's end may have moved it, but not every end delivers.
	if _, err := e.store.MoveRequestAnswer(ctx, req.ID, store.AnswerAwaited, store.AnswerOwed); err == nil {
		_, _ = e.deliverAnswersLocked(ctx, req.ThreadID, answerSteers)
	}
}

// CollectRequest gives the answer to the tool call that waits for it, or, with
// Release, notes that the call waits no more. An answer is given only once: if
// it isn't collected here, it comes as a message.
func (e *Engine) CollectRequest(ctx context.Context, p protocol.RequestCollectParams) (protocol.RequestCollectResult, error) {
	req, unlock, err := e.lockRequest(ctx, p.ID)
	if err != nil {
		return protocol.RequestCollectResult{}, err
	}
	defer unlock()
	out := protocol.RequestCollectResult{Request: req}
	answered := req.Status != protocol.RequestStatusPending
	switch {
	case answered && p.Release:
		moved, err := e.store.ReleaseAnswer(ctx, req.ID, e.activeRun(req.ThreadID))
		if err == nil && moved {
			_, _ = e.deliverAnswersLocked(context.WithoutCancel(ctx), req.ThreadID, answerSteers)
		}
		return out, err
	case answered:
		runID := e.activeRun(req.ThreadID)
		if runID == "" && req.RunID != "" {
			// The turn that made the call is ending, and the call may be gone
			// with it. That end sends the answer, or else releaseAnswer does.
			_, err = e.store.MoveRequestAnswer(ctx, req.ID, store.AnswerAwaited, store.AnswerOwed)
			break
		}
		if runID == "" { // Nothing that could confirm it.
			out.Collected, err = e.store.MoveRequestAnswer(ctx, req.ID, store.AnswerAwaited, store.AnswerDelivered)
			break
		}
		if out.Collected, err = e.store.CollectAnswer(ctx, req.ID, runID); out.Collected {
			e.showAnswer(ctx, req)
			e.awaitRunConfirmation(req.ThreadID, runID)
		}
	case p.Release:
		_, err = e.store.MoveRequestAnswer(ctx, req.ID, store.AnswerAwaited, store.AnswerNone)
	}
	return out, err
}

// --- Delivery ---

func (e *Engine) deliverAnswers(ctx context.Context, threadID string, how answerDelivery) {
	defer e.threadLocks.Lock(threadID)()
	_, _ = e.deliverAnswersLocked(ctx, threadID, how)
}

// deliverAnswersLocked gives the thread's agent the answers it is owed. What
// can't go into the running turn stays owed until that has ended.
func (e *Engine) deliverAnswersLocked(ctx context.Context, threadID string, how answerDelivery) (sent protocol.MessageSendResult, err error) {
	if e.closed.Load() {
		return sent, nil // The next start delivers them.
	}
	defer func() {
		if err != nil {
			log.Printf("orchestrator: deliver card answers to thread %s: %v", threadID, err)
		}
	}()
	owed, err := e.store.OwedAnswers(ctx, threadID)
	if err != nil || len(owed) == 0 {
		return sent, err
	}
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || thread.Archived || thread.ArchivedAt != nil {
		return sent, err
	}
	e.preemptIdleCompaction(threadID)
	e.ClearPromptSuggestion(threadID)
	e.NotifyThreadChanged(threadID)
	for _, req := range owed {
		// The answer before this one may have started a turn.
		if thread, err = e.store.GetThread(ctx, threadID); err != nil {
			return sent, err
		}
		// As with a message, the answer doesn't go into a turn that was stopped.
		if e.threadBusy(thread) && (how == answerInterrupts || e.stoppedTurnEnds(thread)) {
			if err = e.interruptAndAwaitSettleLocked(ctx, thread); err != nil {
				return sent, err
			}
			how = answerSteers
		} else if e.threadBusy(thread) {
			if how == answerWaits || !e.canSteerAnswer(threadID) {
				return sent, nil
			}
			if err = e.steerAnswerLocked(ctx, thread, req); err != nil {
				return sent, err
			}
			continue
		}
		if dismissed(req) {
			if _, err = e.store.MoveRequestAnswer(ctx, req.ID, store.AnswerOwed, store.AnswerCarry); err != nil {
				return sent, err
			}
			continue
		}
		if sent, err = e.startAnswerTurnLocked(ctx, thread, req); err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// canSteerAnswer is canSteer for an answer: a run in a worktree of its own has
// another conversation, which knows nothing of the card.
func (e *Engine) canSteerAnswer(threadID string) bool {
	if as := e.liveSession(threadID); as != nil {
		as.mu.Lock()
		isolated := as.isolatedWorktree
		as.mu.Unlock()
		return !isolated && e.canSteer(threadID, nil)
	}
	return false
}

func (e *Engine) startAnswerTurnLocked(ctx context.Context, thread protocol.Thread, req protocol.RuntimeRequest) (protocol.MessageSendResult, error) {
	providerID, modelID, effort, speed, mode, thread := e.resolveThreadExecutionConfigLocked(ctx, thread)
	msg, err := e.answerMessage(ctx, thread, req, "")
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	return e.startTurnLocked(ctx, "", thread, protocol.MessageSendParams{ThreadID: thread.ID, Text: msg.Text, StartedBy: protocol.RunByUser}, providerID, modelID, effort, speed, mode, &msg, answerSent(thread.ID, msg.ID))
}

// answerSent notes that the run that is to start has the answer of a message, if it is
// one, so that no other brings it too. The run is the thread's active one by then.
func answerSent(threadID, messageID string) sqlite.Statement {
	id, _ := strings.CutPrefix(messageID, protocol.AnswerMessageID(""))
	return sqlite.Statement{
		SQL:  `UPDATE runtime_requests SET answer_state = 'sent', answer_via = (SELECT active_run_id FROM threads WHERE id = ?) WHERE id = ?`,
		Args: []any{threadID, id},
	}
}

func (e *Engine) steerAnswerLocked(ctx context.Context, thread protocol.Thread, req protocol.RuntimeRequest) error {
	steerID, text, quiet, by := uuid.NewString(), cardAnswerText(req), dismissed(req), protocol.RunByUser
	if quiet {
		by = ""
	}
	if !quiet {
		msg, err := e.answerMessage(ctx, thread, req, thread.ActiveRunID)
		if err != nil {
			return err
		}
		// Before the commit, as in steerLocked.
		e.trackSteerMessage(steerID, steerMessage{threadID: thread.ID, messageID: msg.ID, text: text})
	}
	e.answerSteers.Store(steerID, answerSteer{thread.ID, e.threadStopEpoch(thread.ID)})
	payload, _ := json.Marshal(turnSteerEffectPayload{ThreadID: thread.ID, SteerID: steerID, Text: text, Notification: quiet})
	now := e.nowFn()
	_, err := e.commitAndPublish(ctx, store.CommitRequest{
		CommandType: "answer.steer",
		ThreadID:    thread.ID,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL:  `UPDATE threads SET subagent_report_turns=0,last_message_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{now.UnixNano(), now.UnixNano(), thread.ID},
			},
			store.AnswerSentProjection(req.ID, steerID),
			joins(by, thread.ActiveRunID),
		},
		Effects: []store.EffectInput{{
			ThreadID: thread.ID, Kind: EffectProviderTurnSteer, Payload: payload, MaxAttempts: 1, AvailableAt: now,
		}},
	}, nil)
	if err != nil {
		e.untrackSteerMessage(steerID)
		e.answerSteers.Delete(steerID)
	}
	return err
}

// answerMessage returns the user message that shows the answer in the thread.
// An answer that is delivered again keeps the one it has.
func (e *Engine) answerMessage(ctx context.Context, thread protocol.Thread, req protocol.RuntimeRequest, runID string) (protocol.Message, error) {
	id := protocol.AnswerMessageID(req.ID)
	msg, err := e.store.GetMessage(ctx, id)
	if !errors.Is(err, store.ErrNotFound) {
		return msg, err
	}
	now := e.nowFn()
	msg, err = e.store.CreateMessage(ctx, protocol.Message{
		ID: id, ThreadID: thread.ID, RunID: runID, Role: protocol.RoleUser, Status: "complete",
		Text: cardAnswerText(req), CreatedAt: now, UpdatedAt: now,
	})
	if err == nil {
		e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID, RunID: runID})
	}
	return msg, err
}

// cardsMoved tells the apps of the cards whose unsent answers left the chat or came back,
// and the user of those that can't be answered again.
func (e *Engine) cardsMoved(ctx context.Context, v store.VersionShown) {
	ctx = context.WithoutCancel(ctx)
	for _, req := range slices.Concat(v.Reopened, v.Closed) {
		e.publishRequest(ctx, req, protocol.HintUpdate, e.nowFn())
	}
	for _, req := range v.Expired {
		e.insertNotice(ctx, req.ThreadID, "", "", fmt.Sprintf("One of your answers didn't reach the agent\nIt was to \"%s\". The agent no longer waits for it. If it still matters, write a message.",
			strings.TrimSpace(firstNonEmpty(req.Title, req.Description))))
	}
}

// carryAnswers adds what the agent hasn't heard yet to a turn about to start.
func (e *Engine) carryAnswers(ctx context.Context, p *turnStartEffectPayload) {
	if p.CwdOverride != "" {
		return // Another conversation, see canSteerAnswer.
	}
	defer e.threadLocks.Lock(p.ThreadID)()
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil || !e.runMayBegin(ctx, thread.ID, p.RunID) {
		return
	}
	claimed, err := e.store.ClaimAnswers(ctx, p.ThreadID, p.RunID)
	if err != nil {
		// They stay undelivered, for a later turn.
		log.Printf("orchestrator: carry card answers of thread %s: %v", p.ThreadID, err)
	}
	var texts []string
	var shown []sqlite.Statement
	for _, req := range claimed {
		if !dismissed(req) {
			if _, err := e.answerMessage(ctx, thread, req, p.RunID); err != nil {
				log.Printf("orchestrator: show answer to card %s: %v", req.ID, err)
			}
			shown = append(shown, store.RunIsByUser(p.RunID))
		}
		texts = append(texts, cardAnswerText(req))
		// A message from an earlier try is this run's now, not history.
		shown = append(shown, sqlite.Statement{SQL: `UPDATE messages SET run_id = ? WHERE id = ?`, Args: []any{p.RunID, protocol.AnswerMessageID(req.ID)}})
	}
	if len(shown) > 0 {
		if _, err := e.store.WriteTx(ctx, shown); err != nil {
			log.Printf("orchestrator: show card answers of thread %s: %v", p.ThreadID, err)
		}
		p.carried = strings.Join(texts, "\n\n")
	}
	p.hasAnswers, _ = e.store.HasSentAnswers(ctx, p.RunID)
}

// --- Confirmation ---

// activeRun returns the run that the thread's session works on, if any.
func (e *Engine) activeRun(threadID string) string {
	if as := e.liveSession(threadID); as != nil {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeRunID
	}
	return ""
}

// awaitRunConfirmation has the run's next output, or its proper end, confirm its
// answers.
func (e *Engine) awaitRunConfirmation(threadID, runID string) {
	if as := e.liveSession(threadID); as != nil {
		as.mu.Lock()
		defer as.mu.Unlock()
		if as.activeRunID == runID {
			as.unconfirmedAnswers = runID
		}
	}
}

// confirmRunAnswers notes that the provider has the answers that its turn began
// with or that came in it: it has said something since. See also settleTurn.
func (e *Engine) confirmRunAnswers(ctx context.Context, as *activeSession) {
	as.mu.Lock()
	active, sent := as.activeRunID, as.takeUnconfirmedLocked()
	as.mu.Unlock()
	for _, via := range sent {
		e.settleAnswer(ctx, via, store.AnswerDelivered)
	}
	e.newsRead(ctx, as.threadID, &e.newsRuns, active)
}

// confirmAnswerSteer notes that the provider has taken a steered answer.
func (e *Engine) confirmAnswerSteer(ctx context.Context, steerID string) {
	if _, ok := e.answerSteers.LoadAndDelete(steerID); ok {
		e.settleAnswer(ctx, steerID, store.AnswerDelivered)
	}
}

func (e *Engine) isAnswerSteer(steerID string) bool {
	_, ok := e.answerSteers.Load(steerID)
	return ok
}

// takeBackAnswer has a steered answer that the provider didn't take delivered
// another way. After a stop it waits for the next turn instead of starting one.
func (e *Engine) takeBackAnswer(ctx context.Context, steerID string, stopped bool) {
	v, ok := e.answerSteers.LoadAndDelete(steerID)
	if !ok {
		return
	}
	state := store.AnswerOwed
	if stopped || e.stoppedSince(v.(answerSteer)) {
		state = store.AnswerCarry
	}
	e.settleAnswer(ctx, steerID, state)
}

func (e *Engine) stoppedSince(s answerSteer) bool {
	return e.threadStopEpoch(s.threadID) != s.stopEpoch
}

// returnAnswer takes back a steer that found no session and delivers its
// answer anew. The lock has a stop that is under way finish first.
func (e *Engine) returnAnswer(ctx context.Context, threadID, steerID string) {
	defer e.threadLocks.Lock(threadID)()
	e.takeBackAnswer(ctx, steerID, false)
	_, _ = e.deliverAnswersLocked(ctx, threadID, answerSteers)
}

func (e *Engine) settleAnswer(ctx context.Context, via string, state store.AnswerState) {
	if _, err := e.store.SettleSentAnswers(ctx, via, state); err != nil {
		log.Printf("orchestrator: note card answer sent by %s as %s: %v", via, state, err)
	}
}

// deliverOwedAnswers goes on with what the last daemon process left undone.
func (e *Engine) deliverOwedAnswers(ctx context.Context) {
	defer e.workersWG.Done()
	threads, err := e.store.ThreadsOwedAnswers(ctx)
	if err != nil {
		log.Printf("orchestrator: read owed card answers: %v", err)
	}
	for _, id := range threads {
		if ctx.Err() != nil {
			return
		}
		e.deliverAnswers(ctx, id, answerSteers)
	}
	e.continueCutOff(ctx) // After them, as an answer goes on with its thread.
}

// --- The words ---

// cardAnswerText tells the agent what the user did with its card. It never has
// a secret's value: the stored answer has none.
func cardAnswerText(req protocol.RuntimeRequest) string {
	title := strings.TrimSpace(firstNonEmpty(req.Title, req.Description))
	var res protocol.RuntimeRequestResolution
	if req.Resolution != nil {
		res = *req.Resolution
	}
	if dismissed(req) {
		text := "The user dismissed your card without an answer."
		if title != "" {
			text = fmt.Sprintf("The user dismissed your card %q without an answer.", title)
		}
		if note := strings.TrimSpace(res.Note); note != "" {
			text += " Note: " + note
		}
		return text
	}
	if req.Kind == protocol.RequestKindPermission {
		return latePermissionText(title, req, res)
	}
	if req.Kind == protocol.RequestKindEnvRequest {
		lines := []string{"The credentials you requested are saved privately: " + strings.Join(res.SavedKeys, ", ")}
		if len(res.SavedKeys) == 0 {
			lines[0] = "The user answered your credentials request, but saved none."
		}
		if res.EnvScriptPath != "" {
			lines = append(lines, "- Load them in a shell with `. "+res.EnvScriptPath+"`")
		}
		if res.EnvFilePath != "" {
			lines = append(lines, "- Also written to "+res.EnvFilePath)
		}
		if note := strings.TrimSpace(res.Note); note != "" {
			lines = append(lines, "- Note: "+note)
		}
		return strings.Join(lines, "\n")
	}
	return clarifyAnswerText(title, req, res)
}

// latePermissionText tells the agent of a decision on a request whose turn
// ended with the daemon. It must not read as leave for anything: what the agent
// does next is asked for anew.
func latePermissionText(title string, req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) string {
	decision := "allowed"
	if isDismissDecision(res.Decision) {
		decision = "denied"
	}
	lines := []string{fmt.Sprintf("Nova restarted on this machine while you waited for permission, and your turn ended, as far as Nova knows before the action ran. The user has %s that request:", decision)}
	for _, s := range []string{title, req.Command, req.TargetPath} {
		if s = strings.TrimSpace(s); s != "" {
			lines = append(lines, fmt.Sprintf("- %q", s))
		}
	}
	if decision == "denied" {
		lines = append(lines, "Go on without it.")
		if note := strings.TrimSpace(res.Note); note != "" {
			lines = append(lines, "The user's own words:\n\n"+note)
		}
		return strings.Join(lines, "\n")
	}
	return strings.Join(append(lines, "This is for your information and grants no permission by itself. Go on with your work. You may try the action again if you see that it hasn't run, and the user may be asked again."), "\n")
}

func clarifyAnswerText(title string, req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) string {
	var lines []string
	if title != "" {
		lines = append(lines, fmt.Sprintf("Decision for %q:", title))
	} else {
		lines = append(lines, "Decision:")
	}

	consumed := make(map[string]bool, len(req.Questions))
	answeredCount := 0
	for _, q := range req.Questions {
		vals := res.Answers[q.ID]
		consumed[q.ID] = true
		labels := q.Labels(vals)
		if len(labels) == 0 {
			continue
		}
		answeredCount++
		if len(req.Questions) == 1 {
			for _, lbl := range labels {
				lines = append(lines, "- "+lbl)
			}
		} else {
			prompt := strings.TrimSpace(q.Prompt)
			if prompt != "" {
				lines = append(lines, fmt.Sprintf("- %s: %s", prompt, strings.Join(labels, ", ")))
			} else {
				lines = append(lines, "- "+strings.Join(labels, ", "))
			}
		}
	}

	// Include any extra answer keys not matched to req.Questions (deterministic order).
	var extraKeys []string
	for k := range res.Answers {
		if !consumed[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	slices.Sort(extraKeys)
	for _, k := range extraKeys {
		var vals []string
		for _, raw := range res.Answers[k] {
			if v := strings.TrimSpace(raw); v != "" {
				vals = append(vals, v)
			}
		}
		if len(vals) == 0 {
			continue
		}
		answeredCount++
		if len(req.Questions) == 0 && len(extraKeys) == 1 {
			for _, v := range vals {
				lines = append(lines, "- "+v)
			}
		} else {
			lines = append(lines, fmt.Sprintf("- %s: %s", k, strings.Join(vals, ", ")))
		}
	}

	note := strings.TrimSpace(res.Note)
	if note != "" {
		if answeredCount == 0 {
			lines = append(lines, "- "+note)
		} else {
			lines = append(lines, "- Note: "+note)
		}
	} else if answeredCount == 0 {
		lines = append(lines, "- Confirmed")
	}
	return strings.Join(lines, "\n")
}
