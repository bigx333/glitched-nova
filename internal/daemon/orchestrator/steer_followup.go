package orchestrator

import (
	"context"
	"slices"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

// A steered user message is saved when it is sent, so the reply to it must
// stream into an assistant message created after it: messages sort by
// created_at. The reply starts either inside the running turn (the provider
// confirms the steer, or output arrives from a provider message that began
// after the steer was written) or, for Claude, as a follow-up turn after the
// provider already reported the turn done.

// defaultFollowUpWindow bounds how long a settled run waits for the provider
// to answer a steer it left unanswered. Claude starts the follow-up turn right
// after reporting the turn done.
const defaultFollowUpWindow = 15 * time.Second

// followUpTurn is a settled run waiting for the provider's follow-up turn.
// While one is armed the thread counts as busy: new input steers or queues
// instead of starting a turn that would take the follow-up's output.
type followUpTurn struct {
	// runID is the run to reopen; empty starts a new run (no user message)
	// because the run the steer was queued behind ended in an error, or
	// because the provider started the turn on its own.
	runID   string
	steerID string
	// startedBy tells whose the turn is: the user's once they steer into it.
	startedBy protocol.RunStarter
	// extraSteers were written while the follow-up was awaited. The provider
	// may answer them inside the follow-up or as turns of their own.
	extraSteers []string
	// finish publishes the run's end (RunEnd, run-end hooks and, with drain,
	// the queue drain) if the follow-up never comes. If it came and ended
	// without output, outcome and errMsg are its own: after an "error" the run
	// has failed, after "interrupted" it was interrupted. Nil when the run had
	// already finished before the steer was written.
	finish func(outcome, errMsg string, drain bool)
	// wait is the run held for background work that this turn goes on with.
	wait  *waitingRun
	timer *time.Timer
	// opening is set while openFollowUpTurn writes the reopened message: the
	// follow-up stays armed (the thread stays busy) but can no longer expire.
	opening bool
	// started is set once the provider confirms it started the follow-up
	// turn. That turn's own result (or Stop, exit, session death) finishes
	// the follow-up, so it no longer expires, however slow its first output.
	started bool
	// drainOnFinish is set by a taker that wants the queue drained but found
	// no finish yet; the settle still attaching it then drains.
	drainOnFinish bool
	// stopEpoch is the thread's stop epoch when a provider-started turn was
	// accepted, carried through both empty and output-producing completions.
	stopEpoch uint64
	// dequeued, when set, closes once finish's queue drain has taken the
	// next queued message, or right away when finish does not drain.
	dequeued chan struct{}
}

// armSteer records a steer about to be written to the provider. A steer
// written into a running turn waits for the reply's first output; one written
// after the turn settled waits for the provider's follow-up turn.
// Notifications get no message split, but their follow-up turn is still
// tracked.
func (e *Engine) armSteer(as *activeSession, steerID string, notification bool) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.splitSteers[steerID] {
		return
	}
	if notification {
		if as.notificationSteers == nil {
			as.notificationSteers = make(map[string]bool)
		}
		as.notificationSteers[steerID] = true
	}
	if as.activeRunID == "" {
		switch {
		case as.followUp != nil:
			as.followUp.extraSteers = append(as.followUp.extraSteers, steerID)
			if as.steersByLocked(steerID) == protocol.RunByUser { // Now, as a steer that is confirmed is forgotten.
				as.followUp.startedBy = protocol.RunByUser
			}
		case as.lastSettledRunID != "" && !as.closed:
			e.armFollowUpLocked(as, &followUpTurn{runID: as.lastSettledRunID, steerID: steerID, startedBy: as.steersByLocked(steerID)})
		}
		return
	}
	if as.pendingSteerID == "" {
		as.pendingSteerBaseMsg = as.lastProviderMsgID
	}
	as.pendingSteerID = steerID
	as.pendingSteerIDs = append(as.pendingSteerIDs, steerID)
	if !notification {
		as.pendingSteerSplit = true
	}
}

