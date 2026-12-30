package threads

import (
	"context"
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

var errNo = errors.New("the hub said no")

// Threads that the hub refuses to change stay as they were, and are counted
// (23).
func TestThreadsTheHubRefusesStay(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}}
	said := 0
	bulk{
		change: func(th *protocol.Thread) { th.Archived = true },
		undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
			state.Back(&cur.Archived, tried.Archived, was.Archived)
		},
		call: func(_ context.Context, _ state.Backend, id string) error {
			if id == "b" {
				return errNo
			}
			return nil
		},
		done:   func(n int) { said = n },
		failed: "Not archived",
	}.run(st, []string{"a", "b"})
	if !st.Threads[0].Archived || st.Threads[1].Archived || said != 1 {
		t.Fatalf("threads %+v, said %d", st.Threads, said)
	}
	if got := st.Toasts[len(st.Toasts)-1].Title; got != "Not archived: 1 of 2 threads" {
		t.Fatalf("toast %q", got)
	}
}
