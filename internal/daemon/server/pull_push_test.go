package server_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// A pull request is of what GitHub has, so the branch is pushed first. The
// remote is a bare repository on disk, and gh a stand-in that notes its calls.
func TestCreatingAPullRequestPushesFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, bare, bin := initTempGitRepo(t), t.TempDir(), t.TempDir()
	run := func(in string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@nova.local"}, args...)...)
		cmd.Dir = in
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(bare, "init", "-q", "--bare")
	run(dir, "remote", "add", "origin", bare)
	run(dir, "push", "-q", "origin", "main")
	run(dir, "checkout", "-qb", "feat/one")

	gh, log, broken := filepath.Join(bin, "gh"), filepath.Join(bin, "log"), filepath.Join(bin, "broken")
	testscript.Write(t, gh, "#!/bin/sh\n[ \"$1 $2\" = 'pr create' ] || exit 1\necho \"$*\" >> '"+log+"'\n[ -e '"+broken+"' ] && echo 'no permission' >&2 && exit 1\necho https://github.com/org/repo/pull/73\n")
	created := func() int {
		out, _ := os.ReadFile(log)
		return strings.Count(string(out), "pr create")
	}
	srv := startPoolServer(t, ctx, server.Config{Pulls: git.NewPullsClient(nil, git.WithGHBinary(gh))})
	c := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	create := func() (protocol.PRCreateResult, error) {
		var res protocol.PRCreateResult
		err := c.Call(ctx, protocol.MethodPRPushCreate, protocol.PRCreateParams{RepoPath: dir, Title: "One", BaseBranch: "main", HeadBranch: "HEAD"}, &res)
		return res, err
	}
	refused := func(why string, gone int) {
		t.Helper()
		if _, err := create(); err == nil || !strings.Contains(err.Error(), why) || created() != gone {
			t.Fatalf("got %v after %d calls of gh, want %q after %d", err, created(), why, gone)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("feat/one has no commits that main doesn't have. 1 file uncommitted. Commit first.", 0)

	run(dir, "commit", "-q", "--allow-empty", "-m", "One")
	var d protocol.PullDraft
	if err := c.Call(ctx, protocol.MethodPRDraft, protocol.PullDraftParams{WorktreePath: dir, BaseBranch: "main"}, &d); err != nil || d.Title != "One" || d.Uncommitted != 1 {
		t.Fatalf("suggests %+v, %v", d, err)
	}

	// Without a push there is no pull request.
	run(dir, "remote", "set-url", "--push", "origin", filepath.Join(bin, "nowhere"))
	refused("no pull request was created, as pushing feat/one failed", 0)
	run(dir, "remote", "set-url", "--push", "origin", bare)

	res, err := create()
	if err != nil || res.Number != 73 || res.Pushed != "feat/one" || res.Uncommitted != 1 || created() != 1 {
		t.Fatalf("got %+v, %v", res, err)
	}
	if got, want := run(bare, "rev-parse", "refs/heads/feat/one"), run(dir, "rev-parse", "HEAD"); got != want {
		t.Fatalf("the remote has %s, not %s", got, want)
	}

	if err := os.WriteFile(broken, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	refused("pushed feat/one, but no pull request was created", 2)
	run(dir, "stash", "-qu")
	run(dir, "checkout", "-q", "main")
	refused("main is the branch that the pull request would go into", 2)

	// A merge names what the user saw, or gh isn't even asked.
	if err := c.Call(ctx, protocol.MethodPRMergeSeen, protocol.PRMergeParams{RepoPath: dir, Number: 73, HeadSHA: "abc"}, nil); err == nil || !strings.Contains(err.Error(), "didn't say which pull request you saw") {
		t.Fatalf("a merge of nothing named: %v", err)
	}
}
