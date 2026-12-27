package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A client that lost its connection sends a request again under the same
// command ID. Each command leaves a receipt when it is done; the second time
// it does nothing and answers from what the first one stored.

// receiptOf finds the receipt of an earlier call with this command ID, or nil.
// An ID that was used for something else is refused. Call it with the thread's
// lock held, before doing anything.
func (e *Engine) receiptOf(ctx context.Context, commandID, threadID string, types ...string) (*store.CommandReceipt, error) {
	if commandID == "" {
		return nil, nil
	}
	rec, err := e.store.EventSink().GetReceipt(ctx, commandID)
	if err != nil || rec == nil {
		return nil, err
	}
	if !slices.Contains(types, rec.CommandType) || (threadID != "" && rec.ThreadID != threadID) {
		return nil, fmt.Errorf("%w: command ID was used for another call (%s)", store.ErrInvalidInput, rec.CommandType)
	}
	return rec, nil
}

// RecordCommand leaves the receipt of a command that commits none itself.
func (e *Engine) RecordCommand(ctx context.Context, commandID, commandType, threadID string) error {
	if commandID == "" {
		return nil
	}
	_, err := e.store.EventSink().Commit(ctx, store.CommitRequest{
		CommandID: commandID, CommandType: commandType, ThreadID: threadID,
	})
	return err
}

// CreatedThread answers a repeated call that creates a thread. The returned
// unlock keeps a second call with the same ID waiting until this one is done.
// threadID is the thread the first call made, or "" if there was none.
func (e *Engine) CreatedThread(ctx context.Context, commandID, commandType string) (threadID string, unlock func(), err error) {
	if commandID == "" {
		return "", func() {}, nil
	}
	unlock = e.commandLocks.Lock(commandID)
	rec, err := e.receiptOf(ctx, commandID, "", commandType)
	if err != nil {
		unlock()
		return "", nil, err
	}
	if rec != nil {
		return rec.ThreadID, unlock, nil
	}
	return "", unlock, nil
}

// PromptCommandID is the command ID of the first prompt of a thread that the
// command commandID creates.
func PromptCommandID(commandID string) string {
	if commandID == "" {
		return ""
	}
	return commandID + ":prompt"
}

var sendReceiptTypes = []string{"message.send", "message.queue", "message.steer"}

// answerSendAgain gives what the first call with this receipt stored: one
// command at a time gets into a thread, so its message is the user's last one
// up to then.
func (e *Engine) answerSendAgain(ctx context.Context, rec *store.CommandReceipt, text string) (protocol.MessageSendResult, error) {
	if rec.CommandType == "message.queue" {
		items, err := e.store.ListQueuedMessages(ctx, rec.ThreadID)
		if err != nil {
			return protocol.MessageSendResult{}, err
		}
		for _, it := range items {
			if it.CreatedAt.Equal(rec.AcceptedAt) {
				return protocol.MessageSendResult{Queued: &it}, nil
			}
		}
		// It has been sent since.
		return e.sentMessage(ctx, rec.ThreadID, rec.AcceptedAt, strings.TrimSpace(text))
	}
	return e.sentMessage(ctx, rec.ThreadID, rec.AcceptedAt, "")
}

func (e *Engine) sentMessage(ctx context.Context, threadID string, at time.Time, laterText string) (protocol.MessageSendResult, error) {
	msg, err := e.store.UserMessageAround(ctx, threadID, at, laterText)
	if err != nil || msg == nil {
		return protocol.MessageSendResult{}, err
	}
	res := protocol.MessageSendResult{Message: msg}
	if msg.RunID != "" {
		if run, err := e.store.GetRun(ctx, msg.RunID); err == nil {
			res.Run = &run
		}
	}
	return res, nil
}
