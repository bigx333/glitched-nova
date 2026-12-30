package server_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/githubissues/fakegithub"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestGitHubSyncOverRPC(t *testing.T) {
	t.Parallel()
	gh := fakegithub.New(t)
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", GitHubIssues: githubissues.NewClient(gh, githubissues.WithAPI(gh.URL))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	dir := t.TempDir()
	inDir := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	inDir("init", "-q")
	proj, err := user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, p, out any) error { return user.Call(t.Context(), method, p, out) }
	var offer protocol.GitHubSyncOffer
	of := protocol.GitHubSyncParams{ProjectID: proj.ID}
	if err := call(protocol.MethodProjectGitHubSyncOffer, of, &offer); err == nil || !strings.Contains(err.Error(), "no repository on GitHub") {
		t.Fatalf("without a remote: %v", err)
	}
	inDir("remote", "add", "origin", "git@github.com:o/r.git")
	if err := call(protocol.MethodProjectGitHubSyncOffer, of, &offer); err != nil || offer.Repo != "o/r" || !offer.Private {
		t.Fatalf("%+v, %v", offer, err)
	}
	// Git can be told to use another place than the one that origin names.
	inDir("config", "url.https://example.com/.insteadOf", "git@github.com:")
	if err := call(protocol.MethodProjectGitHubSyncOffer, of, nil); err == nil {
		t.Fatal("it went by what Git doesn't use")
	}
	inDir("config", "--unset", "url.https://example.com/.insteadOf")
	start := protocol.GitHubSyncStartParams{ProjectID: proj.ID, RepoID: offer.RepoID, Private: true, Account: offer.Account}
	agent := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	for _, m := range []string{protocol.MethodProjectGitHubSyncOffer, protocol.MethodProjectGitHubSyncStart, protocol.MethodProjectGitHubSyncStop} {
		if err := agent.Call(t.Context(), m, start, nil); err == nil {
			t.Errorf("an agent can call %s", m)
		}
	}
	var now protocol.Project
	if err := call(protocol.MethodProjectGitHubSyncStart, start, &now); err != nil || now.GitHubIssues == nil || !now.GitHubIssues.Enabled || now.GitHubIssues.Repo != "o/r" {
		t.Fatalf("%+v, %v", now.GitHubIssues, err)
	}
	if _, err := user.IssueCreate(t.Context(), protocol.IssueCreateParams{ProjectID: proj.ID, Title: "one"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, func() bool {
		n := 0
		gh.Do(func() { n = len(gh.Issues) })
		return n == 1
	}, "the issue didn't go out soon")
	if _, err := user.ProjectDelete(t.Context(), proj.ID); err != nil {
		t.Fatal(err)
	}
	back, err := user.ProjectRestore(t.Context(), proj.ID)
	if err != nil || back.GitHubIssues.Enabled || back.GitHubIssues.Problem == "" {
		t.Fatalf("after deleting the project: %+v, %v", back.GitHubIssues, err)
	}
}

func TestSandboxNeverSyncsWithGitHub(t *testing.T) {
	t.Parallel()
	srv := startTestSandbox(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	err = user.Call(t.Context(), protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: proj.ID}, nil)
	if err == nil || !strings.Contains(err.Error(), "Only the Nova hub") {
		t.Fatalf("got %v", err)
	}
}
