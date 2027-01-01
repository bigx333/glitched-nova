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

// storeText stores the text of a reply, with others of its run that couldn't be
// stored before. It is kept until it is: whoever ends the run needs it, also if
// the session is gone.
func (e *Engine) storeText(ctx context.Context, runID string, msg protocol.Message) error {
	if e.beforeTextWrite != nil {
		e.beforeTextWrite()
	}
	if msg.ID != "" {
		e.keepUnstored(runID, msg)
	}
	return e.withUnstored(runID, func(texts []protocol.Message) error { return e.store.StoreTexts(ctx, texts) })
}

// keepUnstored keeps msg in place of its text from before.
func (e *Engine) keepUnstored(runID string, msg protocol.Message) {
	e.unstoredMu.Lock()
	defer e.unstoredMu.Unlock()
	if e.unstored == nil {
		e.unstored = make(map[string][]protocol.Message)
	}
	kept := e.unstored[runID]
	if i := slices.IndexFunc(kept, func(m protocol.Message) bool { return m.ID == msg.ID }); i < 0 {
		e.unstored[runID] = append(kept, msg)
	} else if msg.Status != "streaming" || kept[i].Status == "streaming" {
		kept[i] = msg
	}
}

// updateRunStatus stores how a run is, together with its texts that couldn't be
// stored before. So whoever ends a run, it is never over with an old text.
func (e *Engine) updateRunStatus(ctx context.Context, runID string, status protocol.RunStatus, providerSessionID, errMsg string, usage *protocol.TokenUsage, completedAt *time.Time) error {
	if status == protocol.RunStatusRunning { // They go with its next text.
		return e.store.UpdateRunStatus(ctx, runID, status, providerSessionID, errMsg, usage, completedAt)
	}
	update := store.RunUpdate{ID: runID, Status: status, ProviderSessionID: providerSessionID, Error: errMsg, Usage: usage, CompletedAt: completedAt}
	_, err := e.commitAndPublish(ctx, store.CommitRequest{RunUpdate: &update}, e.publishStored)
	return err
}

// withUnstored forgets the unstored texts of a run once save has stored them. It
// has the lock until then, so that no older text is written after a newer one. The
// database takes one write at a time anyway.
func (e *Engine) withUnstored(runID string, save func(texts []protocol.Message) error) error {
	e.unstoredMu.Lock()
	defer e.unstoredMu.Unlock()
	if err := save(e.unstored[runID]); err != nil {
		return err
	}
	delete(e.unstored, runID)
	return nil
}

// textUnstored also finds the last text of a removed session, or a message
// split off earlier in the turn. A fork can only copy what's in the store.
func (e *Engine) textUnstored(threadID string) bool {
	e.unstoredMu.Lock()
	defer e.unstoredMu.Unlock()
	for _, texts := range e.unstored {
		if len(texts) > 0 && texts[0].ThreadID == threadID {
			return true
		}
	}
	return false
}

func (e *Engine) retryingEnd(threadID string) bool {
	_, ok := e.unstoredEnds.Load(threadID)
	return ok
}

// endUnstored includes the checkpoint. Until the turn commits its capture,
// turnEnding covers it. Then the outbox does, also between attempts and
// after a restart. New input needn't wait for git, but rollback must.
func (e *Engine) endUnstored(threadID string) bool {
	if e.retryingEnd(threadID) {
		return true
	}
	if e.snapshots == nil {
		return false
	}
	if e.turnEnding(threadID) {
		return true
	}
	pending, err := e.store.EventSink().HasUnfinishedEffect(context.Background(), threadID, EffectCheckpointCapture)
	return err != nil || pending
}

const (
	storeRetry     = 100 * time.Millisecond // The first wait. Each is twice the one before.
	storeRetryMax  = time.Second            // Until the user hears of it.
	storeRetrySlow = 5 * time.Second        // From then on.
	storeTellAfter = 2 * time.Second
	storeTellAgain = 30 * time.Second // For apps that connect meanwhile. The others show it once.
)

// untilStored repeats save, which stores the end of a run, until it works: the
// disk may be full. The user hears of it, and the turn isn't over meanwhile, also
// if the agent's process is gone: hasActiveRun says so. Nobody else ends the run,
// so this goes on as long as the daemon. If it returns false, the daemon had to
// end first, and the run must not count as finished: the next start ends it as
// cut off.
func (e *Engine) untilStored(as *activeSession, runID string, save func() error) bool {
	stored := func(err error) bool { return err == nil || errors.Is(err, store.ErrNotFound) } // Its thread may be deleted.
	err := save()
	if stored(err) {
		return true
	}
	if _, held := e.unstoredEnds.LoadOrStore(as.threadID, nil); !held {
		defer e.unstoredEnds.Delete(as.threadID)
	}
	log.Printf("orchestrator: the end of run %s on thread %s was not stored, trying again: %v", runID, as.threadID, err)
	run, _ := e.store.GetRun(context.Background(), runID)
	unsent := run.Status == protocol.RunStatusStarting
	closing := e.closing
	began, told, until := time.Now(), time.Time{}, time.Time{}
	longest := storeRetryMax
	for wait := storeRetry; ; wait = min(2*wait, longest) {
		if errors.Is(err, store.ErrClosed) || !until.IsZero() && time.Now().After(until) {
			log.Printf("orchestrator: the end of run %s on thread %s was not stored: %v", runID, as.threadID, err)
			e.shutdownFailed.Store(true)
			return false
		}
		if time.Since(began) >= storeTellAfter && time.Since(told) >= storeTellAgain {
			told, longest = time.Now(), storeRetrySlow
			e.tellOfStoring(as, runID, unsent, err)
		}
		select {
		case <-time.After(wait):
		case <-closing:
			closing, wait, longest = nil, storeRetry, storeRetryMax
			until = time.Now().Add(e.lastTextLimit)
		}
		if err = save(); stored(err) {
			if !told.IsZero() {
				e.tellOfStoring(as, runID, unsent, nil)
			}
			return true
		}
	}
}

// tellOfStoring tells the apps that the end of a run can't be stored, or with no
// problem that it is now. unsent says that the agent never got the run's message. The
// database can't take the notification either.
func (e *Engine) tellOfStoring(as *activeSession, runID string, unsent bool, problem error) {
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
	if unsent {
		n.Title = "Nova didn't send a message"
		n.Body = fmt.Sprintf("The agent didn't get the last message in %s, and Nova can't save that yet: %v. The disk of the machine that the thread runs on may be full. Nova keeps trying. You can send the message again once there is space.", title, problem)
	}
	switch {
	case problem == nil && unsent:
		n.ID, n.Kind, n.Title, n.Body = "stored_"+runID, "info", "Nova can save again", fmt.Sprintf("The agent didn't get the last message in %s. You can send it again now.", title)
	case problem == nil:
		n.ID, n.Kind, n.Title, n.Body = "stored_"+runID, "info", "The reply is saved", fmt.Sprintf("Nova could save the last reply in %s now.", title)
	}
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind: protocol.DeltaNotification, ThreadID: as.threadID, RunID: runID, Timestamp: n.CreatedAt,
		Notification: &protocol.NotificationDelta{Notification: n},
	})
}
