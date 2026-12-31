package chat

import (
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// TurnError is the error with which a thread rests, where its turn has a row for it.
type TurnError struct {
	MessageID string // whose row it is
	Why       string
	Unsaid    bool // The message is what the agent wrote before, and doesn't say why.
}

// ErrorInChat returns the error of th's last turn if a row in the chat stands for it. The
// row then has all that the user can do about it, and the chat has no banner.
func ErrorInChat(st *state.AppState, th protocol.Thread) (TurnError, bool) {
	st.Track(state.DomainThreads, state.DomainData)
	st.TrackThreadMessages(th.ID)
	if th.Status != protocol.ThreadStatusError {
		return TurnError{}, false
	}
	msgs := st.MessagesFor(th.ID)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if timeline.IsError(m) {
			why := st.ThreadErrorMessage(th)
			said := strings.Contains(timeline.ErrorDetail(m), why)
			// Another error, such as of a message that wasn't sent, isn't the turn's.
			return TurnError{m.ID, why, !said}, said || strings.Contains(th.LastError, why)
		}
		if m.Role != protocol.RoleSystem {
			break
		}
	}
	return TurnError{}, false
}

// ErrorOfRow is ErrorInChat for the row of a message, or empty if that isn't the one.
func ErrorOfRow(st *state.AppState, threadID, messageID string) TurnError {
	if th, ok := st.KnownThread(threadID); ok && messageID != "" {
		if e, ok := ErrorInChat(st, *th); ok && e.MessageID == messageID {
			return e
		}
	}
	return TurnError{}
}
