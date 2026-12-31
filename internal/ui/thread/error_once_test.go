package thread_test

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A failed turn says why once, at the turn. The banner is for an error that the chat
// doesn't have.
func TestAFailedTurnShowsItsErrorOnce(t *testing.T) {
	const why = "provider binary not available: claude not found in PATH"
	st, open := newHistoryChat(t, &pagedBackend{msgs: []protocol.Message{
		{ID: "a1", ThreadID: "t", RunID: "r", Role: protocol.RoleAssistant, Status: "error", Text: why, CreatedAt: time.Now()},
	}})
	tt := open()
	shows := func(name string, texts map[string]int) {
		t.Helper()
		st.TouchThreadMessages("t")
		st.Touch(state.DomainThreads, state.DomainData)
		for range 20 {
			tt.Frame()
		}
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
	hint := state.ErrorRecoveryHint(why)
	st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Status, th.LastError = protocol.ThreadStatusError, why })
	shows("failed", map[string]int{why: 1, "Retry": 1, hint: 1, "Models & Providers": 1, "Thread error": 0})
	msgs := st.ActiveMessages["t"]
	answer := &msgs[len(msgs)-1]
	answer.Text = "I begin with the door."
	shows("after a part of the answer", map[string]int{answer.Text: 1, why: 1, hint: 1, "Retry": 1, "Models & Providers": 1, "Thread error": 0})
	answer.Text = ""
	shows("before its text", map[string]int{why: 1, "Thread error": 0})
	answer.Text = why
	shows("with its text", map[string]int{why: 1, hint: 1, "Retry": 1, "Thread error": 0})
	st.ThreadErrors = map[string]string{"t": "the hub is gone"}
	shows("another error", map[string]int{why: 1, "the hub is gone": 1, "Thread error": 1})
	delete(st.ThreadErrors, "t")
	st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Status, th.LastError = protocol.ThreadStatusIdle, "" })
	shows("over", map[string]int{why: 1, "Retry": 1, hint: 0, "Models & Providers": 0, "Thread error": 0})
}
