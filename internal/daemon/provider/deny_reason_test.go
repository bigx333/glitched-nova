package provider

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// A denial reaches the request that it is for, with the user's words as theirs, and
// nothing but a yes allows.
func TestClaudeGetsTheReasonOfADenial(t *testing.T) {
	for _, tc := range []struct{ decision, note, behavior, message string }{
		{"deny", "Use make instead", "deny", deniedText + "Use make instead"},
		{"deny", "  ", "deny", protocol.DeniedByUser},
		{"rejected", "", "deny", protocol.DeniedByUser},
		{"", "", "deny", protocol.DeniedByUser},
		{"allow it", "", "deny", protocol.DeniedByUser},
		{"allow", "", "allow", ""},
		{"always", "", "allow", ""},
	} {
		s, w := planSession(protocol.PermissionSupervised)
		s.ask(t, "1", "Bash", `{"command":"npm publish"}`)
		s.ask(t, "2", "Bash", `{"command":"npm test"}`)
		if err := s.RespondRequest(t.Context(), "2", map[string]any{"decision": tc.decision, "note": tc.note}); err != nil {
			t.Fatal(err)
		}
		got := w.last(t)
		message, _ := got["message"].(string)
		if got["behavior"] != tc.behavior || message != tc.message {
			t.Errorf("%q with %q: answer = %v", tc.decision, tc.note, got)
		}
		if frame := w.String(); !strings.Contains(frame, `"request_id":"2"`) {
			t.Errorf("the answer is for another request: %s", frame)
		}
		if s.pendingRequests["1"] == nil {
			t.Error("the other request was answered too")
		}
	}
}