// disarmSteer forgets a steer the provider rejected. Other pending steers
// stay pending. When the steer held a settled run for its follow-up, that run
// finishes and drains the queue; the returned channel closes once the drain
// has taken the next queued message, so the caller queues the steer only
// behind it and the drain cannot send it. It is already closed otherwise.
func (e *Engine) disarmSteer(as *activeSession, steerID string) <-chan struct{} {
	dequeued := make(chan struct{})
	as.mu.Lock()
	removePendingSteerLocked(as, steerID)
	var fu *followUpTurn
	if cur := as.followUp; cur != nil {
		cur.extraSteers = slices.DeleteFunc(cur.extraSteers, func(id string) bool { return id == steerID })
		if cur.steerID == steerID {
			if len(cur.extraSteers) > 0 {
				cur.steerID, cur.extraSteers = cur.extraSteers[0], cur.extraSteers[1:]
			} else {
				fu = takeFollowUpLocked(as)
				fu.drainOnFinish = true
			}
		}
	}
	if fu == nil || fu.finish == nil {
		as.mu.Unlock()
		close(dequeued)
		return dequeued
	}
	fu.dequeued = dequeued
	as.mu.Unlock()
	fu.finish("settled", "", true)
	return dequeued
}

func removePendingSteerLocked(as *activeSession, steerID string) {
	as.pendingSteerIDs = slices.DeleteFunc(as.pendingSteerIDs, func(id string) bool { return id == steerID })
	if len(as.pendingSteerIDs) == 0 {
		clearPendingSteerLocked(as)
		return
	}
	as.pendingSteerID = as.pendingSteerIDs[len(as.pendingSteerIDs)-1]
	as.pendingSteerSplit = slices.ContainsFunc(as.pendingSteerIDs, func(id string) bool { return !as.notificationSteers[id] })
}

// markSteersAnsweredLocked records steerID and every pending steer as
// answered, so their confirmations don't split the reply again.
func markSteersAnsweredLocked(as *activeSession, steerID string) {
	if as.splitSteers == nil {
		as.splitSteers = make(map[string]bool)
	}
	as.splitSteers[steerID] = true
	for _, id := range as.pendingSteerIDs {
		as.splitSteers[id] = true
	}
}

func clearPendingSteerLocked(as *activeSession) {
	as.pendingSteerID = ""
	as.pendingSteerIDs = nil
	as.pendingSteerSplit = false
	as.pendingSteerBaseMsg = ""
}

// armFollowUpLocked arms fu, starting its expiry timer once it can finish.
func (e *Engine) armFollowUpLocked(as *activeSession, fu *followUpTurn) {
	as.followUp = fu
	fu.timer = time.AfterFunc(e.followUpWindow, func() { e.expireFollowUp(as, fu) })
}

// defaultProviderTurnWatchdog is long enough for any real turn's first
// output (retries, large contexts); it only catches a start no turn follows.
const defaultProviderTurnWatchdog = 10 * time.Minute

// armProviderTurnLocked awaits a turn the provider started while no run was
// active (Claude's system init after waking on a background task
// notification) as a follow-up that has started: the thread stays busy, so
// input steers into it and an interrupt waits for its result, and its first
// output opens the run. Only its result, a stop or the session's exit end it,
// so a turn with no output leaves no run behind. When that turn answers a
// steer only inferred as answered, it reopens the steer's run instead.
func (e *Engine) armProviderTurnLocked(as *activeSession, now time.Time) {
	epoch := e.noteTurnBegins(as.threadID)
	as.turnBeginsLocked()
	fu := &followUpTurn{started: true, stopEpoch: epoch, startedBy: protocol.RunByItself}
	if as.inferredSteerRunID != "" && as.inferredSteerRunID == as.lastSettledRunID && now.Sub(as.lastSettledAt) <= e.followUpWindow {
		fu.runID = as.lastSettledRunID
	}
	e.followWaitLocked(as, fu)
	as.runStopEpoch = epoch
	as.followUp = fu
	fu.timer = time.AfterFunc(e.turnStartWatch, func() {
		defer e.awaitChat(as.threadID)()
		as.mu.Lock()
		if as.followUp != fu || fu.opening {
			as.mu.Unlock()
			return
		}
		takeFollowUpLocked(as)
		as.mu.Unlock()
		if fu.finish != nil {
			fu.finish("settled", "", true)
			return
		}
		e.drainAfterProviderTurn(as, fu.stopEpoch)
	})
}

