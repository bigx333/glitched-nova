package orchestrator

import (
	"context"
	"errors"
	"slices"

	"glitched-nova/internal/protocol"
)

// askedNow are queued messages that the user wanted to interrupt a turn with, while
// the end of that turn couldn't be stored. They don't wait for a turn to complete.
type askedNow struct {
	ids   []string
	stops uint64 // The thread's stop count then. A later stop calls it off.
}

// sendsNext has a queued message start the thread's next turn, unless the thread was
// stopped since its stop count was stops. The caller holds the thread's lock.
func (e *Engine) sendsNext(threadID, itemID string, stops uint64) {
	if stops != e.threadStopEpoch(threadID) {
		return
	}
	asked := askedNow{stops: stops}
	if was, ok := e.askedNow.Load(threadID); ok && was.(askedNow).stops == asked.stops {
		asked.ids = slices.Clone(was.(askedNow).ids)
	}
	asked.ids = append(asked.ids, itemID)
	e.askedNow.Store(threadID, asked)
}

// askedNext takes the first of those messages, or returns nil. The others wait for
// that one's turn, like the rest of the queue. One that is being edited stays
// asked for, and goes out when that is over, see QueueEdit.
func (e *Engine) askedNext(threadID string, queue []protocol.QueuedMessage) *protocol.QueuedMessage {
	was, ok := e.askedNow.Load(threadID)
	if !ok {
		return nil
	}
	var next *protocol.QueuedMessage
	if was.(askedNow).stops == e.threadStopEpoch(threadID) {
		if i := slices.IndexFunc(queue, func(qm protocol.QueuedMessage) bool { return slices.Contains(was.(askedNow).ids, qm.ID) }); i >= 0 {
			next = &queue[i]
		}
	}
	if next == nil || next.EditID == "" {
		e.askedNow.Delete(threadID)
	}
	return next
}

// sendWhatWasAsked runs after a run's end is stored, see sendAskedLocked. Its callers may
// hold the thread's lock.
func (e *Engine) sendWhatWasAsked(threadID string) {
	e.workersWG.Go(func() { // Shutdown waits for it.
		defer e.threadLocks.Lock(threadID)()
		e.sendAskedLocked(context.Background(), threadID)
	})
}

// sendAskedLocked is what an interrupted turn does with the queue once its end is
// stored: only what was to interrupt it goes out. The rest waits for the user.
func (e *Engine) sendAskedLocked(ctx context.Context, threadID string) {
	if _, ok := e.askedNow.Load(threadID); !ok || e.closed.Load() {
		return
	}
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || thread.Archived || e.threadBusy(thread) {
		return
	}
	queue, err := e.store.ListQueuedMessages(ctx, threadID)
	if err != nil {
		return
	}
	if next := e.askedNext(threadID, queue); next != nil && next.EditID == "" {
		e.sendQueuedLocked(ctx, thread.ProjectID, *next)
	}
}

// endNotStored reports whether err is that of errEndNotStored.
func endNotStored(err error) bool {
	var refused *protocol.RPCError
	return errors.As(err, &refused) && refused.Code == protocol.ErrCodePrecondition && refused.Retryable
}
