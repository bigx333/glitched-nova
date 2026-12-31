package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// storeText stores the text of a reply, after those of its run that couldn't be
// stored before. One that is over is kept until it is: nothing else has all of it.
func (e *Engine) storeText(ctx context.Context, runID string, msg protocol.Message) error {
	if e.beforeTextWrite != nil {
		e.beforeTextWrite()
	}
	if msg.Status != "streaming" && msg.ID != "" {
		e.unstoredMu.Lock()
		if e.unstored == nil {
			e.unstored = make(map[string][]protocol.Message)
		}
		e.unstored[runID] = append(e.unstored[runID], msg)
		e.unstoredMu.Unlock()
	}
	return e.withUnstored(runID, func(texts []protocol.Message) error {
		if msg.Status == "streaming" {
			texts = append(texts, msg)
		}
		return e.store.StoreTexts(ctx, texts)
	})
}

// updateRunStatus stores how a run is, together with its texts that couldn't be
// stored before. So whoever ends a run, it is never over with an old text.
func (e *Engine) updateRunStatus(ctx context.Context, runID string, status protocol.RunStatus, providerSessionID, errMsg string, usage *protocol.TokenUsage, completedAt *time.Time) error {
	if status == protocol.RunStatusRunning { // They go with its next text.
		return e.store.UpdateRunStatus(ctx, runID, status, providerSessionID, errMsg, usage, completedAt)
	}
	return e.withUnstored(runID, func(texts []protocol.Message) error {
		return e.store.UpdateRunStatus(ctx, runID, status, providerSessionID, errMsg, usage, completedAt, texts...)
	})
}

// withUnstored forgets the unstored texts of a run once save has stored them.
func (e *Engine) withUnstored(runID string, save func(texts []protocol.Message) error) error {
	e.unstoredMu.Lock()
	texts := slices.Clone(e.unstored[runID])
	e.unstoredMu.Unlock()
	if err := save(slices.Clip(texts)); err != nil {
		return err
	}
	if len(texts) == 0 {
		return nil
	}
	e.unstoredMu.Lock()
	defer e.unstoredMu.Unlock()
	left := slices.DeleteFunc(e.unstored[runID], func(m protocol.Message) bool {
		return slices.ContainsFunc(texts, func(t protocol.Message) bool { return t.ID == m.ID })
	})
	if e.unstored[runID] = left; len(left) == 0 {
		delete(e.unstored, runID)
	}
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
