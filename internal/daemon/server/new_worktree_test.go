package server_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// Every thread that asks for a new worktree gets its own, and returns to it (CAP-141).
func TestThreadsOfOneTitleHaveTheirOwnWorktrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTempGitRepo(t)
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Own", Code: "OWN", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	made := make([]*protocol.Thread, 3)
	errs := make([]error, len(made))
	var wg sync.WaitGroup
	for i := range made {
		wg.Go(func() {
			made[i], errs[i] = cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Same", WorktreeMode: "worktree"})
		})
	}
	wg.Wait()
	seen := map[string]bool{repo: true}
	for i, th := range made {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if seen[th.WorktreePath] {
			t.Fatalf("two threads work in %s", th.WorktreePath)
		}
		seen[th.WorktreePath] = true
	}
	fork, err := cli.ThreadFork(ctx, protocol.ThreadForkParams{ThreadID: made[0].ID, Title: "Same", NewWorktree: true})
	if err != nil || seen[fork.WorktreePath] {
		t.Errorf("the fork works in %+v (%v)", fork, err)
	}

	// To the checkout and back, under another title.
	for _, th := range made {
		title, checkout, worktree := "Renamed", "checkout", "worktree"
		if moved, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: &title, WorktreeMode: &checkout}); err != nil || moved.WorktreePath == th.WorktreePath {
			t.Fatalf("to the checkout: %+v, %v", moved, err)
		}
		if back, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, WorktreeMode: &worktree}); err != nil || back.WorktreePath != th.WorktreePath || back.Branch != th.Branch {
			t.Errorf("back in %+v (%v), want %s", back, err, th.WorktreePath)
		}
	}
}

// The pull request of a project's second repository is fetched there, and its
// thread returns to that repository's worktree (CAP-141).
func TestPullOfTheSecondRepository(t *testing.T) {
	t.Parallel()
	for name, repo := range map[string]string{"by its name": "Org/second", "renamed": "org/new"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testPullOfTheSecondRepository(t, repo)
		})
	}
}

func testPullOfTheSecondRepository(t *testing.T, repo string) {
	ctx := context.Background()
	gh := filepath.Join(t.TempDir(), "gh")
	testscript.Write(t, gh, "#!/bin/sh\ncase \"$*\" in *' repos/org/second '*) echo org/new ;; *) exit 1 ;; esac\n")
	pulls := git.NewPullsClient(nil, git.WithGHBinary(gh))
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, second := initTempGitRepo(t), initTempGitRepo(t)
	head := git(origin, "rev-parse", "HEAD")
	git(origin, "update-ref", "refs/pull/7/head", head)
	git(origin, "update-ref", "refs/heads/feature", head)
	git(second, "remote", "add", "origin", "https://github.com/org/second.git")
	git(second, "config", "url."+origin+".insteadOf", "https://github.com/org/second.git")
	srv := startPoolServer(t, ctx, server.Config{Pulls: pulls})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Two", Code: "TWO", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().UpsertProjectRepo(ctx, protocol.ProjectRepo{ProjectID: proj.ID, Name: "second", RepoFullName: "org/second", LocalPath: second}); err != nil {
		t.Fatal(err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "PR #7", Pull: &protocol.PullHead{Repo: repo, Number: 7, Branch: "feature"}})
	if err != nil {
		t.Fatal(err)
	}
	if th.Branch != "feature" || git(th.WorktreePath, "rev-parse", "HEAD") != head {
		t.Errorf("the thread is on %s in %s", th.Branch, th.WorktreePath)
	}
	for _, mode := range []string{"checkout", "worktree"} {
		if th, err = cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, WorktreeMode: &mode}); err != nil {
			t.Fatal(err)
		}
	}
	if th.Branch != "feature" || git(th.WorktreePath, "rev-parse", "HEAD") != head {
		t.Errorf("the thread returned to %s", th.WorktreePath)
	}
}

