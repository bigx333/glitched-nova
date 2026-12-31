package chat

import (
	"context"
	"errors"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	// Continue is the button of CutOffNotice.
	Continue = "Continue"

	continueText = "Nova restarted while you were working, so your last turn was cut off. Check what is already done, then continue from there."
)

// CutOffNotice calls draw with what happened while a thread rests after a run that
// a restart of Nova ended. Nothing goes on by itself: the button that it draws
// calls ContinueCutOff.
func CutOffNotice(st *state.AppState, threadID string, draw func(text string)) {
	ui.DynamicOn(func() string {
		st.Track(state.DomainThreads, state.DomainData)
		th, ok := st.KnownThread(threadID)
		if !ok || !cutOff(*th) || th.Archived || !st.CanRetry(threadID) || st.PendingLaunch(threadID) != nil {
			return ""
		}
		if place := st.HostPlace(th.HostID); place.Elsewhere() {
			return "Nova restarted on " + place.NamedLabel() + " while the agent was working."
		}
		return "The hub restarted while the agent was working."
	}, func(text string) {
		if text != "" {
			draw(text)
		}
	})
}

func cutOff(th protocol.Thread) bool {
	return th.LastRunCutOff && th.LastRunStatus == protocol.RunStatusAborted
}

// ContinueCutOff asks the agent to go on, with a message like any other.
func ContinueCutOff(st *state.AppState, run state.RunCall, threadID string) {
	end := st.Retries.Begin(threadID)
	if end == nil {
		return
	}
	hub, run := st.OnHub(st.WaitForAccessPick(threadID, run))
	// It names no access or model: the hub goes by what the thread has.
	p := protocol.MessageSendParams{ThreadID: threadID, Text: continueText}
	run(st.MessageTimeout(threadID, messageTimeout), func(ctx context.Context) error {
		_, err := hub.SendMessage(ctx, p)
		if errors.Is(err, state.ErrBackendUnavailable) {
			return hub.Call(ctx, protocol.MethodMessageSend, p, nil)
		}
		return err
	}, func(err error) {
		end()
		if err != nil {
			st.PushToast(state.ToastError, "The agent couldn't continue", err.Error())
		}
	})
}
