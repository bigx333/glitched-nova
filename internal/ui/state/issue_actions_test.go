package state

import (
	"context"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

type labelHub struct {
	BaseBackend
	got [][]string
}

func (h *labelHub) Call(_ context.Context, _ string, params, _ any) error {
	h.got = append(h.got, params.(protocol.IssueUpdateParams).LabelIDs)
	return nil
}

// The hub gets the whole list of labels, so a second change waits for the first
// one: the two could reach it in the wrong order.
func TestLabelsChangeOneAtATime(t *testing.T) {
	hub := &labelHub{}
	st := NewAppState(hub)
	st.Issues = []protocol.Issue{{ID: "i"}}
	answers := make(chan func(), 1)
	st.asyncDispatch = func(f func()) { answers <- f }
	st.ToggleIssueLabel("i", "a")
	st.ToggleIssueLabel("i", "b")
	if got := st.Issues[0].LabelIDs; !st.IssueLabeling("i") || !slices.Equal(got, []string{"a"}) {
		t.Fatalf("labeling %v, labels %q", st.IssueLabeling("i"), got)
	}
	(<-answers)()
	st.ToggleIssueLabel("i", "b")
	(<-answers)()
	if !slices.EqualFunc(hub.got, [][]string{{"a"}, {"a", "b"}}, slices.Equal) {
		t.Errorf("the hub got %q", hub.got)
	}
}
