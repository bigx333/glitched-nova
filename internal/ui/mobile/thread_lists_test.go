package mobile

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A thread that the hub refuses to snooze, settle or reopen goes back to the
// list it was in.
func TestRefusedMoveBetweenListsIsTakenBack(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	inbox := protocol.Thread{ID: "t"}
	snoozed := protocol.Thread{ID: "t", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &later}
	settled := protocol.Thread{ID: "t", Disposition: protocol.DispositionSettled, Settled: true}
	for name, step := range map[string]struct {
		was    protocol.Thread
		bucket string
		do     func(*state.AppState)
		toast  string
	}{
		"snooze":         {inbox, bucketInbox, func(st *state.AppState) { snoozeMobileThread(st, "t", later, "Later") }, "Snooze failed"},
		"settle":         {inbox, bucketInbox, func(st *state.AppState) { settleMobileThread(st, "t") }, "Settle failed"},
		"settle snoozed": {snoozed, bucketSnoozed, func(st *state.AppState) { settleMobileThread(st, "t") }, "Settle failed"},
		"reopen snoozed": {snoozed, bucketSnoozed, func(st *state.AppState) { reopenMobileThread(st, "t") }, "Move to inbox failed"},
		"reopen settled": {settled, bucketSettled, func(st *state.AppState) { reopenMobileThread(st, "t") }, "Move to inbox failed"},
	} {
		st := state.NewAppState(&refusingPhoneHub{mockMobileBackend: &mockMobileBackend{}})
		st.Threads = []protocol.Thread{step.was}
		step.do(st)
		if got, _ := classifyMobileThreadBucket(st, st.Threads[0], now); got != step.bucket {
			t.Errorf("%s: in %q, want %q", name, got, step.bucket)
		}
		if !hasToast(st, step.toast) {
			t.Errorf("%s: nothing says that it failed: %+v", name, st.Toasts)
		}
	}
}

// Each move says once what it did.
func TestMovesBetweenListsSaySoOnce(t *testing.T) {
	for want, do := range map[string]func(*state.AppState){
		"Snoozed":                 func(st *state.AppState) { snoozeMobileThread(st, "t", time.Now().Add(time.Hour), "Later") },
		"Settled. Provisionally.": func(st *state.AppState) { settleMobileThread(st, "t") },
		"Back in inbox":           func(st *state.AppState) { reopenMobileThread(st, "t") },
	} {
		st := state.NewAppState(&mockMobileBackend{})
		st.Threads = []protocol.Thread{{ID: "t"}}
		do(st)
		if len(st.Toasts) != 1 || st.Toasts[0].Title != want {
			t.Errorf("want one toast %q, got %+v", want, st.Toasts)
		}
	}
}

// subagentHub lists a subagent if asked to, as the hub does.
type subagentHub struct{ *mockMobileBackend }

func (h subagentHub) ListThreads(_ context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	list := []protocol.Thread{{ID: "chat"}}
	if p.IncludeSubagent {
		list = append(list, protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "chat"})
	}
	return protocol.ThreadListResult{Threads: list}, nil
}

func TestPullToRefreshLeavesSubagentsOut(t *testing.T) {
	st := state.NewAppState(subagentHub{&mockMobileBackend{}})
	refreshAll(st, NewShell())
	if len(st.Threads) != 1 || st.Threads[0].ID != "chat" {
		t.Fatalf("main list: %+v", st.Threads)
	}
}
