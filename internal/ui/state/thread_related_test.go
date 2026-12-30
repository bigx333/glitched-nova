package state

import (
	"errors"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestLinkedPullsOfAThreadAndItsCrew(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "one", Branch: "b", ProjectID: "p"}, {ID: "crew", CaptainID: "cap"}}
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain}}
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "far"}}}
	st.Pulls = []protocol.PullRequest{
		{ID: "merged", LinkedThreadID: "one", State: protocol.PullStateMerged},
		{ID: "branch", HeadBranch: "b", ProjectID: "p", State: protocol.PullStateOpen},
		{ID: "other-project", HeadBranch: "b", ProjectID: "q", State: protocol.PullStateOpen},
		{ID: "taken", HeadBranch: "b", ProjectID: "p", LinkedThreadID: "crew", State: protocol.PullStateDraft},
		{ID: "roster", LinkedThreadID: "far", State: protocol.PullStateOpen},
		{ID: "child", LinkedThreadID: "kid", State: protocol.PullStateOpen},
	}
	ids := func(list []LinkedPull) (out []string) {
		for _, lp := range list {
			id := lp.PR.ID
			if lp.Source != nil {
				id += "@" + lp.Source.ID
			}
			out = append(out, id)
		}
		return out
	}
	if got, want := ids(st.LinkedPulls("one")), []string{"branch", "merged"}; !slices.Equal(got, want) {
		t.Errorf("a thread has %v, want %v", got, want)
	}
	if got, want := ids(st.LinkedPulls("cap")), []string{"taken@crew", "roster@far"}; !slices.Equal(got, want) {
		t.Errorf("a Captain has %v, want %v", got, want)
	}
	if got, want := ids(st.LinkedPulls("cap", []protocol.Thread{{ID: "kid"}})), []string{"taken@crew", "roster@far", "child@kid"}; !slices.Equal(got, want) {
		t.Errorf("with its children a Captain has %v, want %v", got, want)
	}
	if got := st.OpenPullsCount(); got != 5 {
		t.Errorf("%d open pull requests, want 5", got)
	}
}

func TestIssuesListedKnowsAnEmptyListFromNone(t *testing.T) {
	st := NewAppState(nil)
	if st.IssueStates = []protocol.IssueState{{ID: "todo"}}; st.IssuesListed() {
		t.Error("a list of states counts as one of issues")
	}
	if st.IssuesFailed(errors.New("busy")); st.IssuesListed() || st.IssuesProblem() != "busy" {
		t.Errorf("after a failure: listed %v, problem %q", st.IssuesListed(), st.IssuesProblem())
	}
	if st.SetIssues(nil); !st.IssuesListed() || st.IssuesProblem() != "" {
		t.Error("an empty list doesn't count")
	}
	st.IssuesFailed(errors.New("busy"))
	if st.SwitchToHub(HubProfileView{ID: "other", Name: "Other"}); st.IssuesListed() || st.IssuesProblem() != "" {
		t.Error("the list of the last hub counts on this one")
	}
}
