package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// Action is something that a message offers, by the name that it shows.
type Action string

const (
	Copy            Action = "Copy"
	Edit            Action = "Edit"
	Retry           Action = "Retry"
	Fork            Action = "Fork here"
	PreviousVersion Action = "Previous version"
	NextVersion     Action = "Next version"
	AddToChat       Action = "Add to chat"
)

const messageTimeout = 20 * time.Second

// Actions returns what a message of the user or of the agent offers.
func Actions(st *state.AppState, threadID string, m protocol.Message) []Action {
	var out []Action
	text := strings.TrimSpace(m.Text) != ""
	if m.Role != protocol.RoleUser && timeline.Writes(st, threadID, m) {
		return nil // It would take half a reply.
	}
	if text {
		out = append(out, Copy)
	}
	if m.Role != protocol.RoleUser {
		if text {
			out = append(out, AddToChat)
		}
		return out
	}
	if state.IsPendingLaunchID(threadID) || !state.IsSavedMessageID(m.ID) {
		return out // The hub doesn't know it yet.
	}
	if out = append(out, Edit); endedBadly(st, threadID, m.ID) {
		out = append(out, Retry)
	}
	out = append(out, Fork)
	version, of := Version(m)
	if of > 1 && version > 1 {
		out = append(out, PreviousVersion)
	}
	if of > 1 && version < of {
		out = append(out, NextVersion)
	}
	return out
}

// endedBadly reports whether the chat rests after a turn that failed or was stopped or
// cut off, that the user's message id started it, and that nothing else in the chat
// offers to go on: neither the error, nor the notice of a restart or of a usage limit.
func endedBadly(st *state.AppState, threadID, id string) bool {
	th, ok := st.KnownThread(threadID)
	if !ok || !st.CanRetry(threadID) || th.Archived || th.Status == protocol.ThreadStatusError || th.LastRunCutOff != "" || th.ContinuesSoon || th.LastRunLimit != nil {
		return false
	}
	switch th.LastRunStatus {
	case protocol.RunStatusFailed, protocol.RunStatusInterrupted, protocol.RunStatusAborted:
	default:
		return false
	}
	// The last turn can be one that no message started, or another version's.
	starter, run, bad := "", "", false
	for _, m := range st.MessagesFor(threadID) {
		switch {
		case m.Role == protocol.RoleAssistant:
			bad = m.Status == "aborted" && m.RunID == run && !timeline.IsError(m)
		case m.Role == protocol.RoleUser && (m.RunID == "" || m.RunID != run): // Others were sent into the turn.
			starter, run, bad = m.ID, m.RunID, m.RunID != ""
		}
	}
	return bad && starter == id
}

// Version returns which version of a message shows, from 1, and how many there
// are.
func Version(m protocol.Message) (version, of int) {
	of = max(m.VersionCount, len(m.Versions))
	version = m.ActiveVersion
	if of > 1 {
		version = min(max(version, 1), of)
	}
	return version, of
}

// message returns the message id of a thread in the app's state, or nil if it
// isn't there or not saved.
func message(st *state.AppState, threadID, id string) *protocol.Message {
	msgs := st.ActiveMessages[threadID]
	if !state.IsSavedMessageID(id) {
		return nil
	}
	if i := slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == id }); i >= 0 {
		return &msgs[i]
	}
	return nil
}

// stillSending says why nothing was done with a message that isn't saved.
func stillSending(st *state.AppState) {
	st.PushToast(state.ToastInfo, "The message is still being sent", "Try again in a moment.")
}

// change calls the hub for what the app shows of a message already. Then it
// tells done, if given, what the hub says, and shows an error that done hasn't told. If the call fails, the message is again as it was, unless
// something else has changed it since. As was may not be what the hub has
// either, the messages are read again.
func change(st *state.AppState, run state.RunCall, timeout time.Duration, threadID string, was, shown protocol.Message, method string, params any, failed string, done func(err error) (told bool)) {
	st.Touch(state.DomainMessages)
	hub, run := st.OnHub(run)
	run(timeout, func(ctx context.Context) error {
		return hub.Call(ctx, method, params, nil)
	}, func(err error) {
		if err == nil {
			if done != nil {
				done(nil)
			}
			return
		}
		if m := message(st, threadID, was.ID); m != nil && m.UpdatedAt.Equal(shown.UpdatedAt) && m.ActiveVersion == shown.ActiveVersion {
			m.Text, m.Versions, m.VersionCount, m.ActiveVersion, m.UpdatedAt = was.Text, was.Versions, was.VersionCount, was.ActiveVersion, was.UpdatedAt
			st.Touch(state.DomainMessages)
		}
		st.ReadMessagesAgain(threadID)
		if done == nil || !done(err) {
			st.PushToast(state.ToastError, failed, errorText(err))
		}
	})
}

// SwitchVersion shows another version of a message.
func SwitchVersion(st *state.AppState, run state.RunCall, threadID, messageID string, to int) {
	m := message(st, threadID, messageID)
	if m == nil {
		return
	}
	if _, of := Version(*m); to < 1 || to > of {
		return
	}
	was := *m
	m.ActiveVersion = to
	if i := slices.IndexFunc(m.Versions, func(v protocol.MessageVersion) bool { return v.Index == to }); i >= 0 {
		m.Text = m.Versions[i].Text
	} else if len(m.Versions) >= to {
		m.Text = m.Versions[to-1].Text
	}
	m.UpdatedAt = time.Now()
	change(st, run, messageTimeout, threadID, was, *m, protocol.MethodMessageSwitchVer, protocol.MessageSwitchVersionParams{
		ThreadID: threadID, MessageID: messageID, Version: to,
	}, "Failed to switch version", nil)
}