// takeFollowUpLocked disarms the session's follow-up. The caller runs its
// finish, if any, once as.mu is released.
func takeFollowUpLocked(as *activeSession) *followUpTurn {
	fu := as.followUp
	if fu == nil {
		return nil
	}
	as.followUp = nil
	if fu.wait != nil {
		fu.wait.ending = true
	}
	if fu.timer != nil {
		fu.timer.Stop()
	}
	return fu
}

// finishFollowUp disarms the session's follow-up and finishes its run,
// draining the queue only when drain is set. A follow-up turn that had started
// when the user stopped it was interrupted, though it said nothing yet.
func (e *Engine) finishFollowUp(as *activeSession, drain bool) {
	as.mu.Lock()
	fu, outcome := takeFollowUpLocked(as), "settled"
	if fu != nil && fu.started && as.stop != stopNothing {
		outcome = "interrupted"
	}
	as.mu.Unlock()
	if fu != nil && fu.finish != nil {
		fu.finish(outcome, "", drain)
	}
}

// finishThreadFollowUp finishes the follow-up a thread's live session waits
// for, without draining the queue.
func (e *Engine) finishThreadFollowUp(threadID string) {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as != nil {
		e.finishFollowUp(as, false)
	}
}

func (e *Engine) expireFollowUp(as *activeSession, fu *followUpTurn) {
	defer e.awaitChat(as.threadID)()
	as.mu.Lock()
	if as.followUp != fu || fu.opening || fu.started {
		as.mu.Unlock()
		return
	}
	takeFollowUpLocked(as)
	if fu.finish != nil && fu.wait == nil {
		// Keep the thread held through the first write, just as when
		// background work expires. The finish releases it before draining.
		fu.wait = &waitingRun{runID: fu.runID, ending: true}
		as.held = fu.wait
	}
	drain := !as.closed && !e.closed.Load()
	as.mu.Unlock()
	if fu.finish != nil {
		fu.finish("settled", "", drain)
	}
}

func (e *Engine) followUpPending(threadID string) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.followUp != nil
}

// splitAtProviderMessageBoundary marks a pending steer answered once output
// arrives from a provider message other than the one streaming when the steer
// was written, and splits the reply out for a user steer.
// Output in the middle of a block is no boundary, whatever message it names: a
// subagent in the background brings messages of its own.
func (e *Engine) splitAtProviderMessageBoundary(ctx context.Context, as *activeSession, providerMsgID string, out output, redactVals map[string]string) {
	if providerMsgID == "" {
		return
	}
	as.mu.Lock()
	if as.midBlockLocked(out) {
		as.mu.Unlock()
		return
	}
	as.lastProviderMsgID = providerMsgID
	if as.pendingSteerID == "" || as.activeRunID == "" {
		as.mu.Unlock()
		return
	}
	if as.pendingSteerBaseMsg == "" {
		as.pendingSteerBaseMsg = providerMsgID
	}
	if providerMsgID == as.pendingSteerBaseMsg {
		as.mu.Unlock()
		return
	}
	steerID, split := as.pendingSteerID, as.pendingSteerSplit
	// Without a confirmation this is only a guess: the new message may have
	// been in flight before the steer arrived. Let run-less output after the
	// run settles reopen it.
	as.inferredSteerRunID = as.activeRunID
	as.inferredSteerIDs = append(as.inferredSteerIDs, as.pendingSteerIDs...)
	if !split {
		markSteersAnsweredLocked(as, steerID)
		clearPendingSteerLocked(as)
	}
	as.streamingBlock = "" // It ended with its message.
	as.mu.Unlock()
	if split {
		e.splitAssistantMessageAtSteer(ctx, as, steerID, true, redactVals)
	}
}

