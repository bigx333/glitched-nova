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

	// SaveEdit is what sends an edited message.
	SaveEdit = "Save & Branch"
)

const messageTimeout = 20 * time.Second

// Actions returns what a message of the user or of the agent offers.
func Actions(threadID string, m protocol.Message) []Action {
	var out []Action
	text := strings.TrimSpace(m.Text) != ""
	if text {
		out = append(out, Copy)
	}
	if m.Role != protocol.RoleUser {
		if text {
			out = append(out, AddToChat)
		}
		return out
	}
	if !state.IsPendingLaunchID(threadID) {
		out = append(out, Edit, Retry, Fork)
	}
	version, of := Version(m)
	if of > 1 && version > 1 {
		out = append(out, PreviousVersion)
	}
	if of > 1 && version < of {
		out = append(out, NextVersion)
	}
	return out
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

// message returns the message id of a thread in the app's state, or nil.
func message(st *state.AppState, threadID, id string) *protocol.Message {
	msgs := st.ActiveMessages[threadID]
	if id == "" {
		return nil // The hub knows none without one.
	}
	if i := slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == id }); i >= 0 {
		return &msgs[i]
	}
	return nil
}

// change calls the hub for what the app shows of a message already. If the
// call fails, the message is again as it was.
func change(st *state.AppState, run state.RunCall, timeout time.Duration, threadID string, was protocol.Message, method string, params any, failed string) {
	st.Touch(state.DomainMessages)
	hub, run := st.OnHub(run)
	run(timeout, func(ctx context.Context) error {
		return hub.Call(ctx, method, params, nil)
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		if m := message(st, threadID, was.ID); m != nil {
			*m = was
			st.Touch(state.DomainMessages)
		}
		st.PushToast(state.ToastError, failed, err.Error())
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
	change(st, run, messageTimeout, threadID, was, protocol.MethodMessageSwitchVer, protocol.MessageSwitchVersionParams{
		ThreadID: threadID, MessageID: messageID, Version: to,
	}, "Failed to switch version")
}

// EditMessage makes text a new version of a message, which the agent answers.
// Without text it does nothing.
func EditMessage(st *state.AppState, run state.RunCall, threadID, messageID, text string) {
	text = strings.TrimSpace(text)
	m := message(st, threadID, messageID)
	if m == nil || text == "" {
		return
	}
	was := *m
	was.Versions = slices.Clone(m.Versions)
	now := time.Now()
	if len(m.Versions) == 0 {
		m.Versions = []protocol.MessageVersion{{VersionID: "v1", Index: 1, Text: m.Text, CreatedAt: m.CreatedAt}}
	}
	next := len(m.Versions) + 1
	m.Versions = append(m.Versions, protocol.MessageVersion{VersionID: fmt.Sprintf("v%d", next), Index: next, Text: text, CreatedAt: now})
	m.VersionCount, m.ActiveVersion = next, next
	m.Text, m.UpdatedAt = text, now
	change(st, run, st.MessageTimeout(threadID, messageTimeout), threadID, was, protocol.MethodMessageEdit, protocol.MessageEditParams{
		ThreadID: threadID, MessageID: messageID, Text: text,
	}, "Failed to edit message")
}

// RetryMessage has the agent answer a message again.
func RetryMessage(st *state.AppState, run state.RunCall, threadID, messageID string) {
	was := protocol.ThreadStatusIdle
	if th, ok := st.FindThread(threadID); ok && th != nil {
		was = th.Status
	}
	delete(st.ThreadErrors, threadID)
	st.Touch(state.DomainData)
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	hub, run := st.OnHub(run)
	run(st.MessageTimeout(threadID, messageTimeout), func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{ThreadID: threadID, MessageID: messageID}, nil)
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		if th, ok := st.FindThread(threadID); ok && th.Status == protocol.ThreadStatusWorking && th.ActiveRunID == "" {
			st.SetThreadStatus(threadID, was)
		}
		if st.ThreadErrors == nil {
			st.ThreadErrors = make(map[string]string)
		}
		st.ThreadErrors[threadID] = err.Error()
		st.Touch(state.DomainData)
		st.PushToast(state.ToastError, "Retry failed", err.Error())
	})
}

// ForkThread copies a thread up to a message, or all of it without one, and
// opens the copy. If follow, when given, says no by then, a notice offers it.
func ForkThread(st *state.AppState, run state.RunCall, threadID, messageID string, open func(threadID string), follow func() bool) {
	if st == nil || threadID == "" {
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
			st.PushToast(state.ToastError, "Fork failed", err.Error())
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
