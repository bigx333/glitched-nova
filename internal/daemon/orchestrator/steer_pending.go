package orchestrator

import (
	"context"
	"log"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A user steer is held by the provider until its current step ends (Claude
// takes it at the next tool boundary). Until the provider takes it, message.list
// reports its user message as SteerPending so the UI can show that it waits. The steer stops pending when the provider confirms it,
// drops it, or it is re-sent another way (queue, fresh turn, InterruptSteer).
type steerMessage struct {
	threadID      string
	messageID     string
	text          string
	attachmentIDs []string
	startedBy     protocol.RunStarter
}

func (e *Engine) trackSteerMessage(steerID string, sm steerMessage) {
	e.steerMsgMu.Lock()
	defer e.steerMsgMu.Unlock()
	if e.steerMsgs == nil {
		e.steerMsgs = make(map[string]steerMessage)
	}
	e.steerMsgs[steerID] = sm
}

func (e *Engine) untrackSteerMessage(steerID string) {
	e.steerMsgMu.Lock()
	defer e.steerMsgMu.Unlock()
	delete(e.steerMsgs, steerID)
}

// clearSteerMessage marks steerID's user message as no longer pending.
func (e *Engine) clearSteerMessage(ctx context.Context, steerID string) {
	e.steerMsgMu.Lock()
	sm, ok := e.steerMsgs[steerID]
	delete(e.steerMsgs, steerID)
	e.steerMsgMu.Unlock()
	if ok {
		e.emitSteerMessageHint(ctx, sm)
	}
}

// clearSteerMessageUnlessLedgered clears steerID unless the thread's live
// session still holds it unconfirmed.
func (e *Engine) clearSteerMessageUnlessLedgered(ctx context.Context, threadID, steerID string) {
	if e.steerInLedger(threadID, steerID) {
		return
	}
	e.clearSteerMessage(ctx, steerID)
}

func (e *Engine) steerInLedger(threadID, steerID string) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	ctrl, closed := as.ctrl, as.closed
	as.mu.Unlock()
	if closed || ctrl == nil {
		return false
	}
	return slices.ContainsFunc(ctrl.PendingSteers(), func(st provider.RoutedSteer) bool { return st.ID == steerID })
}

func (e *Engine) emitSteerMessageHint(ctx context.Context, sm steerMessage) {
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintUpdate, sm.messageID, protocol.HintScopes{ThreadID: sm.threadID})
}

// MarkSteerPending sets SteerPending on msgs whose steer the provider has not
// taken yet.
func (e *Engine) MarkSteerPending(threadID string, msgs []protocol.Message) {
	e.steerMsgMu.Lock()
	pending := make(map[string]bool)
	for _, sm := range e.steerMsgs {
		if sm.threadID == threadID {
			pending[sm.messageID] = true
		}
	}
	e.steerMsgMu.Unlock()
	if len(pending) == 0 {
		return
	}
	for i := range msgs {
		if pending[msgs[i].ID] {
			msgs[i].SteerPending = true
		}
	}
}