// SendEdit sends the edit of a sent message that is in the message box of a thread:
// text, made of written, which is what the box holds. If the files changed since
// that message, it asks first whether they go back too.
func SendEdit(st *state.AppState, run state.RunCall, threadID string, written state.ComposerDraft, text string) {
	sendEdit(st, run, threadID, written, text, false)
}

func sendEdit(st *state.AppState, run state.RunCall, threadID string, written state.ComposerDraft, text string, changed bool) {
	messageID := st.EditedMessage(threadID)
	if messageID == "" || st.SavingEdit(threadID) {
		return
	}
	text = strings.TrimSpace(text)
	st.RollbackForEdit(threadID, messageID, changed, func(back *protocol.ThreadRollbackParams) {
		commandID, end := st.BeginSentEdit(threadID, messageID, text, written)
		if end == nil {
			return
		}
		EditMessage(st, run, protocol.MessageEditParams{
			CommandID: commandID, ThreadID: threadID, MessageID: messageID, Text: text, Rollback: back,
		}, func(err error) (told bool) {
			end(err == nil)
			if back != nil {
				st.ReadRollbackUndo(threadID)
			}
			var rpcErr *protocol.RPCError
			if back != nil && errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict {
				sendEdit(st, run, threadID, written, text, true)
				return true
			}
			return false
		})
	})
}

// EditMessage makes p.Text a new version of a message, which the agent answers. In
// the end done gets to know whether the hub took it. The message may be one that
// the app hasn't loaded.
func EditMessage(st *state.AppState, run state.RunCall, p protocol.MessageEditParams, done func(err error) (told bool)) {
	if !state.IsSavedMessageID(p.MessageID) {
		done(errors.New("the message isn't saved yet"))
		return
	}
	was := protocol.Message{ID: p.MessageID}
	shown := was
	if m := message(st, p.ThreadID, p.MessageID); m != nil {
		was = *m
		now := time.Now()
		if len(m.Versions) == 0 {
			m.Versions = []protocol.MessageVersion{{VersionID: "v1", Index: 1, Text: m.Text, CreatedAt: m.CreatedAt}}
		}
		next := len(m.Versions) + 1
		m.Versions = append(m.Versions, protocol.MessageVersion{VersionID: fmt.Sprintf("v%d", next), Index: next, Text: p.Text, CreatedAt: now})
		m.VersionCount, m.ActiveVersion = next, next
		m.Text, m.UpdatedAt = p.Text, now
		shown = *m
	}
	timeout := messageTimeout
	if p.Rollback != nil {
		timeout = state.RollbackTimeout
	}
	change(st, st.WaitForAccessPick(p.ThreadID, run), st.MessageTimeout(p.ThreadID, timeout), p.ThreadID, was, shown, protocol.MethodMessageEdit, p, "Failed to edit message", done)
}

// RetryMessage has the agent answer a message again, unless it is asked to
// already.
func RetryMessage(st *state.AppState, run state.RunCall, threadID, messageID string) {
	if !state.IsSavedMessageID(messageID) {
		stillSending(st)
		return
	}
	end := st.Retries.Begin(threadID)
	if end == nil {
		return
	}
	was := protocol.ThreadStatusIdle
	if th, ok := st.FindThread(threadID); ok && th != nil {
		was = th.Status
	}
	delete(st.ThreadErrors, threadID)
	st.Touch(state.DomainData)
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	hub, run := st.OnHub(st.WaitForAccessPick(threadID, run))
	run(st.MessageTimeout(threadID, messageTimeout), func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{ThreadID: threadID, MessageID: messageID}, nil)
	}, func(err error) {
		end()
		if err == nil {
			return
		}
		if th, ok := st.FindThread(threadID); ok && th.Status == protocol.ThreadStatusWorking && th.ActiveRunID == "" {
			st.SetThreadStatus(threadID, was)
		}
		if st.ThreadErrors == nil {
			st.ThreadErrors = make(map[string]string)
		}
		st.ThreadErrors[threadID] = errorText(err)
		st.Touch(state.DomainData)
		st.PushToast(state.ToastError, "Retry failed", errorText(err))
	})
}

// ForkThread copies a thread up to a message, or all of it without one, and
// opens the copy. If follow, when given, says no by then, a notice offers it.
func ForkThread(st *state.AppState, run state.RunCall, threadID, messageID string, open func(threadID string), follow func() bool) {
	if st == nil || threadID == "" {
		return
	}
	if messageID != "" && !state.IsSavedMessageID(messageID) {
		stillSending(st)
		return
	}
	var forked protocol.Thread
	hub, run := st.OnHub(run)
	run(messageTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadFork, protocol.ThreadForkParams{ThreadID: threadID, FromMessageID: messageID}, &forked)
	}, func(err error) {
		if err == nil && strings.TrimSpace(forked.ID) == "" {
			err = errors.New("daemon returned empty forked thread ID")
		}
		if err != nil {
			st.PushToast(state.ToastError, "Fork failed", errorText(err))
			return
		}
		st.UpsertThread(forked)
		title := forked.Title
		if title == "" {
			title = forked.ID
		}
		if follow == nil || follow() {
			open(forked.ID)
			st.PushToast(state.ToastSuccess, "Thread forked", title)
			return
		}
		epoch := st.HubEpoch()
		st.PushToastAction(state.ToastSuccess, "Thread forked", title, "Open", func() {
			if st.HubEpoch() == epoch { // The notice outlives a switch.
				open(forked.ID)
			}
		})
	})
}