// splitAssistantMessageAtSteer completes the assistant message that was
// streaming when the provider consumed a steer and streams the rest of the run
// into a new message. A message nothing has streamed into yet is moved below
// the steer instead. Unless blockEnded, a block that streams, or whose held tail
// may start a secret, leaves the split to splitAfterInterleavedItem, which lets
// the block finish. Turn items keep the message ID they were opened with.
func (e *Engine) splitAssistantMessageAtSteer(ctx context.Context, as *activeSession, steerID string, blockEnded bool, redactVals map[string]string) {
	now := e.nowFn()
	as.mu.Lock()
	runID, oldMsgID := as.activeRunID, as.activeMessageID
	notificationOnly := as.notificationSteers[steerID] && !as.pendingSteerSplit
	if notificationOnly || runID == "" || oldMsgID == "" || as.splitSteers[steerID] {
		if as.pendingSteerID == steerID && !as.pendingSteerSplit {
			clearPendingSteerLocked(as)
		}
		as.mu.Unlock()
		return
	}
	// Steers still pending are answered by the same reply.
	markSteersAnsweredLocked(as, steerID)
	clearPendingSteerLocked(as)
	if !blockEnded && (as.streamingBlock != "" || as.textBlocks.block != "" && as.textRedactHeld != "") {
		as.splitBeforeOutput = true
		if now.After(as.interleavedAt) {
			as.interleavedAt = now
		}
		as.mu.Unlock()
		return
	}
	empty := as.assistantText.Len() == 0 && as.assistantReason.Len() == 0 && as.textRedactHeld == "" && as.reasonRedactHeld == "" && as.activeMsgItems == 0
	as.mu.Unlock()

	if empty {
		_, err := e.store.WriteTx(ctx, []sqlite.Statement{{
			SQL:  `UPDATE messages SET created_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{now.UnixNano(), now.UnixNano(), oldMsgID},
		}})
		if err == nil {
			e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, oldMsgID, protocol.HintScopes{ThreadID: as.threadID, RunID: runID})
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
	stored := as.lockText()
	defer stored()
	as.mu.Lock()
	if as.activeRunID != runID || as.activeMessageID != oldMsgID {
		// The turn settled meanwhile; the reply has nowhere to go.
		as.mu.Unlock()
		e.deleteUnusedMessage(ctx, as.threadID, runID, newMsg.ID)
		return
	}
	var trailingText, trailingReason string
	if as.textRedactHeld != "" {
		trailingText = secrets.Redact(as.textRedactHeld, redactVals)
		as.assistantText.WriteString(trailingText)
		as.textRedactHeld = ""
	}
	if as.reasonRedactHeld != "" {
		trailingReason = secrets.Redact(as.reasonRedactHeld, redactVals)
		as.assistantReason.WriteString(trailingReason)
		as.reasonRedactHeld = ""
	}
	textSnap := as.assistantText.String()
	reasonSnap, thoughts := as.assistantReason.String(), as.thoughts
	as.activeMessageID = newMsg.ID
	as.activeMsgItems = 0
	as.splitBeforeOutput = false
	as.interleavedAt = time.Time{}
	as.assistantText.Reset()
	as.thoughts, as.textBlockAt = nil, 0
	as.answerAt, as.toolSinceText = 0, false
	as.assistantReason.Reset()
	as.lastFlush = now
	as.mu.Unlock()

	if len(redactVals) > 0 {
		textSnap = secrets.Redact(textSnap, redactVals)
		reasonSnap = secrets.Redact(reasonSnap, redactVals)
	}
	_ = e.flushAssistantMessage(ctx, as, runID, oldMsgID, "complete", textSnap, reasonSnap, thoughts, nil)
	stored()
	if trailingReason != "" {
		e.hub.PublishDelta(protocol.DeltaEvent{
			Kind:      protocol.DeltaReasoningDelta,
			ThreadID:  as.threadID,
			RunID:     runID,
			Timestamp: now,
			Reasoning: &protocol.ReasoningDelta{MessageID: oldMsgID, Delta: trailingReason, Done: true},
		})
	}
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaTextDelta,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		Text:      &protocol.TextDelta{MessageID: oldMsgID, Delta: trailingText, Done: true},
	})
	scopes := protocol.HintScopes{ThreadID: as.threadID, RunID: runID}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, oldMsgID, scopes)
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, newMsg.ID, scopes)
}

// openFollowUpTurn reopens the run a steer was sent into when the provider
// answers it as a follow-up turn after that run settled, or opens a new run
// for a turn the provider started on its own. The output streams into a new
// assistant message, and the turn's own end settles the run.
func (e *Engine) openFollowUpTurn(ctx context.Context, as *activeSession) {
	now := e.nowFn()
	as.mu.Lock()
	if as.activeRunID != "" || as.closed {
		as.mu.Unlock()
		return
	}
	fu := as.followUp
	if fu == nil && as.inferredSteerRunID != "" && as.inferredSteerRunID == as.lastSettledRunID && now.Sub(as.lastSettledAt) <= e.followUpWindow {
		// A steer answered by inference alone was in fact answered by this
		// follow-up turn. The run had already finished, so there is no finish.
		fu = &followUpTurn{runID: as.lastSettledRunID}
		as.followUp = fu
	}
	if fu == nil || fu.opening {
		as.mu.Unlock()
		return
	}
	as.inferredSteerRunID = ""
	as.inferredSteerIDs = nil
	// Keep the follow-up armed while the message is written, so the thread
	// stays busy and new input can't start a turn that would take this output.
	fu.opening = true
	if fu.timer != nil {
		fu.timer.Stop()
	}
	// The follow-up answers the steer; a confirmation arriving later must not
	// split the follow-up's reply.
	markSteersAnsweredLocked(as, fu.steerID)
	by := fu.startedBy
	as.mu.Unlock()

	// A follow-up after an errored run streams into a new run; it is deleted
	// again if another path takes the follow-up before the reopen.
	runID, newRunOrdinal := fu.runID, 0
	if runID == "" {
		run, err := e.createFollowUpRun(ctx, as, by)
		if err != nil {
			e.finishFollowUpIfArmed(as, fu, true)
			return
		}
		runID, newRunOrdinal = run.ID, run.Ordinal
	} else {
		e.joinRun(ctx, by, runID)
	}

	msg, err := e.store.CreateMessage(ctx, protocol.Message{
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
		if newRunOrdinal > 0 {
			e.deleteUnusedRun(ctx, runID)
		}
		e.finishFollowUpIfArmed(as, fu, true)
		return
	}
	var baseUsage *protocol.TokenUsage
	if run, rerr := e.store.GetRun(ctx, runID); rerr == nil && run.Usage != nil {
		u := *run.Usage
		baseUsage = &u
	}
	turnID := uuid.NewString()
	if e.beforeFollowUpReopen != nil {
		e.beforeFollowUpReopen()
	}

	as.mu.Lock()
	if as.followUp != fu || as.activeRunID != "" || as.closed {
		// A new turn, a stop or the session's exit took the follow-up (and
		// finished its run) meanwhile.
		as.mu.Unlock()
		e.deleteUnusedMessage(ctx, as.threadID, runID, msg.ID)
		if newRunOrdinal > 0 {
			e.deleteUnusedRun(ctx, runID)
		}
		e.finishFollowUpIfArmed(as, fu, false)
		return
	}
	takeFollowUpLocked(as)
	held := as.held
	if as.waiting != nil && as.waiting.runID == runID {
		takeWaitLocked(as) // It goes on, and is settled again.
	}
	if newRunOrdinal > 0 {
		as.turnOrdinal = newRunOrdinal
	}
	as.activeRunID = runID
	as.activeMessageID = msg.ID
	as.activeTurnID = turnID
	if fu.started {
		as.runStopEpoch = fu.stopEpoch
	}
	as.activeMsgItems = 0
	as.streamingBlock = ""
	as.splitBeforeOutput = false
	as.interleavedAt = time.Time{}
	as.reopenBaseUsage = baseUsage
	as.assistantText.Reset()
	as.thoughts, as.textBlockAt = nil, 0
	as.answerAt, as.toolSinceText = 0, false
	as.assistantReason.Reset()
	as.textRedactHeld = ""
	as.reasonRedactHeld = ""
	as.lastFlush = now
	as.latestUsage = nil
	as.lastProviderMsgID = ""
	clearPendingSteerLocked(as)
	// Steers written while the follow-up was awaited may be answered later in
	// it, or by turns of their own.
	for _, id := range fu.extraSteers {
		as.pendingSteerID = id
		as.pendingSteerIDs = append(as.pendingSteerIDs, id)
		if !as.notificationSteers[id] {
			as.pendingSteerSplit = true
		}
	}
	as.dropOpenItemsLocked()
	as.openRequests = make(map[string]protocol.RuntimeRequest)
	if as.ctrl != nil {
		as.ctrl.BeginTurn(turnID)
		as.ctrl.MarkTurnStarted(turnID)
	}
	providerSessionID := as.providerSessionID
	if as.isolatedWorktree || as.replaces != "" {
		providerSessionID = ""
	}
	ordinal := as.turnOrdinal
	as.mu.Unlock()

	e.syncKeepAwake()
	e.ClearPromptSuggestion(as.threadID)
	_ = e.store.ReopenRun(ctx, runID)
	_ = e.updateRunStatus(ctx, runID, protocol.RunStatusRunning, providerSessionID, "", nil, nil)
	// Not if a message has begun another run meanwhile: its turn takes over.
	_ = e.store.UpdateThreadRuntimeStateIfRun(ctx, as.threadID, runID, protocol.ThreadStatusWorking, runID, false)
	if held != nil && held.runID == runID {
		as.release(held)
	}

	scopes := protocol.HintScopes{ThreadID: as.threadID, RunID: runID}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, scopes)
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, as.threadID, scopes)
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaRunStart,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		RunStart:  &protocol.RunStartDelta{RunID: runID, Ordinal: ordinal, ProviderID: as.providerID, ModelID: as.modelID},
	})
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaTurnStart,
		ThreadID:  as.threadID,
		RunID:     runID,
		Timestamp: now,
		TurnStart: &protocol.TurnStartDelta{TurnID: turnID, MessageID: msg.ID},
	})
}

// finishFollowUpIfArmed finishes fu if it is still the session's follow-up.
func (e *Engine) finishFollowUpIfArmed(as *activeSession, fu *followUpTurn, drain bool) {
	as.mu.Lock()
	armed := as.followUp == fu
	if armed {
		takeFollowUpLocked(as)
	}
	as.mu.Unlock()
	if armed && fu.finish != nil {
		fu.finish("settled", "", drain)
	}
}

// noteSteerConfirmed drops the late-reopen allowance when the provider
// confirms, inside the run, a steer whose answer was only inferred: it was
// answered in that run after all.
func (e *Engine) noteSteerConfirmed(as *activeSession, steerID string) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.inferredSteerRunID != "" && as.activeRunID == as.inferredSteerRunID && slices.Contains(as.inferredSteerIDs, steerID) {
		as.inferredSteerRunID = ""
		as.inferredSteerIDs = nil
	}
}

// deleteUnusedMessage removes an assistant message created for output that
// went elsewhere before anything streamed into it, and tells clients.
func (e *Engine) deleteUnusedMessage(ctx context.Context, threadID, runID, msgID string) {
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM messages WHERE id = ?`, Args: []any{msgID}}}); err != nil {
		return
	}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintDelete, msgID, protocol.HintScopes{ThreadID: threadID, RunID: runID})
}

func addTokenUsage(a, b *protocol.TokenUsage) *protocol.TokenUsage {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &protocol.TokenUsage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens + b.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
		ReasoningTokens:  a.ReasoningTokens + b.ReasoningTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
		EstimatedCostUSD: a.EstimatedCostUSD + b.EstimatedCostUSD,
	}
}
