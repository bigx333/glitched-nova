package chat

import (
	"errors"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// Jump leads a chat on screen to the message that a link names. A chat has one,
// whether it shows messages yet or not.
type Jump struct {
	Thread  string
	History func() *History
	Row     func(messageID string) int // of a message, or -1; it is tracked
	// Unfold shows the row of a message if a folded turn hides it, and reports
	// whether one did.
	Unfold func(messageID string) bool
	List   func() *JumpList // nil while the chat shows no messages; it is tracked
}

// JumpList is the list of messages on screen.
type JumpList struct {
	Show func(row int)
	// Loading reports whether earlier messages are on their way, and Older
	// asks for them.
	Loading func() bool
	Older   func()
	// OlderFor is Older for a search: done gets to know how it ended, rather
	// than the user if it failed.
	OlderFor func(done func(error))
}

// Watch goes to the message asked for with AppState.JumpToMessage, now or later,
// and loads earlier messages until it is there.
func (j Jump) Watch(st *state.AppState) {
	c := ui.Current()
	ui.Effect(func() {
		st.Track(state.DomainNav, state.DomainConnection)
		st.TrackThreadMessages(j.Thread)
		if id := st.PendingMessageJumpFor(j.Thread); id != "" {
			_ = j.Row(id)
			if list := j.List(); list != nil {
				_ = list.Loading()
			}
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
	row, list, history := j.Row(id), j.List(), j.History()
	if row < 0 && j.Unfold != nil && j.Unfold(id) {
		row = j.Row(id)
	}
	switch {
	case row >= 0 && list != nil:
		st.ClearPendingMessageJump(j.Thread)
		list.Show(row)
		return
	case row >= 0: // the list is about to come up with it
		return
	case list != nil && list.Loading() || !history.Settled():
		return
	case st.HasEarlierMessages(j.Thread):
		if list != nil {
			list.Older()
		}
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
// that they were loaded for, or "", unless the app is about to be back online.
// If another message is looked for by now, or none any more, the failure is of
// no interest: the jump asks again if it has to.
func OlderFailed(st *state.AppState, threadID, message string, err error) {
	if st.PendingMessageJumpFor(threadID) != message {
		return
	}
	switch {
	case errors.Is(err, state.ErrOlderMessagesOffline):
		if st.Connection == state.ConnDisconnected { // else it is on its way back
			st.ClearPendingMessageJump(threadID)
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
