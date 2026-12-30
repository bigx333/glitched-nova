package githubissues

import (
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestMergeLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range [][4]string{ // base, here, there, merged
		{"", "a", "b", "b a"},
		{"a b", "a b", "a", "a"},
		{"a b", "b", "a b c", "b c"},
		{"a", "A c", "a", "a c"},
		{"a", "", "", ""},
	} {
		if got := mergeLabels(strings.Fields(tc[0]), strings.Fields(tc[1]), strings.Fields(tc[2])); !slices.Equal(got, strings.Fields(tc[3])) {
			t.Errorf("%q: got %q", tc, got)
		}
	}
}

func TestStates(t *testing.T) {
	t.Parallel()
	st := func(id string, c protocol.IssueStateCategory, def bool) protocol.IssueState {
		return protocol.IssueState{ID: id, Category: c, IsDefault: def}
	}
	all := &board{states: []protocol.IssueState{
		st("backlog", protocol.IssueCategoryBacklog, false), st("todo", protocol.IssueCategoryUnstarted, false), st("next", protocol.IssueCategoryUnstarted, true),
		st("done", protocol.IssueCategoryCompleted, false), st("no", protocol.IssueCategoryCanceled, false),
	}}
	// Without a state for one way to close, both ways are the same.
	few := &board{states: []protocol.IssueState{st("doing", protocol.IssueCategoryStarted, false), st("no", protocol.IssueCategoryCanceled, true)}}
	for _, tc := range []struct {
		b                    *board
		state, reason, agree string
		here                 string
	}{
		{all, "open", "", open, "next"},
		{all, "closed", "completed", completed, "done"},
		{all, "closed", "", completed, "done"},
		{all, "closed", "not_planned", notPlanned, "no"},
		{all, "closed", "duplicate", notPlanned, "no"},
		{few, "open", "reopened", open, "doing"},
		{few, "closed", "completed", notPlanned, "no"},
	} {
		agreed := tc.b.agreedOf(Issue{State: tc.state, Reason: tc.reason})
		here := tc.b.stateFor(agreed.State, "")
		if agreed.State != tc.agree || here != tc.here || tc.b.agreedHere(protocol.Issue{StateID: here}).State != tc.agree {
			t.Errorf("%s %s: %s, %s", tc.state, tc.reason, agreed.State, here)
		}
	}
	// Without any state for closed issues, or any for open ones, GitHub isn't
	// told of either.
	for _, only := range []protocol.IssueStateCategory{protocol.IssueCategoryStarted, protocol.IssueCategoryCompleted} {
		b := &board{states: []protocol.IssueState{st("only", only, true)}}
		if here, there := b.agreedHere(protocol.Issue{StateID: "only"}).State, b.agreedOf(Issue{State: "closed"}).State; here != there {
			t.Errorf("only %s: %s here, %s there", only, here, there)
		}
	}
}
