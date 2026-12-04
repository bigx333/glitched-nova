package orchestrator

import (
	"context"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A user steer is held by the provider until its current step ends (Claude
// takes it at the next tool boundary). Until the provider takes it, message.list
// reports its user message as SteerPending so the UI can show that it waits and
// offer to interrupt. The steer stops pending when the provider confirms it,
// drops it, or it is re-sent another way (queue, fresh turn, InterruptSteer).
type steerMessage struct {
	threadID      string
	messageID     string
	text          string
	attachmentIDs []string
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
// left alone.
func (e *Engine) InterruptSteer(ctx context.Context, threadID, messageID string) (protocol.MessageSendResult, error) {
	threadID = strings.TrimSpace(threadID)
	messageID = strings.TrimSpace(messageID)
	e.steerMsgMu.Lock()
	var (
		steerID string
		sm      steerMessage
	)
	for id, cand := range e.steerMsgs {
		if cand.threadID == threadID && cand.messageID == messageID {
			steerID, sm = id, cand
			break
		}
	}
	if steerID != "" {
		delete(e.steerMsgs, steerID)
	}
	e.steerMsgMu.Unlock()
	if steerID == "" {
		return protocol.MessageSendResult{}, nil
	}
	e.emitSteerMessageHint(ctx, sm)

	if !e.takeBackSteer(threadID, steerID) {
		return protocol.MessageSendResult{}, nil
	}
	return e.sendWithoutUserMessage(ctx, threadID, sm.text, sm.attachmentIDs, "interrupt", queuedMessageModeSteerRedispatch)
}

// takeBackSteer removes an unconfirmed steer from the session's ledger, so the
// interrupt that follows neither re-queues nor re-sends it. It reports false
// when the provider already confirmed or dropped the steer: the ledger hands
// each steer to exactly one of them.
func (e *Engine) takeBackSteer(threadID, steerID string) bool {
	e.sessionsMu.Lock()
	as := e.sessions[threadID]
	e.sessionsMu.Unlock()
	if as == nil {
		return false
	}
	as.mu.Lock()
	ctrl := as.ctrl
	as.mu.Unlock()
	if ctrl == nil {
		return false
	}
	if _, ok := ctrl.AckSteer(steerID); !ok {
		return false
	}
	as.takeLedgerNotification(steerID)
	e.disarmSteer(as, steerID)
	return true
}
