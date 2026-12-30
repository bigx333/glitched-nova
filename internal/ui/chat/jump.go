package chat

import (
	"errors"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// Jump leads a chat on screen to the message that a link names.
type Jump struct {
	Thread string
	Row    func(messageID string) int // of a message, or -1; it is tracked
	Show   func(row int)
	Loaded func() bool // whether the latest messages are here
	// Loading reports whether earlier messages are on their way, and Older
	// asks for them.
	Loading func() bool
	Older   func()
}

// Watch goes to the message asked for with AppState.JumpToMessage, now or later,
// and loads earlier messages until it is there.
func (j Jump) Watch(st *state.AppState) {
	c := ui.Current()
	ui.Effect(func() {
		st.Track(state.DomainNav)
		st.TrackThreadMessages(j.Thread)
		id := st.PendingMessageJumpFor(j.Thread)
		if id == "" {
			return
		}
		if row := j.Row(id); row >= 0 {
			st.ClearPendingMessageJump(j.Thread)
			c.Post(func() { j.Show(row) })
			return
		}
		if j.Loading() || !j.Loaded() {
			return
		}
		more := st.HasEarlierMessages(j.Thread)
		c.Post(func() {
			if st.PendingMessageJumpFor(j.Thread) != id {
				return
			}
			if more {
				j.Older()
				return
			}
			// Not kept for later: the chat would jump while something else is
			// read.
			st.ClearPendingMessageJump(j.Thread)
			st.PushToast(state.ToastInfo, "Message not found", "It isn't in this conversation any more, or another version of it is shown.")
		})
	})
}

// OlderFailed says why earlier messages didn't load, and gives up the message
// that they were loaded for, unless they load once the app is back online.
func OlderFailed(st *state.AppState, threadID string, err error) {
	switch {
	case errors.Is(err, state.ErrOlderMessagesOffline):
		st.PushToast(state.ToastInfo, "Offline", err.Error())
	case errors.Is(err, state.ErrOlderMessagesAsleep):
		st.ClearPendingMessageJump(threadID)
		st.PushToast(state.ToastInfo, "No earlier messages for now", err.Error())
	case err != nil:
		st.ClearPendingMessageJump(threadID) // or it would be asked for again and again
		st.PushToast(state.ToastError, "Earlier messages couldn't be loaded", err.Error())
	}
}
