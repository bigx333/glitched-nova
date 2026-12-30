package thread_test

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Retry on a failed run is off while the agent works or another retry is on its
// way, which it would stop.
func TestErrorRowRetriesOnlyAtRest(t *testing.T) {
	st, open := newHistoryChat(t, &pagedBackend{msgs: []protocol.Message{
		{ID: "m1", ThreadID: "t", Role: protocol.RoleAssistant, Status: "error", Text: "no space left", CreatedAt: time.Now()},
	}})
	tt := open()
	for range 20 {
		tt.Frame()
	}
	retried := func() bool {
		n := len(st.Toasts)
		if _, ok := tt.Find("Retry"); !ok {
			t.Fatalf("no Retry; texts=%q", tt.Texts())
		}
		_ = tt.Click("Retry") // nothing happens if it is off
		tt.Frame()
		return len(st.Toasts) > n
	}
	st.SetThreadStatus("t", protocol.ThreadStatusWorking)
	st.Touch(state.DomainThreads)
	tt.Frame()
	if retried() {
		t.Error("it stops a run")
	}
	st.SetThreadStatus("t", protocol.ThreadStatusIdle)
	end := st.Retries.Begin("t")
	st.Touch(state.DomainThreads)
	tt.Frame()
	if retried() {
		t.Error("it stops a retry")
	}
	end()
	tt.Frame()
	if !retried() {
		t.Error("it does nothing at rest")
	}
}
