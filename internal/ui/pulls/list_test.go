package pulls_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
)

type slowPullsHub struct {
	state.BaseBackend
	asked  chan string
	answer chan struct{}
}

func (h *slowPullsHub) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	h.asked <- p.ProjectID
	<-h.answer
	return protocol.PRListResult{}, nil
}

// An answer makes the page look for lists that are missing, while other
// projects of the batch still wait their turn. Nothing else asks for those.
func TestWaitingProjectsAreNotAskedForTwice(t *testing.T) {
	hub := &slowPullsHub{asked: make(chan string, 100), answer: make(chan struct{})}
	defer close(hub.answer)
	st := state.NewAppState(hub)
	st.AttachWindow(&mygo.Window{}) // calls run in the background
	defer st.AttachWindow(nil)
	for i := range 7 {
		st.Projects = append(st.Projects, protocol.Project{ID: fmt.Sprint("p", i), RootPath: "/r"})
	}
	pulls.LoadMissing(st, time.Now())
	first := map[string]bool{}
	for range 3 { // at once
		select {
		case id := <-hub.asked:
			first[id] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("only asked for %v", first)
		}
	}
	pulls.LoadMissing(st, time.Now())
	select {
	case id := <-hub.asked:
		t.Fatalf("%s was asked for beside the batch it waits in", id)
	case <-time.After(100 * time.Millisecond):
	}
}
