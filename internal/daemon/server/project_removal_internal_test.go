package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// leftOnceArchived is the request of a client that leaves when the project is
// archived.
type leftOnceArchived struct {
	context.Context
	store   *store.Store
	project string
}

func (c leftOnceArchived) Err() error {
	if p, err := c.store.GetProject(context.Background(), c.project); err == nil && p.ArchivedAt == nil {
		return c.Context.Err()
	}
	return context.Canceled
}

// A project that is archived was removed, whatever becomes of the run that
// syncs its issues. All of GitHub is a fake here.
func TestProjectRemovalDoesNotFailWithItsSync(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	srv, err := New(Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", GitHubIssues: githubissues.NewClient(gh, githubissues.WithAPI(gh.URL))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	call := func(ctx context.Context, method string, params any) (any, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return srv.handleProjectRPC(ctx, protocol.Request{Method: method, Params: raw})
	}
	proj, err := srv.store.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		if err := srv.issueSync.Start(t.Context(), protocol.GitHubSyncStartParams{ProjectID: proj.ID, RepoID: gh.RepoID, Private: gh.Private, Account: gh.Account}); err != nil {
			t.Fatal(err)
		}
	}
	var hints atomic.Int32
	srv.engine.SetOnHint(func(h protocol.HintEvent) {
		if h.Table == protocol.TableProjects && h.Op == protocol.HintDelete && h.EntityID == proj.ID {
			hints.Add(1)
		}
		srv.sendIssuesSoon(h)
	})
	removed := func(ctx context.Context) {
		t.Helper()
		if _, err := call(ctx, protocol.MethodProjectDelete, protocol.IDParams{ID: proj.ID}); err != nil {
			t.Errorf("archived, but reported as %v", err)
		}
		if p, err := srv.store.GetProject(t.Context(), proj.ID); err != nil || p.ArchivedAt == nil || p.GitHubIssues.Enabled {
			t.Errorf("after the removal: %+v, %v", p, err)
		}
		if n := hints.Swap(0); n != 1 {
			t.Errorf("%d hints that it is gone", n)
		}
	}

	// The client leaves right after the project is archived.
	start()
	removed(leftOnceArchived{t.Context(), srv.store, proj.ID})
	if _, err := call(t.Context(), protocol.MethodProjectRestore, protocol.IDParams{ID: proj.ID}); err != nil {
		t.Fatal(err)
	}

	// GitHub takes longer to answer a write than the client waits.
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(release)
	gh.Do(func() {
		gh.CutOff = func(*http.Request) bool {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-answer
			return false
		}
	})
	start()
	if _, err := srv.store.CreateIssue(t.Context(), protocol.IssueCreateParams{ProjectID: proj.ID, Title: "one"}); err != nil {
		t.Fatal(err)
	}
	srv.issueSync.Kick()
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("nothing goes to GitHub")
	}
	done := make(chan struct{})
	go func() { defer close(done); removed(t.Context()) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("the removal waits for GitHub")
	}
	release()
	<-done

	// The answer of the write isn't lost, and nothing goes out after it.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		links, err := srv.store.GitHubIssueLinks(t.Context(), gh.RepoID)
		if err == nil && len(links) == 1 && links[0].Number == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the answer is lost: %+v, %v", links, err)
		}
	}
}