// InterruptSteer delivers a pending steer now: it takes the steer back from
// the provider, interrupts the running turn and sends the steer's text as the
// next turn, reusing its user message. A steer the provider already took is
// left alone. StillPending reports a steer that is not in the provider's
// ledger yet, so nothing was interrupted and it still waits.
func (e *Engine) InterruptSteer(ctx context.Context, threadID, messageID string) (protocol.MessageInterruptSteerResult, error) {
	threadID = strings.TrimSpace(threadID)
	messageID = strings.TrimSpace(messageID)
	steerID, sm, ok := e.findSteerMessage(threadID, messageID)
	if !ok {
		return protocol.MessageInterruptSteerResult{}, nil
	}

	stops := e.threadStopEpoch(threadID)
	runID, taken := e.takeBackSteer(threadID, steerID)
	if !taken {
		// Either the provider took it (its confirmation clears the entry) or
		// the steer effect has not recorded it yet (the entry stays).
		_, _, still := e.findSteerMessage(threadID, messageID)
		if still {
			e.emitSteerMessageHint(ctx, sm)
		}
		return protocol.MessageInterruptSteerResult{StillPending: still}, nil
	}
	e.untrackSteerMessage(steerID)
	e.emitSteerMessageHint(ctx, sm)

	if e.isAnswerSteer(steerID) {
		e.takeBackAnswer(ctx, steerID, false)
		defer e.threadLocks.Lock(threadID)()
		res, err := e.deliverAnswersLocked(ctx, threadID, answerInterrupts)
		return protocol.MessageInterruptSteerResult{MessageSendResult: res}, err
	}
	send := e.interruptSteerSend
	if send == nil {
		send = func(ctx context.Context, threadID, text string, attIDs []string) (protocol.MessageSendResult, error) {
			return e.sendWithoutUserMessage(startedFor(ctx, sm.startedBy), threadID, text, attIDs, "interrupt", queuedMessageModeSteerRedispatch)
		}
	}
	res, err := send(ctx, threadID, sm.text, sm.attachmentIDs)
	if err != nil || (res.Run == nil && res.Queued == nil) {
		// Not delivered (send failed, or a no-op such as an archived thread):
		// hand the steer back so the message is not lost.
		pending := e.restoreSteer(ctx, threadID, steerID, runID, sm)
		if !pending && endNotStored(err) {
			defer e.threadLocks.Lock(threadID)()
			e.sendsNext(threadID, "qm_"+steerID, stops)
			e.sendAskedLocked(context.WithoutCancel(ctx), threadID) // The end may be stored by now.
		}
		return protocol.MessageInterruptSteerResult{StillPending: pending}, err
	}
	return protocol.MessageInterruptSteerResult{MessageSendResult: res}, nil
}

func (e *Engine) findSteerMessage(threadID, messageID string) (string, steerMessage, bool) {
	e.steerMsgMu.Lock()
	defer e.steerMsgMu.Unlock()
	for id, sm := range e.steerMsgs {
		if sm.threadID == threadID && sm.messageID == messageID {
			return id, sm, true
		}
	}
	return "", steerMessage{}, false
}

// takeBackSteer removes an unconfirmed steer from the session's ledger, so the
// interrupt that follows neither re-queues nor re-sends it, and returns the
// run it was steered into. It reports false when the steer is not in the
// ledger: the provider already confirmed or dropped it (the ledger hands each
// steer to exactly one of them), or the steer effect has not recorded it yet.
func (e *Engine) takeBackSteer(threadID, steerID string) (string, bool) {
	as := e.liveSession(threadID)
	if as == nil {
		return "", false
	}
	as.mu.Lock()
	ctrl, runID := as.ctrl, as.activeRunID
	as.mu.Unlock()
	if ctrl == nil {
		return "", false
	}
	if _, ok := ctrl.AckSteer(steerID); !ok {
		return "", false
	}
	as.takeLedgerNotification(steerID)
	e.disarmSteer(as, steerID)
	return runID, true
}

// restoreSteer gives back a steer InterruptSteer took but could not deliver.
// If the turn it was steered into still runs, nothing was interrupted, so the
// steer goes back into the ledger, still pending: the provider holds it until
// its next step. Otherwise the turn was stopped (Claude's interrupt cancels
// held steers) and the steer waits in the queue. It reports whether the steer
// is pending again.
func (e *Engine) restoreSteer(ctx context.Context, threadID, steerID, runID string, sm steerMessage) bool {
	if as := e.liveSession(threadID); as != nil && runID != "" {
		as.mu.Lock()
		ctrl, sameRun := as.ctrl, as.activeRunID == runID
		as.mu.Unlock()
		if ctrl != nil && sameRun {
			ctrl.RecordSteer(steerID, sm.text, e.resolveTurnAttachments(ctx, sm.attachmentIDs))
			e.armSteer(as, steerID, false)
			e.trackSteerMessage(steerID, sm)
			e.emitSteerMessageHint(ctx, sm)
			return true
		}
	}
	if err := e.enqueueSteerRedispatch(startedFor(ctx, sm.startedBy), threadID, steerID, sm.text, sm.attachmentIDs, queuedMessageModeSteerRedispatch); err != nil {
		log.Printf("orchestrator: restore interrupted steer %s for thread %s: %v", steerID, threadID, err)
	}
	e.emitSteerMessageHint(ctx, sm)
	return false
}

func (e *Engine) liveSession(threadID string) *activeSession {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return nil
	}
	as.mu.Lock()
	live := !as.closed && as.session != nil
	as.mu.Unlock()
	if !live {
		return nil
	}
	return as
}
