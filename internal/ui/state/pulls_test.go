package state

import (
	"slices"
	"testing"
	"time"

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

func TestProjectPullsSyncSharedPerProjectAndResetOnHubSwitch(t *testing.T) {
	s := NewAppState(nil)
	a := s.ProjectPullsSync("pa")
	if s.ProjectPullsSync("pa") != a || s.ProjectPullsSync("pb") == a {
		t.Fatal("want one poll state per project")
	}
	a.Stopped, a.Failures = true, 3
	s.ResetForHubSwitch()
	if got := s.ProjectPullsSync("pa"); got == a || *got != (ProjectPullsSync{}) {
		t.Fatalf("poll state kept across a hub switch: %+v", *got)
	}
}

func TestAddCreatedPull(t *testing.T) {
	s := NewAppState(nil)
	s.Pulls = []protocol.PullRequest{{ID: "a#1"}}
	n := s.PullsCreated()
	s.AddCreatedPull(protocol.PullRequest{ID: "a#2"})
	s.AddCreatedPull(protocol.PullRequest{ID: "a#2"})
	if got := len(s.Pulls); got != 2 || s.Pulls[0].ID != "a#2" {
		t.Fatalf("pulls = %+v, want a#2 prepended once", s.Pulls)
	}
	if s.PullsCreated() != n+2 {
		t.Fatalf("PullsCreated = %d, want %d", s.PullsCreated(), n+2)
	}
}

func TestReplaceRepoPullsPreservesOtherProjectLinkAndClearsStopped(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "tb", ProjectID: "pb"})
	psA := s.ProjectPullsSync("pa")
	psA.Stopped, psA.Failures = true, 2
	psB := s.ProjectPullsSync("pb")
	psB.Stopped, psB.Failures = true, 1

	s.Pulls = []protocol.PullRequest{
		{ID: "shared#1", RepoFullName: "o/shared", ProjectID: "pb", LinkedThreadID: "tb"},
		{ID: "shared#2", RepoFullName: "o/shared", ProjectID: "pa", LinkedThreadID: "ta"},
	}
	// Polling pa on the same repo returns shared#1 unlinked (hub links per
	// project) and drops ta's link on shared#2.
	s.ReplaceRepoPulls("pa", []protocol.PullRequest{
		{ID: "shared#1", RepoFullName: "o/shared", ProjectID: "pa"},
		{ID: "shared#2", RepoFullName: "o/shared", ProjectID: "pa"},
	})
	if got := s.Pulls[0]; got.ProjectID != "pb" || got.LinkedThreadID != "tb" {
		t.Fatalf("other project's link clobbered: %+v", got)
	}
	if got := s.Pulls[1]; got.ProjectID != "pa" || got.LinkedThreadID != "" {
		t.Fatalf("same project's unlinked PR should clear: %+v", got)
	}
	if psA.Stopped || psA.Failures != 0 {
		t.Fatalf("ReplaceRepoPulls must clear Stopped/Failures for pa: %+v", *psA)
	}

	s.AddCreatedPull(protocol.PullRequest{ID: "shared#3", LinkedThreadID: "tb"})
	if psB.Stopped || psB.Failures != 0 {
		t.Fatalf("AddCreatedPull must clear Stopped/Failures via LinkedThreadID project: %+v", *psB)
	}
}

// An Autopilot that couldn't be read isn't taken for one that is off (133).
func TestAutopilotThatCouldNotBeReadIsNotOff(t *testing.T) {
	st := NewAppState(BaseBackend{})
	ap := st.PRAutopilot("t")
	st.LoadPRAutopilot("t", ap)
	if ap.Loaded {
		t.Fatal("a failed read counts as loaded")
	}
}

// A project whose folder is gone has no pull requests, whichever way its hub
// says it.
func TestPullsOfAMissingFolder(t *testing.T) {
	old := func(msg string) error { return protocol.NewRPCError(protocol.ErrCodeNotFound, msg, false) }
	for name, c := range map[string]struct {
		res  protocol.PRListResult
		err  error
		gone bool
	}{
		"now":         {protocol.PRListResult{MissingFolder: true}, nil, true},
		"an old hub":  {protocol.PRListResult{}, old("git config --list --show-scope -z (exit -1): chdir /srv/shop: no such file or directory"), true},
		"no project":  {protocol.PRListResult{}, old("project not found"), false},
		"git is gone": {protocol.PRListResult{}, old("git config --list --show-scope -z (exit -1): fork/exec /usr/bin/git: no such file or directory"), false},
	} {
		s := NewAppState(nil)
		s.Pulls = []protocol.PullRequest{{ID: "a#1", ProjectID: "pa"}, {ID: "b#1", ProjectID: "pb"}}
		finish := s.StartPullsSync("pa")
		s.AddCreatedPull(protocol.PullRequest{ID: "b#2", ProjectID: "pb"}) // Meanwhile, in another project.
		finish(time.Now(), c.res, c.err)
		p := s.ProjectPullsSync("pa")
		if p.NoFolder != c.gone || (p.Err == nil) != c.gone || (len(s.Pulls) == 2) != c.gone {
			t.Errorf("%s: %+v, %d pull requests", name, *p, len(s.Pulls))
		}
	}
}