// A thread or Captain without a mode stays out of the project's checkout, unless Git can
// make no worktree of it (CAP-141, CAP-146).
func TestThreadWithoutAModeGetsAWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	unborn := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", unborn).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, c := range []struct{ code, folder, mode, want string }{
		{"REPO", initTempGitRepo(t), "", "worktree"},
		{"PICK", initTempGitRepo(t), "checkout", "checkout"},
		{"FOLD", t.TempDir(), "", "checkout"},
		{"NONE", unborn, "", "checkout"},
	} {
		proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: c.code, Code: c.code, RootPath: c.folder})
		if err != nil {
			t.Fatal(err)
		}
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "T", WorktreeMode: c.mode, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Errorf("%s: %v", c.code, err)
			continue
		}
		if th.WorktreeMode != c.want || (th.WorktreePath == proj.RootPath) != (c.want == "checkout") {
			t.Errorf("%s works in %s (%s), want %s", c.code, th.WorktreePath, th.WorktreeMode, c.want)
		}
		for name, create := range map[string]func() (*protocol.Thread, error){
			"captain.create": func() (*protocol.Thread, error) {
				return cli.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: proj.ID, Title: "T", WorktreeMode: c.mode, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			},
			"thread.create": func() (*protocol.Thread, error) {
				return cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, ProjectID: proj.ID, Title: "T", WorktreeMode: c.mode, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			},
		} {
			captain, err := create()
			if err != nil {
				t.Errorf("%s: Captain with %s: %v", c.code, name, err)
			} else if captain.WorktreeMode != c.want || (captain.WorktreePath == proj.RootPath) != (c.want == "checkout") || captain.WorktreePath == th.WorktreePath && c.want == "worktree" {
				t.Errorf("%s: a Captain with %s works in %s (%s), want %s", c.code, name, captain.WorktreePath, captain.WorktreeMode, c.want)
			}
		}
		if c.code != "REPO" {
			continue
		}
		made, err := cli.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: th.ID, Actions: []protocol.ReplyActionInput{{Label: "Next", Prompt: "Go on.", Target: protocol.ReplyActionTargetThread}}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := cli.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: th.ID, ActionID: made.Actions[0].ID})
		if err != nil || res.Thread.WorktreeMode != "worktree" || res.Thread.WorktreePath == th.WorktreePath {
			t.Errorf("the reply action works in %+v (%v)", res, err)
		}
	}
}

// NEW-05. Both clients archive and delete through the same hub. A clean
// shared checkout and a dirty checkout with no other user must both survive.
func TestClosingAThreadKeepsItsWorktree(t *testing.T) {
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Paint", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"archive", "delete"} {
		for _, kind := range []string{"shared", "dirty"} {
			t.Run(action+"/"+kind, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: action + " " + kind, WorktreeMode: "worktree"})
				if err != nil {
					t.Fatal(err)
				}
				path := th.WorktreePath
				if path == "" || path == proj.RootPath {
					t.Fatalf("expected a separate worktree, got %q", path)
				}
				file := filepath.Join(path, "README.md")
				want := "# Nova Test Repo\n"
				var other *protocol.Thread
				if kind == "shared" {
					other, err = cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Review", WorktreeMode: "existing_worktree", WorktreePath: path})
					if err != nil {
						t.Fatal(err)
					}
				} else {
					want = "work in progress\n"
					if err := os.WriteFile(file, []byte(want), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if action == "archive" {
					_, err = cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: th.ID, Value: true})
				} else {
					_, err = cli.ThreadDelete(ctx, th.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := cli.ThreadGet(ctx, th.ID)
				if action == "archive" {
					if err != nil || got.ArchivedAt == nil {
						t.Fatalf("expected archived thread %s, got %+v, err = %v", th.ID, got, err)
					}
				} else {
					wantRefusal(t, "get deleted thread", err, protocol.ErrCodeNotFound)
				}
				if other != nil {
					got, err := cli.ThreadGet(ctx, other.ID)
					if err != nil || got.WorktreePath != path {
						t.Fatalf("remaining thread = %+v, err = %v", got, err)
					}
				}
				if data, err := os.ReadFile(file); err != nil || string(data) != want {
					t.Errorf("after %s: %s contains %q, err = %v", action, file, data, err)
				}
			})
		}
	}
}
