package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// QueueEdit edits a message that waits in a thread's queue. While an edit has it, it
// stays there and isn't sent, nor are those behind it when a turn ends. An app that
// goes away in the middle leaves it so: it shows as being edited, and the next edit
// takes it over.
func (e *Engine) QueueEdit(ctx context.Context, p protocol.MessageQueueEditParams) (protocol.MessageQueueEditResult, error) {
	const receipt = "message.queueEdit"
	var none protocol.MessageQueueEditResult
	if p.EditID == "" {
		return none, fmt.Errorf("%w: editId is required", store.ErrInvalidInput)
	}
	defer e.threadLocks.Lock(p.ThreadID)()

	saved, err := e.receiptOf(ctx, p.CommandID, p.ThreadID, receipt)
	if err != nil {
		return none, err
	}
	queue, err := e.store.ListQueuedMessages(ctx, p.ThreadID)
	if err != nil {
		return none, err
	}
	var item *protocol.QueuedMessage
	for i := range queue {
		if queue[i].ID == p.ItemID {
			item = &queue[i]
		}
	}
	if saved != nil {
		// The answer didn't reach the app. The message may have been sent since.
		if item == nil {
			item = &protocol.QueuedMessage{ID: p.ItemID, ThreadID: p.ThreadID, Text: p.Text}
		}
		return protocol.MessageQueueEditResult{Item: item}, nil
	}
	if item == nil {
		return e.goneFromQueue(ctx, p.ThreadID), nil
	}
	if item.Mode != "queue" {
		// Its message shows in the chat already, or isn't the user's.
		return none, fmt.Errorf("%w: this message can't be edited", store.ErrInvalidInput)
	}
	if p.Action != protocol.QueueEditBegin && item.EditID != p.EditID {
		return protocol.MessageQueueEditResult{Item: item, Taken: true}, nil
	}

	due := item.EditDue
	var change sqlite.Statement
	switch p.Action {
	case protocol.QueueEditBegin:
		item.EditID = p.EditID
		change = sqlite.Statement{SQL: `UPDATE queued_messages SET edit_id = ? WHERE id = ?`, Args: []any{p.EditID, item.ID}}
	case protocol.QueueEditSave:
		text := strings.TrimSpace(p.Text)
		if text == "" && len(item.Attachments) == 0 {
			return none, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
		}
		item.Text, item.EditID, item.EditDue = text, "", false
		change = sqlite.Statement{SQL: `UPDATE queued_messages SET text = ?, edit_id = '', edit_due = 0 WHERE id = ?`, Args: []any{text, item.ID}}
	case protocol.QueueEditCancel:
		item.EditID, item.EditDue = "", false
		change = sqlite.Statement{SQL: `UPDATE queued_messages SET edit_id = '', edit_due = 0 WHERE id = ?`, Args: []any{item.ID}}
	default:
		return none, fmt.Errorf("%w: unknown action %q", store.ErrInvalidInput, p.Action)
	}
	changes := []sqlite.Statement{change}
	if p.CommandID != "" {
		changes = append(changes, store.ReceiptOfChange(p.CommandID, p.ThreadID, receipt, e.nowFn()))
	}
	if done, err := e.store.WriteTx(ctx, changes); err != nil {
		return none, err
	} else if done[0].Changes == 0 {
		return e.goneFromQueue(ctx, p.ThreadID), nil // Its thread was deleted just now.
	}
	e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintUpdate, item.ID, protocol.HintScopes{ThreadID: p.ThreadID})
	if due && p.Action != protocol.QueueEditBegin {
		e.sendAfterEditLocked(context.WithoutCancel(ctx), p.ThreadID)
	} else if item.EditID == "" {
		e.sendAskedLocked(context.WithoutCancel(ctx), p.ThreadID)
	}
	return protocol.MessageQueueEditResult{Item: item}, nil
}

// goneFromQueue is the answer for a message that isn't queued anymore.
func (e *Engine) goneFromQueue(ctx context.Context, threadID string) protocol.MessageQueueEditResult {
	_, err := e.store.GetThread(ctx, threadID)
	return protocol.MessageQueueEditResult{ThreadGone: errors.Is(err, store.ErrNotFound)}
}

// sendAfterEditLocked goes on with a queue that an edit has held up since the last
// turn ended. While a turn runs, its end does that.
func (e *Engine) sendAfterEditLocked(ctx context.Context, threadID string) {
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || e.threadBusy(thread) || e.closed.Load() {
		return
	}
	queue, err := e.store.ListQueuedMessages(ctx, threadID)
	if err != nil {
		return
	}
	switch next := e.nextToSend(threadID, queue); {
	case next == nil:
	case next.EditID != "":
		e.holdForEdit(ctx, *next) // The next in turn is being edited too.
	default:
		e.sendQueuedLocked(ctx, thread.ProjectID, *next)
	}
}

// nextToSend is the message that goes out after a turn that completed, also if it is
// being edited, or nil.
func (e *Engine) nextToSend(threadID string, queue []protocol.QueuedMessage) *protocol.QueuedMessage {
	if asked := e.askedNext(threadID, queue); asked != nil {
		return asked
	}
	return nextQueued(queue)
}

// nextQueued is the message whose turn it is, also if it is being edited, or nil.
func nextQueued(queue []protocol.QueuedMessage) *protocol.QueuedMessage {
	if i := slices.IndexFunc(queue, func(qm protocol.QueuedMessage) bool { return !qm.Held }); i >= 0 {
		return &queue[i]
	}
	return nil
}

// holdForEdit notes that a turn ended and qm would be sent now, if no edit had it.
func (e *Engine) holdForEdit(ctx context.Context, qm protocol.QueuedMessage) {
	_, _ = e.store.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE queued_messages SET edit_due = 1 WHERE id = ?`, Args: []any{qm.ID}}})
}

// pauseEdited has the message that is being edited stay in the queue afterwards, as
// all of the queue does once the user stops the thread.
func pauseEdited(threadID string) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE queued_messages SET edit_due = 0 WHERE thread_id = ?`, Args: []any{threadID}}
}
