package server_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// With Nova's data folder inside a checkout, no git request may tell, store or
// change what is in it.
func TestServer_GitLeavesDataDirAlone(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\n")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"},
		{"add", "a.txt"}, {"commit", "-q", "-m", "first"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const secret, patch = "data/secrets/env", "diff --git a/data/secrets/env b/data/secrets/env\nnew file mode 100644\n--- /dev/null\n+++ b/data/secrets/env\n@@ -0,0 +1,1 @@\n+KEY=x\n"
	srv, err := server.New(server.Config{
		DataDir: filepath.Join(repo, "data"), ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", BuildID: "test-build-1",
		Registry: provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	write(secret, "KEY=x\n")
	write("data/scratch/note/n.txt", "n\n")
	write("new.txt", "new\n")

	// A folder inside the data folder that clients may open still works.
	for _, dir := range []string{repo, filepath.Join(repo, "data", "scratch", "note")} {
		st, err := cli.GitStatus(ctx, protocol.GitStatusParams{WorktreePath: dir})
		if err != nil || !slices.Equal(st.Untracked, []string{"new.txt"}) {
			t.Errorf("git.status of %s = %+v, %v", dir, st, err)
		}
		diff, err := cli.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: dir})
		if err != nil || len(diff.Files) != 1 || diff.Files[0].Path != "new.txt" {
			t.Errorf("git.diff of %s = %+v, %v", dir, diff, err)
		}
	}

	// git would look up from the private folder and find the checkout.
	private := filepath.Join(repo, "data", "secrets")
	for method, params := range map[string]any{
		protocol.MethodGitStatus:      protocol.GitStatusParams{WorktreePath: private},
		protocol.MethodGitBranches:    protocol.GitStatusParams{WorktreePath: private},
		protocol.MethodGitDiff:        protocol.GitDiffParams{WorktreePath: private},
		protocol.MethodGitCheckout:    protocol.GitCheckoutParams{WorktreePath: private, Branch: "other", Create: true},
		protocol.MethodGitCommit:      protocol.GitCommitParams{WorktreePath: private, Message: "secrets"},
		protocol.MethodGitCommitFiles: protocol.GitCommitParams{WorktreePath: private, Message: "secrets", Paths: []string{filepath.Join(repo, secret)}},
		protocol.MethodGitLog:         protocol.GitLogParams{WorktreePath: private},
		protocol.MethodGitPush:        protocol.GitPushParams{WorktreePath: private},
		protocol.MethodGitRevert:      protocol.GitRevertParams{WorktreePath: private, Path: secret, PatchSHA: git.PatchDigest(patch)},
	} {
		wantForbidden(t, method+" in a private folder", cli.Call(ctx, method, params, nil))
	}
	watch := func(dir string) (*protocol.DeltaEvent, error) {
		stream, err := cli.SubscribeGit(ctx, protocol.SubscribeGitParams{WorktreePath: dir})
		if err != nil {
			return nil, err
		}
		defer stream.Cancel()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for i := 0; ; i++ {
			// Written until it is seen, as the watch begins some time after the call.
			write(secret, "KEY=x\n"+string(rune('a'+i%26)))
			write("new.txt", "new\n"+string(rune('a'+i%26)))
			var ev protocol.RealtimeEvent
			next, stop := context.WithTimeout(wait, 2*time.Second)
			ok, err := stream.NextContext(next, &ev)
			stop()
			if ok && err == nil && ev.Delta != nil && ev.Delta.GitChange != nil {
				return ev.Delta, nil
			}
			if !errors.Is(err, context.DeadlineExceeded) || wait.Err() != nil {
				return nil, err
			}
		}
	}
	if ev, err := watch(repo); err != nil || !slices.Equal(ev.GitChange.DirtyPaths, []string{"new.txt"}) {
		t.Errorf("subscribe.git = %+v, %v", ev, err)
	}
	_, err = watch(private)
	wantForbidden(t, "subscribe.git in a private folder", err)

	write(secret, "KEY=x\n")
	wantForbidden(t, "git.revert", cli.Call(ctx, protocol.MethodGitRevert, protocol.GitRevertParams{WorktreePath: repo, Path: secret, PatchSHA: git.PatchDigest(patch)}, nil))
	if got, err := os.ReadFile(filepath.Join(repo, secret)); err != nil || string(got) != "KEY=x\n" {
		t.Errorf("the secret is %q, %v after the revert", got, err)
	}
	// Without files it isn't a commit of all.
	if err := cli.Call(ctx, protocol.MethodGitCommitFiles, protocol.GitCommitParams{WorktreePath: repo, Message: "none"}, nil); err == nil {
		t.Error("git.commitFiles without files committed")
	}
	if err := cli.Call(ctx, protocol.MethodGitCommitFiles, protocol.GitCommitParams{WorktreePath: repo, Message: "secret", Paths: []string{filepath.Join(repo, secret)}}, nil); err == nil {
		t.Error("git.commitFiles committed a file of the data folder")
	}
	if _, err := cli.GitCommit(ctx, protocol.GitCommitParams{WorktreePath: repo, Message: "all"}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "ls-files").Output(); err != nil || string(out) != "a.txt\nnew.txt\n" {
		t.Errorf("after git.commit the repository has %q, %v", out, err)
	}

	// Records and commits from before the folder was left out.
	for _, args := range [][]string{{"add", "-f", secret}, {"commit", "-q", "-m", "secrets"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, scope := range []protocol.DiffScope{protocol.DiffScopeTurn, protocol.DiffScopePRPreview} {
		_, err := cli.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: repo, Scope: scope, FromSHA: git.EmptyTreeSHA, ToSHA: "HEAD:data"})
		wantForbidden(t, string(scope)+" diff of a folder of a commit", err)
		diff, err := cli.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: repo, Scope: scope, FromSHA: "HEAD~1", ToSHA: "HEAD"})
		if err != nil || len(diff.Files) != 0 {
			t.Errorf("%s diff of the commit = %+v, %v", scope, diff, err)
		}
	}
	proj, err := srv.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "p", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	th, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "t", WorktreePath: repo})
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(repo, "data", "snapshots", "t", "s", "objects")
	write("data/snapshots/t/s/without-data-folder", "")
	cp, err := srv.Store().CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: th.ID, TurnIndex: 1, TreeSHA: "b", BaseSHA: "a", StorePath: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().CreateTurnDiff(ctx, th.ID, protocol.TurnDiff{TurnIndex: 1, CheckpointID: cp.ID, FromSHA: "a", ToSHA: "b", ChangedPaths: []string{secret, "new.txt"}}); err != nil {
		t.Fatal(err)
	}
	var turns protocol.GitTurnsResult
	if err := cli.Call(ctx, protocol.MethodGitTurns, protocol.IDParams{ID: th.ID}, &turns); err != nil || len(turns.Turns) != 1 || !slices.Equal(turns.Turns[0].ChangedPaths, []string{"new.txt"}) {
		t.Errorf("git.turns = %+v, %v", turns, err)
	}
}
