package orchestrator

import (
	"context"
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
// to answer a steer it left unanswered.
const defaultFollowUpWindow = 90 * time.Second

// followUpTurn is a settled run waiting for the provider's follow-up turn.
// While one is armed the thread counts as busy: new input steers or queues
// instead of starting a turn that would take the follow-up's output.
type followUpTurn struct {
	runID   string
	steerID string
	// finish publishes the run's end (RunEnd, checkpoint, run-end hooks,
	// queue drain) if the follow-up never comes. Nil when the run had already
	// finished before the steer was written.
	finish func()
	timer  *time.Timer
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
		if as.followUp == nil && as.lastSettledRunID != "" && !as.closed {
			e.armFollowUpLocked(as, &followUpTurn{runID: as.lastSettledRunID, steerID: steerID})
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

// disarmSteer forgets a steer the provider rejected.
func (e *Engine) disarmSteer(as *activeSession, steerID string) {
	as.mu.Lock()
	if as.pendingSteerID == steerID {
		clearPendingSteerLocked(as)
	}
	var fu *followUpTurn
	if as.followUp != nil && as.followUp.steerID == steerID {
		fu = takeFollowUpLocked(as)
	}
	as.mu.Unlock()
	if fu != nil && fu.finish != nil {
		fu.finish()
	}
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

// takeFollowUpLocked disarms the session's follow-up. The caller runs its
// finish, if any, once as.mu is released.
func takeFollowUpLocked(as *activeSession) *followUpTurn {
	fu := as.followUp
	if fu == nil {
		return nil
	}
	as.followUp = nil
	if fu.timer != nil {
		fu.timer.Stop()
	}
	return fu
}

// finishFollowUp disarms the session's follow-up and finishes its run.
func (e *Engine) finishFollowUp(as *activeSession) {
	as.mu.Lock()
	fu := takeFollowUpLocked(as)
	as.mu.Unlock()
	if fu != nil && fu.finish != nil {
		fu.finish()
	}
}

func (e *Engine) expireFollowUp(as *activeSession, fu *followUpTurn) {
	as.mu.Lock()
	if as.followUp != fu {
		as.mu.Unlock()
		return
	}
	takeFollowUpLocked(as)
	as.mu.Unlock()
	if fu.finish != nil {
		fu.finish()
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
func (e *Engine) splitAtProviderMessageBoundary(ctx context.Context, as *activeSession, providerMsgID string, redactVals map[string]string) {
	if providerMsgID == "" {
		return
	}
	as.mu.Lock()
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
	if !split {
		markSteersAnsweredLocked(as, steerID)
		clearPendingSteerLocked(as)
	}
	as.mu.Unlock()
	if split {
		e.splitAssistantMessageAtSteer(ctx, as, steerID, redactVals)
	}
}

// splitAssistantMessageAtSteer completes the assistant message that was
// streaming when the provider consumed a steer and streams the rest of the run
// into a new message. A message nothing has streamed into yet is moved below
// the steer instead. Turn items keep the message ID they were opened with.
func (e *Engine) splitAssistantMessageAtSteer(ctx context.Context, as *activeSession, steerID string, redactVals map[string]string) {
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

	if as.assistantText.Len() == 0 && as.assistantReason.Len() == 0 && as.textRedactHeld == "" && as.reasonRedactHeld == "" && as.activeMsgItems == 0 {
		_, err := e.store.WriteTx(ctx, []sqlite.Statement{{
			SQL:  `UPDATE messages SET created_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{now.UnixNano(), now.UnixNano(), oldMsgID},
		}})
		as.mu.Unlock()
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
		as.mu.Unlock()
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
// answers it as a follow-up turn after that run settled. The output streams
// into a new assistant message, and the follow-up's own turn end settles the
// run again.
func (e *Engine) openFollowUpTurn(ctx context.Context, as *activeSession) {
	now := e.nowFn()
	as.mu.Lock()
	fu := as.followUp
	if fu == nil || as.activeRunID != "" || as.closed {
		as.mu.Unlock()
		return
	}
	takeFollowUpLocked(as)
	// The follow-up answers the steer; a confirmation arriving later must not
	// split the follow-up's reply.
	markSteersAnsweredLocked(as, fu.steerID)
	msg, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:        uuid.NewString(),
		ThreadID:  as.threadID,
		RunID:     fu.runID,
		Role:      protocol.RoleAssistant,
		Status:    "streaming",
		ModelID:   as.modelID,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		as.mu.Unlock()
		if fu.finish != nil {
			fu.finish()
		}
		return
	}
	var baseUsage *protocol.TokenUsage
	if run, rerr := e.store.GetRun(ctx, fu.runID); rerr == nil && run.Usage != nil {
		u := *run.Usage
		baseUsage = &u
	}
	turnID := uuid.NewString()
	as.activeRunID = fu.runID
	as.activeMessageID = msg.ID
	as.activeTurnID = turnID
	as.activeMsgItems = 0
	as.reopenBaseUsage = baseUsage
	as.assistantText.Reset()
	as.assistantReason.Reset()
	as.textRedactHeld = ""
	as.reasonRedactHeld = ""
	as.lastFlush = now
	as.latestUsage = nil
	as.lastProviderMsgID = ""
	clearPendingSteerLocked(as)
	as.openItems = make(map[string]*protocol.TurnItem)
	as.openRequests = make(map[string]protocol.RuntimeRequest)
	if as.ctrl != nil {
		as.ctrl.BeginTurn(turnID)
		as.ctrl.MarkTurnStarted(turnID)
	}
	providerSessionID := as.providerSessionID
	ordinal := as.turnOrdinal
	as.mu.Unlock()

	e.syncKeepAwake()
	e.ClearPromptSuggestion(as.threadID)
	_ = e.store.UpdateRunStatus(ctx, fu.runID, protocol.RunStatusRunning, providerSessionID, "", nil, nil)
	_ = e.store.UpdateThreadRuntimeState(ctx, as.threadID, protocol.ThreadStatusWorking, fu.runID, false)

	scopes := protocol.HintScopes{ThreadID: as.threadID, RunID: fu.runID}
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, scopes)
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, as.threadID, scopes)
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaRunStart,
		ThreadID:  as.threadID,
		RunID:     fu.runID,
		Timestamp: now,
		RunStart:  &protocol.RunStartDelta{RunID: fu.runID, Ordinal: ordinal, ProviderID: as.providerID, ModelID: as.modelID},
	})
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaTurnStart,
		ThreadID:  as.threadID,
		RunID:     fu.runID,
		Timestamp: now,
		TurnStart: &protocol.TurnStartDelta{TurnID: turnID, MessageID: msg.ID},
	})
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
