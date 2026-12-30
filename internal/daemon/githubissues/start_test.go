package githubissues

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (r *rig) proj() protocol.Project {
	r.Helper()
	p, err := r.st.GetProject(r.Context(), r.project)
	if err != nil {
		r.Fatal(err)
	}
	return p
}

func (r *rig) offer() protocol.GitHubSyncOffer {
	r.Helper()
	o, err := r.y.Offer(r.Context(), r.proj())
	if err != nil {
		r.Fatal(err)
	}
	return o
}

func (r *rig) accept(o protocol.GitHubSyncOffer, existing bool) error {
	return r.y.Start(r.Context(), protocol.GitHubSyncStartParams{ProjectID: r.project, RepoID: o.RepoID, Private: o.Private, Account: o.Account, Existing: existing})
}

func newRigOff(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, false)
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOfferCountsWhatWouldGoOver(t *testing.T) {
	r := newRigOff(t)
	open, done := r.add("open", ""), r.add("done", "")
	r.update(protocol.IssueUpdateParams{ID: done.ID, StateID: ptr("state_done")})
	r.comment(open.ID, "me", "one")
	r.comment(open.ID, "agent", "two")
	r.comment(done.ID, "me", "three")
	r.gh.Add("eve", "theirs", "")
	r.gh.Comment("eve", 1, "hi")
	r.gh.Add("eve", "closed", "")
	r.gh.Change(2, func(i *fakegithub.Issue) { i.State = "closed" })
	r.gh.Do(func() {
		for _, i := range r.gh.Issues { // Its clock runs ahead.
			i.CreatedAt = time.Now().Add(-time.Hour)
		}
	})
	r.gh.Took()
	o := r.offer()
	want := protocol.GitHubSyncOffer{Repo: "o/r", RepoID: 77, Private: true, Account: "hub", IssuesHere: 1, CommentsHere: 2, IssuesThere: 1, CommentsThere: 1}
	if o != want {
		t.Fatalf("got %+v\nwant %+v", o, want)
	}
	asked, _ := r.gh.Took()
	for _, a := range asked {
		if !strings.HasPrefix(a, "GET") {
			t.Errorf("looking changed something: %s", a)
		}
	}
	if err := r.accept(o, true); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	if n, c := len(r.onGitHub()), len(r.commentsThere()); n != 2+o.IssuesHere || c != 1+o.CommentsHere || len(r.issues()) != 2+o.IssuesThere {
		t.Fatalf("%d issues and %d comments there, %d issues here", n, c, len(r.issues()))
	}
	// All of it is linked now, so nothing more would go.
	if o := r.offer(); o.IssuesHere+o.CommentsHere+o.IssuesThere+o.CommentsThere != 0 || o.Linked != 2 {
		t.Fatalf("%+v", o)
	}
}

func TestStartIsRefusedIfTheOfferChanged(t *testing.T) {
	for name, change := range map[string]func(*rig){
		"public":           func(r *rig) { r.gh.Do(func() { r.gh.Private = false }) },
		"other account":    func(r *rig) { r.gh.Do(func() { r.gh.Account = "other" }) },
		"other repository": func(r *rig) { r.gh.Do(func() { r.gh.RepoID = 88 }) },
		"no repository":    func(r *rig) { r.repo = "" },
		"issues off":       func(r *rig) { r.gh.Do(func() { r.gh.HasIssues = false }) },
		"another project": func(r *rig) {
			p, err := r.st.CreateProject(r.Context(), protocol.ProjectCreateParams{Name: "two", RootPath: r.TempDir()})
			if err == nil {
				err = r.st.StartGitHubSync(r.Context(), store.GitHubSync{ProjectID: p.ID, RepoID: 77, RepoName: "o/r", StartedAt: time.Now()})
			}
			if err != nil {
				r.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRigOff(t)
			o := r.offer()
			change(r)
			r.y.gh.loginAt = time.Time{} // Ask who is signed in.
			var known *Error
			if err := r.accept(o, true); !errors.As(err, &known) || known.Message == "" {
				t.Fatalf("got %v", err)
			}
			if r.state().Enabled {
				t.Fatal("it is on")
			}
		})
	}
}

