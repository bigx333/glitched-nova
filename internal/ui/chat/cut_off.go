package chat

import (
	"context"
	"errors"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Continue is the button of CutOffNotice.
const Continue = "Continue"

// ContinuesSoon ends a notice while a chat is about to go on by itself.
const ContinuesSoon = " This chat continues soon."

// StoppedLabel says under an answer that didn't end why, or is empty.
func StoppedLabel(m protocol.Message) string {
	switch {
	case m.Status != "aborted":
		return ""
	case m.CutOff:
		return "Cut off by a restart"
	}
	return "Stopped"
}

// CutOffNotice calls draw with what happened while a thread rests after a run that
// a restart of Nova ended. If it doesn't go on by itself, draw adds a button that calls
// ContinueCutOff.
func CutOffNotice(st *state.AppState, threadID string, draw func(text string, button bool)) {
	type notice struct {
		text   string
		button bool
	}
	ui.DynamicOn(func() notice {
		st.Track(state.DomainThreads, state.DomainData)
		th, ok := st.KnownThread(threadID)
		if !ok || !cutOff(*th) && !th.ContinuesSoon || th.Archived || !st.CanRetry(threadID) || st.PendingLaunch(threadID) != nil {
			return notice{}
		}
		n := notice{text: "The hub restarted", button: !th.ContinuesSoon}
		if place := st.HostPlace(th.HostID); place.Elsewhere() {
			n.text = "Nova restarted on " + place.NamedLabel()
		}
		if th.LastRunUnsent {
			n.text += " before the agent could begin."
		} else {
			n.text += " while the agent was working."
		}
		if th.ContinuesSoon {
			n.text += ContinuesSoon
		}
		return n
	}, func(n notice) {
		if n.text != "" {
			draw(n.text, n.button)
		}
	})
}

func cutOff(th protocol.Thread) bool {
	return th.LastRunCutOff != "" && th.LastRunStatus == protocol.RunStatusAborted
}

// ContinueCutOff asks the agent to go on, with a message like any other.
func ContinueCutOff(st *state.AppState, run state.RunCall, threadID string) {
	th, ok := st.KnownThread(threadID)
	if !ok || !cutOff(*th) {
		return
	}
	goOn(st, run, threadID, th.LastRunCutOff, protocol.ContinuePrompt, func(th *protocol.Thread, cut string) {
		if th.LastRunCutOff == cut { // The message can wait in the queue, without a run.
			th.LastRunCutOff = ""
		}
	})
}

// goOn sends prompt to have the run last go on, once, and has done note that in the
// app's copies of the thread.
func goOn(st *state.AppState, run state.RunCall, threadID, last, prompt string, done func(th *protocol.Thread, last string)) {
	end := st.Retries.Begin(threadID)
	if end == nil {
		return
	}
	hub, run := st.OnHub(st.WaitForAccessPick(threadID, run))
	// It names no access or model: the hub goes by what the thread has.
	p := protocol.MessageSendParams{ThreadID: threadID, Text: prompt, CommandID: protocol.ContinueID(last), AfterRun: last}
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
			return
		}
		st.UpdateThreadCopies(threadID, func(th *protocol.Thread) { done(th, last) })
	})
}
