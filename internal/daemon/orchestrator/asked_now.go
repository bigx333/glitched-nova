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

// sendsNext has a queued message start the thread's next turn. The caller holds the
// thread's lock.
func (e *Engine) sendsNext(threadID, itemID string) {
	asked := askedNow{stops: e.threadStopEpoch(threadID)}
	if was, ok := e.askedNow.Load(threadID); ok && was.(askedNow).stops == asked.stops {
		asked.ids = slices.Clone(was.(askedNow).ids)
	}
	asked.ids = append(asked.ids, itemID)
	e.askedNow.Store(threadID, asked)
}

// askedNext takes the first of those messages, or returns nil. The others wait for
// that one's turn, like the rest of the queue.
func (e *Engine) askedNext(threadID string, queue []protocol.QueuedMessage) *protocol.QueuedMessage {
	was, ok := e.askedNow.LoadAndDelete(threadID)
	if !ok || was.(askedNow).stops != e.threadStopEpoch(threadID) {
		return nil
	}
	if i := slices.IndexFunc(queue, func(qm protocol.QueuedMessage) bool { return slices.Contains(was.(askedNow).ids, qm.ID) }); i >= 0 {
		return &queue[i]
	}
	return nil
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
	queue, _ := e.store.ListQueuedMessages(ctx, threadID)
	switch next := e.askedNext(threadID, queue); {
	case next == nil:
	case next.EditID != "":
		e.holdForEdit(ctx, *next)
	default:
		e.sendQueuedLocked(ctx, thread.ProjectID, *next)
	}
}

// endNotStored reports whether err is that of errEndNotStored.
func endNotStored(err error) bool {
	var refused *protocol.RPCError
	return errors.As(err, &refused) && refused.Code == protocol.ErrCodePrecondition && refused.Retryable
}
