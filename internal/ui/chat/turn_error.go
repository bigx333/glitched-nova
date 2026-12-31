package chat

import (
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// ErrorInChat returns the message whose row in the chat says why th rests with an error,
// or "" if none does. The row then has all that the user can do about it, and the
// chat has no banner.
func ErrorInChat(st *state.AppState, th protocol.Thread) string {
	st.Track(state.DomainThreads, state.DomainData)
	st.TrackThreadMessages(th.ID)
	if th.Status != protocol.ThreadStatusError {
		return ""
	}
	msgs := st.MessagesFor(th.ID)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if timeline.IsError(m) {
			// Another error, such as of a message that wasn't sent, has no row.
			if why := st.ThreadErrorMessage(th); why != "" && !strings.Contains(timeline.ErrorDetail(m), why) {
				return ""
			}
			return m.ID
		}
		if m.Role != protocol.RoleSystem {
			break
		}
	}
	return ""
}
