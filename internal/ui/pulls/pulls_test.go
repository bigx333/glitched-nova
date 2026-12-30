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
	if method == protocol.MethodPRMerge || method == protocol.MethodPRComment {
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

// What was sent while its hub is away is gone from the drafts that wait for the
// hub, whether the page was left before or after the answer.
func TestSentWhileItsHubIsAway(t *testing.T) {
	for _, leftFirst := range []bool{true, false} {
		hub := &switchingHub{}
		st := state.NewAppState(hub)
		st.Pulls = []protocol.PullRequest{{ID: "a/b#1", Number: 1}}
		m := New()
		m.Drafts("a/b#1").Comment.Set("Nice")
		var next *State
		hub.during = func() {
			if leftFirst {
				next = m.OnlyDrafts()
				if !next.Commenting("a/b#1")() {
					t.Error("it doesn't say that the comment is on its way")
				}
			}
			st.ResetForHubSwitch()
		}
		m.PostComment(st, "a/b#1")
		if !leftFirst {
			next = m.OnlyDrafts()
		}
		if got := next.Drafts("a/b#1").Comment.Peek(); got != "" || next.Commenting("a/b#1")() {
			t.Errorf("left first %v: the draft is %q", leftFirst, got)
		}
	}
}
