package orchestrator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// notice tells the user something about the agent of as, once in a thread: its
// process ends and starts again without the user knowing. See protocol.PartNotice.
func (e *Engine) notice(ctx context.Context, as *activeSession, text string) {
	as.mu.Lock()
	runID := as.activeRunID
	as.mu.Unlock()
	e.Notice(ctx, as.threadID, runID, text)
}

// Notice tells the user something about a thread, once. See protocol.PartNotice.
func (e *Engine) Notice(ctx context.Context, threadID, runID, text string) {
	if text == "" {
		return
	}
	sum := sha256.Sum256([]byte(threadID + "\n" + text))
	id := fmt.Sprintf("msg_notice_%x", sum[:12])
	if _, err := e.store.GetMessage(ctx, id); !errors.Is(err, store.ErrNotFound) {
		return
	}
	e.insertNotice(ctx, threadID, runID, id, text)
}

func (e *Engine) insertNotice(ctx context.Context, threadID, runID, id, text string) {
	at := e.nowFn()
	msg, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:        id,
		ThreadID:  threadID,
		RunID:     runID,
		Role:      protocol.RoleSystem,
		Status:    "complete",
		Text:      text,
		Parts:     []protocol.ContentPart{{Type: protocol.PartNotice}},
		CreatedAt: at,
	})
	if err != nil {
		log.Printf("orchestrator: a notice was not saved on thread %s: %v", threadID, err)
		return
	}
	e.markItemInterleaved(threadID, runID, at)
	e.EmitHint(ctx, protocol.TableMessages, protocol.HintInsert, msg.ID, protocol.HintScopes{ThreadID: threadID, RunID: runID})
}

// poolNotices belongs to one run, even when the next run reuses its session.
// The first successful request establishes the starting side silently.
type poolNotices struct {
	runID          string
	shared         bool // last side the chat knows about
	previous, last time.Time
	pending        *time.Timer
	written        <-chan struct{} // closed once the last notice is saved and published
}

// PoolServed is called before a successful pooled response streams to the agent.
func (e *Engine) PoolServed(providerID, sessionID string, shared bool) {
	e.sessionsMu.Lock()
	for _, as := range e.sessions {
		if as.providerID != providerID || !strings.HasPrefix(as.poolSignature, "pooled:") {
			continue
		}
		as.mu.Lock()
		if as.closed || as.activeRunID == "" || as.providerSessionID != sessionID {
			as.mu.Unlock()
			continue
		}
		e.sessionsMu.Unlock()
		write := e.poolChangedLocked(as, shared)
		as.mu.Unlock()
		if write != nil {
			write()
		}
		return
	}
	e.sessionsMu.Unlock()
}

// Say both the switch and the return promptly. If the connection flaps
// again within five seconds, report only where it settles.
func (e *Engine) poolChangedLocked(as *activeSession, shared bool) func() {
	p, runID := &as.poolNotices, as.activeRunID
	if p.runID != runID {
		*p = poolNotices{runID: runID, shared: shared}
		return nil
	}
	if p.shared == shared {
		if p.pending != nil {
			p.pending.Stop()
			p.pending = nil
		}
		return nil
	}
	if p.pending != nil {
		return nil
	}
	now := e.nowFn()
	if wait := 5*time.Second - now.Sub(p.previous); wait > 0 {
		var timer *time.Timer
		timer = time.AfterFunc(wait, func() {
			as.mu.Lock()
			if as.closed || as.activeRunID != runID || p.pending != timer {
				as.mu.Unlock()
				return
			}
			write := e.recordPoolSwitchLocked(as, shared, e.nowFn())
			as.mu.Unlock()
			write()
		})
		p.pending = timer
		return nil
	}
	return e.recordPoolSwitchLocked(as, shared, now)
}

// Reserve the write in switch order under as.mu. Wait for the preceding
// notice and publish this one only after releasing the session lock.
func (e *Engine) recordPoolSwitchLocked(as *activeSession, shared bool, now time.Time) func() {
	p := &as.poolNotices
	p.previous, p.last = p.last, now
	p.shared, p.pending = shared, nil
	runID, previous := p.runID, p.written
	done := make(chan struct{})
	p.written = done
	return func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		e.poolNotice(as.threadID, runID, shared)
	}
}

func (e *Engine) poolNotice(threadID, runID string, shared bool) {
	ctx := context.Background()
	text := "Shared accounts are available. This chat now uses them."
	if !shared {
		text = "The shared accounts are unavailable. This chat continues with this machine's own accounts."
		if cfg, err := e.store.GetPoolConfig(ctx); err == nil && cfg.ParentMode == protocol.PoolParentIsolate {
			text = "Account sharing is off. This chat continues with this machine's own accounts."
		}
	}
	e.insertNotice(ctx, threadID, runID, "", text)
}
