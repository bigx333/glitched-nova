package chat

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The words of the field on a permission card for what the agent hears with a denial.
const (
	DenyReasonName = "Reason for denying"
	DenyReasonHint = "If you deny: why, or what to do instead"
)

// DenyReason is what the user writes in that field for req. It stays while the chat is
// left.
func DenyReason(st *state.AppState, req protocol.RuntimeRequest) *ui.Signal[string] {
	return st.MessageEdits(req.ThreadID).Draft("deny/" + req.ID).Text
}

// Denying reports whether something is written there. Then no key allows the request:
// only a button does.
func Denying(st *state.AppState, req protocol.RuntimeRequest) bool {
	return st.TakesDenyReason(req) && strings.TrimSpace(DenyReason(st, req).Peek()) != ""
}
