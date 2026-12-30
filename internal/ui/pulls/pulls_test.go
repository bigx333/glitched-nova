package pulls

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestPullRepoNames(t *testing.T) {
	for _, c := range []struct {
		identity string
		want     bool
	}{{"acme/shop", true}, {"Acme/Shop", true}, {"remote:acme/shop", true}, {"github.com/acme/shop", true}, {"other-acme/shop", false}, {"acme/shop2", false}, {"root:abc", false}, {"", false}} {
		if got := sameRepo("ACME/shop", c.identity); got != c.want {
			t.Errorf("sameRepo(%q) = %v", c.identity, got)
		}
	}
}

type switchingHub struct {
	state.BaseBackend
	during func()
}

func (h *switchingHub) Call(_ context.Context, method string, _, _ any) error {
	if method == protocol.MethodPRMerge {
		h.during()
	}
	return nil
}

// Both hubs can list the same pull request. One that merged at the last hub
// says nothing about the one on screen.
func TestAnswerOfTheLastHubIsDropped(t *testing.T) {
	list := []protocol.PullRequest{{ID: "a/b#1", Number: 1, State: protocol.PullStateOpen}}
	hub := &switchingHub{}
	st := state.NewAppState(hub)
	st.Pulls = list
	hub.during = func() {
		st.ResetForHubSwitch()
		st.Pulls = []protocol.PullRequest{list[0]}
	}
	m := New()
	m.Merge(st, "a/b#1")
	if st.Pulls[0].State != protocol.PullStateOpen || len(st.Toasts) > 0 {
		t.Fatalf("the other hub's is %q, said %+v", st.Pulls[0].State, st.Toasts)
	}
	if m.Busy("a/b#1")() {
		t.Fatal("it stays busy")
	}
}
