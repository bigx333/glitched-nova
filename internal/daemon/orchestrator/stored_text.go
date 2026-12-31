package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// storeText stores the text of a reply, after those that couldn't be stored
// before. One that is over is kept for the next time if it can't be: the session
// has nothing else of it. Callers have lockText.
func (e *Engine) storeText(ctx context.Context, as *activeSession, msg protocol.Message) error {
	if e.beforeTextWrite != nil {
		e.beforeTextWrite()
	}
	as.mu.Lock()
	if msg.Status != "streaming" && msg.ID != "" {
		as.unstored = append(as.unstored, msg)
	}
	texts := as.unstored
	as.mu.Unlock()
	if msg.Status == "streaming" {
		texts = append(texts[:len(texts):len(texts)], msg)
	}
	if err := e.store.StoreTexts(ctx, texts); err != nil {
		return err
	}
	as.mu.Lock()
	as.unstored = nil
	as.mu.Unlock()
	return nil
}

// endUnstored reports whether a turn of the thread is over, but its end can't be
// stored so far.
func (e *Engine) endUnstored(threadID string) bool {
	_, ok := e.unstoredEnds.Load(threadID)
	return ok
}

const (
	storeRetry     = 100 * time.Millisecond // The first wait. Each is twice the one before.
	storeRetryMax  = time.Second
	storeTellAfter = 2 * time.Second
	storeTellAgain = 30 * time.Second // For apps that connect meanwhile. The others show it once.
)

// untilStored repeats save, which stores the end of a run, until it works: the
// disk may be full. The user hears of it, and the turn isn't over meanwhile, also
// if the agent's process is gone: hasActiveRun says so. If
// it returns false, the session or the daemon had to end first, and the run must
// not count as finished: the next start of the daemon ends it as cut off.
func (e *Engine) untilStored(as *activeSession, runID string, save func() error) bool {
	stored := func(err error) bool { return err == nil || errors.Is(err, store.ErrNotFound) } // Its thread may be deleted.
	err := save()
	if stored(err) {
		return true
	}
	e.unstoredEnds.Store(as.threadID, true)
	defer e.unstoredEnds.Delete(as.threadID)
	var canceled <-chan struct{}
	if as.ctrl != nil {
		canceled = as.ctrl.Context().Done()
	}
	began, told, until := time.Now(), time.Time{}, time.Time{}
	for wait := storeRetry; ; wait = min(2*wait, storeRetryMax) {
		log.Printf("orchestrator: the end of run %s on thread %s was not stored: %v", runID, as.threadID, err)
		if until.IsZero() && e.closed.Load() {
			until = time.Now().Add(e.lastTextLimit)
		}
		if errors.Is(err, store.ErrClosed) || !until.IsZero() && time.Now().After(until) {
			return false
		}
		if time.Since(began) >= storeTellAfter && time.Since(told) >= storeTellAgain {
			told = time.Now()
			e.tellOfStoring(as, runID, err)
		}
		select {
		case <-time.After(wait):
		case <-canceled:
			canceled = nil
			if until.IsZero() {
				until = time.Now().Add(e.lastTextLimit)
			}
		}
		if err = save(); stored(err) {
			if !told.IsZero() {
				e.tellOfStoring(as, runID, nil)
			}
			return true
		}
	}
}

// tellOfStoring tells the apps that the end of a run can't be stored, or with no
// problem that it is now. The database can't take the notification either.
func (e *Engine) tellOfStoring(as *activeSession, runID string, problem error) {
	title := "a thread"
	th, err := e.store.GetThread(context.Background(), as.threadID)
	if errors.Is(err, store.ErrNotFound) {
		return // It is deleted.
	}
	if err == nil && strings.TrimSpace(th.Title) != "" {
		title = fmt.Sprintf("%q", strings.TrimSpace(th.Title))
	}
	n := protocol.NotificationItem{ID: "unstored_" + runID, Kind: "error", ThreadID: as.threadID, CreatedAt: e.nowFn(),
		Title: "Nova can't save a reply",
		Body: fmt.Sprintf("The last reply in %s isn't saved yet: %v. The disk of the machine that the thread runs on may be full. Nova keeps trying. If Nova restarts there first, the end of the reply is lost.",
			title, problem)}
	if problem == nil {
		n.ID, n.Kind, n.Title, n.Body = "stored_"+runID, "info", "The reply is saved", fmt.Sprintf("Nova could save the last reply in %s now.", title)
	}
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind: protocol.DeltaNotification, ThreadID: as.threadID, RunID: runID, Timestamp: n.CreatedAt,
		Notification: &protocol.NotificationDelta{Notification: n},
	})
}
