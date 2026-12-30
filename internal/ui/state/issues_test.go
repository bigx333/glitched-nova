package state

import (
	"context"
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
)

type refusingHub struct{ BaseBackend }

func (refusingHub) Call(context.Context, string, any, any) error { return errors.New("no") }

// A second move waits for the answer to the first: else both being refused
// would leave the state that the first one tried.
func TestIssueMovesOneAtATime(t *testing.T) {
	s := NewAppState(refusingHub{})
	s.Issues = []protocol.Issue{{ID: "i", Code: "CAP-1", StateID: "todo"}}
	answers := make(chan func(), 1)
	s.asyncDispatch = func(fn func()) { answers <- fn }
	if !s.MoveIssue("i", "doing") || s.Issues[0].StateID != "doing" {
		t.Fatal("a move does not show at once")
	}
	if s.MoveIssue("i", "done") {
		t.Error("a second move did not wait")
	}
	if !s.IssueChanging("i", IssueStateField) {
		t.Error("not said to be moving")
	}
	(<-answers)()
	if got := s.Issues[0].StateID; got != "todo" || len(s.Toasts) != 1 {
		t.Errorf("after a refusal the state is %q, toasts %+v", got, s.Toasts)
	}
	if !s.MoveIssue("i", "done") {
		t.Error("no move after the answer")
	}
	(<-answers)()
}
