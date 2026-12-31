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

// Retry comes under the user's message when its turn ends badly, and goes with the next.
func TestRetryFollowsTheTurn(t *testing.T) {
	st, open := newHistoryChat(t, &pagedBackend{msgs: []protocol.Message{
		{ID: "m1", ThreadID: "t", RunID: "r", Role: protocol.RoleUser, Status: "complete", Text: "Paint the shed", CreatedAt: time.Now()},
	}})
	tt := open()
	for _, c := range []struct {
		status protocol.ThreadStatus
		run    protocol.RunStatus
		want   bool
	}{
		{protocol.ThreadStatusWorking, protocol.RunStatusRunning, false},
		{protocol.ThreadStatusIdle, protocol.RunStatusInterrupted, true},
		{protocol.ThreadStatusWorking, protocol.RunStatusRunning, false},
		{protocol.ThreadStatusIdle, protocol.RunStatusCompleted, false},
	} {
		st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Status, th.LastRunStatus = c.status, c.run })
		st.Touch(state.DomainThreads)
		for range 20 {
			tt.Frame()
		}
		if got := tt.HasText("Retry"); got != c.want || !tt.HasText("Edit") {
			t.Errorf("%s, %s: Retry %v; texts=%q", c.status, c.run, got, tt.Texts())
		}
	}
}
