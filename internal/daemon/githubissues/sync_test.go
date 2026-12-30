package githubissues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// rig is a hub with one project that syncs with a fake GitHub.
type rig struct {
	*testing.T
	gh      *fakegithub.Server
	st      *store.Store
	y       *Syncer
	project string
	repo    string // that the project has
	repoErr error
}

func newRig(t *testing.T, existing bool) *rig {
	t.Helper()
	t.Parallel()
	st, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p, err := st.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{T: t, gh: fakegithub.New(t), st: st, project: p.ID, repo: "o/r"}
	r.y = NewSyncer(st, NewClient(r.gh, WithAPI(r.gh.URL)), Hooks{
		RepoOf:  func(context.Context, protocol.Project) (string, error) { return r.repo, r.repoErr },
		Changed: func(string, string) {},
		Sleep:   func(context.Context, time.Duration) {},
	})
	r.start(existing)
	return r
}

func (r *rig) start(existing bool) {
	r.Helper()
	g := store.GitHubSync{ProjectID: r.project, RepoID: 77, RepoName: "o/r", AgreedPrivate: true, Account: "hub", Existing: existing, StartedAt: time.Now()}
	if !existing {
		g.Progress.Issues.Since = g.StartedAt
	}
	if err := r.st.StartGitHubSync(r.Context(), g); err != nil {
		r.Fatal(err)
	}
}

func (r *rig) sync() {
	r.Helper()
	for range 50 {
		if !r.y.SyncAll(r.Context()) {
			return
		}
	}
	r.Fatal("the sync never ends")
}

// quiet checks that both sides agree: another run writes nothing.
func (r *rig) quiet() {
	r.Helper()
	r.sync()
	before := r.issues()
	r.gh.Took()
	r.sync()
	asked, _ := r.gh.Took()
	for _, a := range asked {
		if !strings.HasPrefix(a, "GET") {
			r.Errorf("writes again: %s", a)
		}
	}
	for i, iss := range r.issues() {
		if !iss.UpdatedAt.Equal(before[i].UpdatedAt) {
			r.Errorf("%s changed again", iss.Code)
		}
	}
}

func (r *rig) issues() []protocol.Issue {
	r.Helper()
	l, err := r.st.ListIssues(r.Context(), protocol.IssueListParams{ProjectID: r.project, IncludeArchived: true})
	if err != nil {
		r.Fatal(err)
	}
	slices.SortFunc(l.Issues, func(a, b protocol.Issue) int { return a.Number - b.Number })
	return l.Issues
}

func (r *rig) update(p protocol.IssueUpdateParams) {
	r.Helper()
	if _, err := r.st.UpdateIssue(r.Context(), p); err != nil {
		r.Fatal(err)
	}
}

func (r *rig) link(issueID string) store.GitHubIssueLink {
	r.Helper()
	links, err := r.st.GitHubIssueLinks(r.Context(), 77)
	if err != nil {
		r.Fatal(err)
	}
	for _, l := range links {
		if l.IssueID == issueID {
			return l
		}
	}
	return store.GitHubIssueLink{}
}

func (r *rig) state() store.GitHubSync {
	r.Helper()
	g, err := r.st.GitHubSync(r.Context(), r.project)
	if err != nil {
		r.Fatal(err)
	}
	return g
}

func ptr[T any](v T) *T { return &v }

func TestIssuesComeIn(t *testing.T) {
	r := newRig(t, false)
	if err := r.st.StopGitHubSync(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	r.gh.Add("eve", "old", "")
	r.gh.Do(func() { r.gh.Issues[0].CreatedAt = time.Now().Add(-time.Hour) })
	r.sync()
	if asked, same := r.gh.Took(); len(asked)+same != 0 {
		t.Fatalf("asked GitHub while off: %v", asked)
	}
	r.start(false)
	r.gh.Add("eve", "new", "Hi @ann", "Bug")
	r.gh.Do(func() {
		pull := *r.gh.Issues[1]
		pull.Number, pull.Title, pull.Pull = 3, "a pull request", map[string]string{}
		r.gh.Issues = append(r.gh.Issues, &pull)
	})
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Title = "old, changed" })
	r.quiet()
	here := r.issues()
	if len(here) != 1 || here[0].Title != "new" || here[0].Description != "Hi @ann" || len(here[0].LabelIDs) != 1 || here[0].CaptainID != "" || here[0].StateID != "state_todo" {
		t.Fatalf("here: %+v", here)
	}
	if l := r.link(here[0].ID); l.Number != 2 || l.Author != "eve" || l.URL == "" {
		t.Fatalf("link: %+v", l)
	}

	r.gh.Change(2, func(i *fakegithub.Issue) {
		i.Title, i.Body, i.State, i.Reason, i.Labels = "newer", "", "closed", "not_planned", nil
	})
	r.quiet()
	if got := r.issues()[0]; got.Title != "newer" || got.Description != "" || got.StateID != "state_canceled" || len(got.LabelIDs) != 0 {
		t.Fatalf("here: %+v", got)
	}
	// Reopened there, it doesn't go back to where work on it was.
	r.update(protocol.IssueUpdateParams{ID: here[0].ID, Priority: ptr(protocol.IssuePriorityHigh)})
	r.gh.Change(2, func(i *fakegithub.Issue) { i.State, i.Reason = "open", "reopened" })
	r.quiet()
	if got := r.issues()[0]; got.StateID != "state_todo" || got.Priority != protocol.IssuePriorityHigh {
		t.Fatalf("here: %+v", got)
	}
	// Deleted here, it doesn't come back.
	if err := r.st.DeleteIssue(t.Context(), here[0].ID); err != nil {
		t.Fatal(err)
	}
	r.gh.Change(2, func(i *fakegithub.Issue) { i.Title = "again" })
	r.sync()
	if n := len(r.issues()); n != 0 {
		t.Fatalf("%d issues came back", n)
	}
}

