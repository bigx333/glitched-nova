package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestReplaceRepoPulls(t *testing.T) {
	s := &AppState{Pulls: []protocol.PullRequest{
		{ID: "a#1", RepoFullName: "o/a", LinkedThreadID: "stale"},
		{ID: "a#2", RepoFullName: "o/a"},
		{ID: "a#3", ProjectID: "pa"}, // untagged repo, same project
		{ID: "b#1", RepoFullName: "o/b", ProjectID: "pb", LinkedThreadID: "tb"},
	}}
	s.ReplaceRepoPulls("pa", []protocol.PullRequest{
		{ID: "a#1", RepoFullName: "o/a"},
		{ID: "a#4", RepoFullName: "o/a", LinkedThreadID: "t4"},
	})
	var ids []string
	for _, pr := range s.Pulls {
		ids = append(ids, pr.ID)
	}
	if want := []string{"a#1", "a#4", "b#1"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if s.Pulls[0].LinkedThreadID != "" || s.Pulls[0].ProjectID != "pa" {
		t.Errorf("refreshed entry should take hub link as-is and get the project tag: %+v", s.Pulls[0])
	}
	if s.Pulls[2].LinkedThreadID != "tb" {
		t.Errorf("other repo's entry changed: %+v", s.Pulls[2])
	}
}

func TestPullsGenChangesOnHubSwitch(t *testing.T) {
	s := NewAppState(nil)
	s.Pulls = []protocol.PullRequest{{ID: "a#1"}}
	before := s.PullsGen()
	s.ResetForHubSwitch()
	if s.PullsGen() == before {
		t.Fatal("PullsGen unchanged by a hub switch")
	}
	if s.Pulls != nil {
		t.Fatalf("pulls kept across a hub switch: %+v", s.Pulls)
	}
}
