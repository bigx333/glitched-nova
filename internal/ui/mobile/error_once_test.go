package mobile

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A failed turn says why once, at the turn, as on the desktop.
func TestAFailedTurnShowsItsErrorOnceOnThePhone(t *testing.T) {
	const why = "provider binary not available: claude not found in PATH"
	_, st, sh, tt := messagePhone(t)
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "u1", ThreadID: "th-1", RunID: "r", Role: protocol.RoleUser, Text: "Paint the shed", CreatedAt: time.Now()},
		{ID: "a1", ThreadID: "th-1", RunID: "r", Role: protocol.RoleAssistant, Status: "error", Text: why, CreatedAt: time.Now()},
	}
	tt.Resize(390, 844)
	hint := state.ErrorRecoveryHint(why)
	shows := func(name string, texts map[string]int) {
		t.Helper()
		st.TouchThreadMessages("th-1")
		st.Touch(state.DomainThreads, state.DomainData)
		advanceFrames(tt, time.Second)
		n := map[string]int{}
		for _, text := range tt.Texts() {
			n[text]++
		}
		for text, want := range texts {
			if n[text] != want {
				t.Errorf("%s: %q is there %d times, want %d; texts=%q", name, text, n[text], want, tt.Texts())
			}
		}
	}
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Status, th.LastError = protocol.ThreadStatusError, why })
	shows("failed", map[string]int{why: 1, "Retry": 1, "Models & Providers": 1, "Thread error": 0})
	msgs := st.ActiveMessages["th-1"]
	answer := &msgs[len(msgs)-1]
	answer.Text = "I begin with the door."
	shows("after a part of the answer", map[string]int{answer.Text: 1, why: 1, hint: 1, "Retry": 1, "Models & Providers": 1, "Thread error": 0})
	answer.Text = ""
	shows("before its text", map[string]int{why: 1, "Thread error": 0})
	answer.Text = why
	shows("with its text", map[string]int{why: 1, hint: 1, "Retry": 1, "Thread error": 0})
	st.ThreadErrors = map[string]string{"th-1": "the hub is gone"}
	shows("another error", map[string]int{why: 1, "the hub is gone": 1, "Thread error": 1})
	delete(st.ThreadErrors, "th-1")
	shows("failed again", map[string]int{"Thread error": 0})
	tapByLabel(t, tt, "Models & Providers")
	advanceFrames(tt, time.Second)
	if sh.Page != (PageRef{Key: settingsPage("models")}) {
		t.Errorf("it opened %+v", sh.Page)
	}
}
