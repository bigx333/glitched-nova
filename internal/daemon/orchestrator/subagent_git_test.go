package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

func TestSubagentPublicationAndStack(t *testing.T) {
	ctx := t.Context()
	e, root := subagentFixture(t)
	// All network operations are replaced with a local record of the refspec.
	bin := filepath.Join(t.TempDir(), "git-stub")
	record := filepath.Join(t.TempDir(), "pushed")
	t.Setenv("NOVA_TEST_PUSH", record)
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
case "$1" in
ls-remote)
 printf '%s\trefs/heads/main\n' "$(git rev-parse refs/heads/main)"
 if test -f "$NOVA_TEST_PUSH"; then cat "$NOVA_TEST_PUSH"; fi
 exit 0;;
push)
 test "$2" = "--no-follow-tags" && test "$3" = "--" && test "$4" = "origin" || exit 1
 printf '%s\t%s\n' "${5%%:*}" "${5#*:}" > "$NOVA_TEST_PUSH"
 exit 0;;
esac
exec git "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	e.git = git.NewRunner(git.WithGitBinary(bin))
	e.worktrees = git.NewWorktreeManager(e.git, t.TempDir(), "")
	run := func(dir string, args ...string) string {
		t.Helper()
		v, err := e.git.RunText(ctx, dir, git.PriorityInteractive, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	repo := root.WorktreePath
	run(repo, "init", "-b", "main")
	run(repo, "config", "user.name", "Nova")
	run(repo, "config", "user.email", "test@example.org")
	run(repo, "commit", "--allow-empty", "-m", "base")
	run(repo, "remote", "add", "origin", "git@github.com:org/repo.git")
	fresh := func(stack string) protocol.Thread {
		t.Helper()
		d, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "ship"})
		if err != nil {
			t.Fatal(err)
		}
		started, err := e.StartSubagent(ctx, protocol.SubagentStartParams{ParentThreadID: root.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementFresh, StackOn: stack})
		if err != nil {
			t.Fatal(err)
		}
		settleSubagent(t, e, started, protocol.RunStatusCompleted)
		return started.Thread
	}
	child := fresh("")
	dir := child.WorktreePath
	params := protocol.SubagentOpenPRParams{ParentThreadID: root.ID, Ref: "1", Title: "Changes"}
	calls := 0
	prState := protocol.PullStateOpen
	create := func(_ context.Context, p protocol.PRCreateParams) (protocol.PullRequest, error) {
		calls++
		if p.HeadBranch != child.Branch || p.ThreadID != child.ID || p.BaseBranch != "main" || p.RepoPath != dir {
			t.Fatalf("PR params %+v", p)
		}
		return protocol.PullRequest{ID: "org/repo#42", Number: 42, State: prState, RepoFullName: "org/repo", HeadBranch: p.HeadBranch, BaseBranch: p.BaseBranch}, nil
	}
	detail := func(_ context.Context, _ string, num int, repoFull string) (protocol.PullRequest, error) {
		if repoFull != "org/repo" {
			t.Fatalf("detail repo = %q, want org/repo", repoFull)
		}
		return protocol.PullRequest{ID: "org/repo#42", Number: num, State: prState, RepoFullName: repoFull, HeadBranch: child.Branch, BaseBranch: "main"}, nil
	}
	write := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".nova/drive/hidden")
	if _, err := e.OpenSubagentPR(ctx, params, create, detail); err == nil || !strings.Contains(err.Error(), "Drive") {
		t.Fatalf("forbidden working path: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, ".nova/drive/hidden")); err != nil {
		t.Fatal(err)
	}
	write("first")
	pr, err := e.OpenSubagentPR(ctx, params, create, detail)
	if err != nil || pr.Number != 42 {
		t.Fatalf("publish %+v %v", pr, err)
	}
	th, err := e.store.GetThread(ctx, child.ID)
	if err != nil || !th.Subagent.Pushed || th.Subagent.PullRequest == nil || th.Subagent.PullRequest.Number != 42 {
		t.Fatalf("published summary %+v %v", th.Subagent, err)
	}
	stack := fresh("Subagent 1")
	if stack.Subagent.StackOnThreadID != child.ID || stack.Subagent.BaseBranch != child.Branch || run(stack.WorktreePath, "rev-parse", "HEAD") != pr.HeadSHA {
		t.Fatal("stack did not start from published head")
	}
	write("second")
	updated, err := e.OpenSubagentPR(ctx, params, create, detail)
	if err != nil || updated.HeadSHA == pr.HeadSHA || calls != 1 {
		t.Fatalf("update %+v %v calls=%d", updated, err, calls)
	}
	// A merged or closed linked PR must reject follow-up publication before pushing.
	prState = protocol.PullStateMerged
	write("third")
	if _, err := e.OpenSubagentPR(ctx, params, create, detail); err == nil || !strings.Contains(err.Error(), "merged") {
		t.Fatalf("published to merged PR: %v", err)
	}
	_ = os.Remove(filepath.Join(dir, "third"))
	prState = protocol.PullStateOpen
	write(".nova/artifacts/hidden")
	run(dir, "add", "-A")
	run(dir, "commit", "-m", "forbidden intermediate")
	run(dir, "rm", ".nova/artifacts/hidden")
	run(dir, "commit", "-m", "remove")
	if _, err := e.OpenSubagentPR(ctx, params, create, detail); err == nil || !strings.Contains(err.Error(), "artifact") {
		t.Fatalf("forbidden history: %v", err)
	}
	run(dir, "remote", "set-url", "--push", "origin", "git@github.com:other/repo.git")
	if _, err := e.OpenSubagentPR(ctx, params, create, detail); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("wrong remote: %v", err)
	}
}
