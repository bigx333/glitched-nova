package chat

import (
	"errors"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// Jump leads a chat on screen to the message that a link names.
type Jump struct {
	Thread  string
	History func() *History
	Row     func(messageID string) int // of a message, or -1; it is tracked
	Show    func(row int)
	// Loading reports whether earlier messages are on their way, and Older
	// asks for them.
	Loading func() bool
	Older   func()
}

// JumpNowhere is the Jump of a chat that shows no messages.
func JumpNowhere(threadID string, history func() *History) Jump {
	return Jump{
		Thread: threadID, History: history,
		Row:     func(string) int { return -1 },
		Loading: func() bool { return false },
		Older:   func() {},
	}
}

// Watch goes to the message asked for with AppState.JumpToMessage, now or later,
// and loads earlier messages until it is there.
func (j Jump) Watch(st *state.AppState) {
	c := ui.Current()
	ui.Effect(func() {
		st.Track(state.DomainNav, state.DomainConnection)
		st.TrackThreadMessages(j.Thread)
		if id := st.PendingMessageJumpFor(j.Thread); id != "" {
			_, _ = j.Row(id), j.Loading()
			c.Post(func() { j.step(st) })
		}
	})
}

// step does what is next for the message asked for. It runs a little after what
// called for it, and decides on nothing but how things are now.
func (j Jump) step(st *state.AppState) {
	id := st.PendingMessageJumpFor(j.Thread)
	if id == "" {
		return
	}
	if row := j.Row(id); row >= 0 {
		st.ClearPendingMessageJump(j.Thread)
		j.Show(row)
		return
	}
	history := j.History()
	if j.Loading() || !history.Settled() {
		return
	}
	if st.HasEarlierMessages(j.Thread) {
		j.Older()
		return
	}
	loaded := history.Loaded()
	if !loaded && st.Connection != state.ConnConnected {
		return // the hub may have it
	}
	// Not kept for later: the chat would jump while something else is read.
	st.ClearPendingMessageJump(j.Thread)
	switch {
	case loaded:
		st.PushToast(state.ToastInfo, "Message not found", "It isn't in this conversation any more, or another version of it is shown.")
	case history.copyErr != nil:
		st.PushToast(state.ToastError, "The message couldn't be looked for", "The machine of this chat is asleep, and the hub's copy couldn't be read: "+errorText(history.copyErr))
	default:
		st.PushToast(state.ToastInfo, "Message not found", "It isn't in the hub's copy of this chat. The rest is on its machine.")
	}
}

// OlderFailed says why earlier messages didn't load, and gives up the message
// that they were loaded for, unless they load once the app is back online.
func OlderFailed(st *state.AppState, threadID string, err error) {
	switch {
	case errors.Is(err, state.ErrOlderMessagesOffline):
		if st.Connection == state.ConnDisconnected { // else it is on its way back
			st.PushToast(state.ToastInfo, "Offline", err.Error())
		}
	case errors.Is(err, state.ErrOlderMessagesAsleep):
		st.ClearPendingMessageJump(threadID)
		st.PushToast(state.ToastInfo, "No earlier messages for now", err.Error())
	case err != nil:
		st.ClearPendingMessageJump(threadID) // or it would be asked for again and again
		st.PushToast(state.ToastError, "Earlier messages couldn't be loaded", err.Error())
	}
}