// Issues that were synced before go on from where they were. Others from the
// time when it was off stay where they are.
func TestTurnedOnAgain(t *testing.T) {
	r := newRigOff(t)
	if err := r.accept(r.offer(), false); err != nil {
		t.Fatal(err)
	}
	iss := r.add("one", "")
	r.quiet()
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	r.gh.Change(1, func(i *fakegithub.Issue) { i.Body = "from there" })
	r.gh.Comment("eve", 1, "meanwhile")
	r.update(protocol.IssueUpdateParams{ID: iss.ID, Title: ptr("from here")})
	r.add("private", "")
	r.gh.Add("eve", "theirs", "")
	r.gh.Do(func() { r.gh.Issues[1].CreatedAt = time.Now().Add(-time.Hour) })
	r.sync()
	if got := r.issues()[0]; got.Description != "" {
		t.Fatalf("it came in while off: %+v", got)
	}
	if err := r.accept(r.offer(), false); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	here, there := r.issues(), r.onGitHub()
	if len(here) != 2 || len(there) != 2 || here[0].Description != "from there" || there[0].Title != "from here" || len(r.notes(iss.ID)) != 1 {
		t.Fatalf("here %+v\nthere %+v", here, there)
	}
}

// Turning it off wins over a start that still looks at the repository.
func TestStopDuringAStart(t *testing.T) {
	r := newRigOff(t)
	o := r.offer()
	looking, looked := make(chan struct{}), make(chan struct{})
	r.y.hooks.RepoOf = func(context.Context, protocol.Project) (string, error) {
		close(looking)
		<-looked
		return "o/r", nil
	}
	started := make(chan error)
	go func() { started <- r.accept(o, true) }()
	<-looking
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	close(looked)
	if err := <-started; err == nil || r.state().Enabled {
		t.Fatalf("it went on after it was turned off: %v", err)
	}
}

// So does removing the project, even if it is back before the start goes on. A
// start after that is a new one.
func TestArchiveDuringAStart(t *testing.T) {
	r := newRigOff(t)
	o := r.offer()
	repoOf := r.y.hooks.RepoOf
	looking, looked := make(chan struct{}), make(chan struct{})
	r.y.hooks.RepoOf = func(context.Context, protocol.Project) (string, error) {
		close(looking)
		<-looked
		return "o/r", nil
	}
	started := make(chan error)
	go func() { started <- r.accept(o, true) }()
	<-looking
	if err := r.y.Archive(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	if _, err := r.y.store.RestoreProject(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	close(looked)
	if err := <-started; err == nil || r.state().Enabled {
		t.Fatalf("it went on after the project was removed: %v", err)
	}
	r.y.hooks.RepoOf = repoOf
	if err := r.accept(o, true); err != nil || !r.state().Enabled {
		t.Fatalf("the start after it: %v", err)
	}
	if err := r.y.Archive(t.Context(), "no-such-project"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a project that isn't there: %v", err)
	}
}

// A folder that can't tell doesn't end or move a sync. The address that Nova
// knows can be from before the folder got another origin.
func TestSyncWithoutTheFolder(t *testing.T) {
	r := newRig(t, false)
	r.sync()
	r.repoErr = &FolderError{Known: "o/older", Reason: "The folder is gone.", Err: errors.New("no such file")}
	r.add("one", "")
	r.sync()
	if g := r.state(); !g.Enabled || g.RepoName != "o/r" || g.Progress.Problem != "" || len(r.onGitHub()) != 1 {
		t.Fatalf("%+v, %+v", g, r.onGitHub())
	}
	// Another repository under the name that the user agreed to isn't the same.
	r.gh.Do(func() { r.gh.RepoID = 88 })
	r.add("two", "")
	r.sync()
	if g := r.state(); g.Enabled || g.Progress.Problem == "" || len(r.onGitHub()) != 1 {
		t.Fatalf("it went on with another repository: %+v", g)
	}
}

func TestOfferWithoutTheFolder(t *testing.T) {
	r := newRigOff(t)
	r.repo, r.repoErr = "", &FolderError{Known: "o/r", Reason: "The folder is gone.", Err: errors.New("no such file")}
	o := r.offer()
	if o.Repo != "o/r" {
		t.Fatalf("%+v", o)
	}
	if err := r.accept(o, false); err != nil || !r.state().Enabled {
		t.Fatalf("%+v, %v", r.state(), err)
	}
	if err := r.y.Stop(t.Context(), r.project); err != nil {
		t.Fatal(err)
	}
	r.repoErr = &FolderError{Reason: "The folder is gone.", Err: errors.New("no such file")}
	if _, err := r.y.Offer(t.Context(), r.proj()); err == nil || err.Error() != "The folder is gone." {
		t.Fatalf("got %v", err)
	}
}