func TestOpenIssuesFromBeforeComeInIfWanted(t *testing.T) {
	r := newRig(t, true)
	for i := range 120 {
		r.gh.Add("eve", fmt.Sprint(i), "")
	}
	r.gh.Do(func() {
		for _, i := range r.gh.Issues {
			i.CreatedAt = i.CreatedAt.Add(-time.Hour)
		}
		r.gh.Issues[7].State = "closed"
	})
	r.quiet()
	if n := len(r.issues()); n != 119 {
		t.Fatalf("%d issues", n)
	}
}

func TestSyncStopsWhenTheAgreementNoLongerHolds(t *testing.T) {
	for name, change := range map[string]func(*rig){
		"public":           func(r *rig) { r.gh.Do(func() { r.gh.Private = false }) },
		"other account":    func(r *rig) { r.gh.Do(func() { r.gh.Account = "other" }) },
		"other repository": func(r *rig) { r.gh.Do(func() { r.gh.RepoID, r.gh.Name = 88, "o/other"; r.repo = "o/other" }) },
		"no repository":    func(r *rig) { r.repo = "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.sync()
			change(r)
			r.gh.Add("eve", "one", "")
			r.sync()
			if g := r.state(); g.Enabled || g.Progress.Problem == "" {
				t.Fatalf("still on: %+v", g)
			}
			if n := len(r.issues()); n != 0 {
				t.Fatalf("%d issues came in", n)
			}
		})
	}
}

func TestProblemsAreShownAndGoAway(t *testing.T) {
	r := newRig(t, false)
	r.sync()
	r.repoErr = errors.New("git is missing")
	r.sync()
	if g := r.state(); !g.Enabled || !strings.Contains(g.Progress.Problem, "which repository") {
		t.Errorf("%+v", g)
	}
	r.repoErr = nil
	r.gh.Do(func() {
		r.gh.Fail = func(*http.Request) (int, map[string]string, string) { return http.StatusBadGateway, nil, "" }
	})
	r.sync()
	if g := r.state(); g.Progress.Problem != "GitHub couldn't be reached. Nova tries again by itself." {
		t.Errorf("%+v", g)
	}
	r.gh.Do(func() { r.gh.Fail = nil })
	for want, set := range map[string]func(on bool){
		"turned off": func(on bool) { r.gh.HasIssues = !on },
		"not write":  func(on bool) { r.gh.ReadOnly = on },
		"sign in":    func(on bool) { r.gh.Login = map[bool]error{true: &git.GitHubLoginError{Message: "sign in"}}[on] },
	} {
		r.gh.Do(func() { set(true) })
		r.sync()
		if g := r.state(); !g.Enabled || !strings.Contains(g.Progress.Problem, want) {
			t.Errorf("%s: %+v", want, g)
		}
		r.gh.Do(func() { set(false) })
		r.sync()
		if g := r.state(); g.Progress.Problem != "" {
			t.Errorf("%s stays: %+v", want, g)
		}
	}
}

func TestRateLimitIsWaitedOut(t *testing.T) {
	r := newRig(t, false)
	r.gh.Do(func() {
		r.gh.Fail = func(*http.Request) (int, map[string]string, string) {
			return http.StatusForbidden, map[string]string{"Retry-After": "600"}, ""
		}
	})
	r.sync()
	if g := r.state(); g.Progress.RetryAt.Before(time.Now().Add(9*time.Minute)) || g.Progress.Problem == "" {
		t.Fatalf("%+v", g.Progress)
	}
}

func TestRenamedRepositoryGoesOn(t *testing.T) {
	r := newRig(t, false)
	r.sync()
	r.gh.Do(func() { r.gh.OldNames, r.gh.Name = []string{"o/r"}, "o/new" })
	r.gh.Add("eve", "one", "")
	r.quiet()
	if g := r.state(); g.RepoName != "o/new" || !g.Enabled || len(r.issues()) != 1 {
		t.Fatalf("%+v, %d issues", g, len(r.issues()))
	}
}

func TestStopEndsARun(t *testing.T) {
	r := newRig(t, false)
	r.gh.Add("eve", "one", "")
	r.gh.Add("eve", "two", "")
	reading, stopped := make(chan struct{}), make(chan struct{})
	r.y.hooks.Changed = func(_, issueID string) {
		if issueID != "" {
			close(reading)
			<-stopped
		}
	}
	done := make(chan struct{})
	go func() { r.y.SyncAll(context.WithoutCancel(t.Context())); close(done) }()
	<-reading
	go func() {
		for r.state().Enabled {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond) // Stop cancels the run now.
		close(stopped)
	}()
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	n := len(r.issues())
	<-done
	if n != 1 || len(r.issues()) != 1 || r.state().Enabled {
		t.Fatalf("%d issues when it had stopped, %d later", n, len(r.issues()))
	}
}
