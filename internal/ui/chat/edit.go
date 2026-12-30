package chat

import (
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// BeginEdit returns the draft of a message to edit: what the user left there,
// or else the text of the message.
func BeginEdit(st *state.AppState, threadID string, m protocol.Message) *state.MessageDraft {
	d := st.MessageEdits(threadID).Draft(m.ID)
	if !d.Edited {
		d.Text.Set(m.Text)
	}
	return d
}

// CancelEdit drops what the user typed. A save that is under way goes on.
func CancelEdit(d *state.MessageDraft) { d.Edited = false }

// CanSave reports whether a draft can be saved now. It is reactive.
func CanSave(d *state.MessageDraft) bool {
	return strings.TrimSpace(d.Text.Get()) != "" && !d.Saving.Get()
}

// SaveDraft makes the draft of a message its new version, unless a save of it is
// under way. If the hub refuses, the text is the draft again, but for a newer
// one that the user typed since.
func SaveDraft(st *state.AppState, run state.RunCall, threadID, messageID string) {
	d := st.MessageEdits(threadID).Draft(messageID)
	if d.Saving.Peek() {
		return
	}
	d.Saving.Set(true)
	text := d.Text.Peek()
	EditMessage(st, run, threadID, messageID, text, func(ok bool) {
		d.Saving.Set(false)
		switch {
		case ok && d.Text.Peek() == text:
			d.Edited = false
		case !ok && !d.Edited: // Cancel dropped what came after it.
			d.Text.Set(text)
			d.Edited = true
		}
	})
}
