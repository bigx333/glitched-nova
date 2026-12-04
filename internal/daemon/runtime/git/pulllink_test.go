package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestLinkPullsToThreads(t *testing.T) {
	r := NewRunner()
	dir := initTestRepo(t, r)
	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		out, _, err := r.Run(ctx, dir, PriorityInteractive, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, msg string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(msg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", file)
		run("commit", "-m", msg)
		return run("rev-parse", "HEAD")
	}

	// An old PR already merged into main with a merge commit: its head is in
	// every later branch's history and must not link to them.
	run("checkout", "-b", "old-feature")
	oldHead := commit("old.txt", "old feature")
	run("checkout", "main")
	run("merge", "--no-ff", "-m", "merge old", "old-feature")
	run("update-ref", "refs/remotes/origin/main", "main")

	// Crew A: worktree branch pushed as HEAD:fix/steer-reply-new-message,
	// then one more local commit on top.
	run("checkout", "-b", "glitched-nova/51-steered-reply")
	steerHead := commit("steer.txt", "steer fix")
	commit("steer2.txt", "unpushed follow-up")

	// Crew B: unrelated branch with its own PR under the same name.
	run("checkout", "main")
	run("checkout", "-b", "glitched-nova/52-other")
	otherHead := commit("other.txt", "other fix")

	// Two fresh threads whose branches point at the same commit.
	run("checkout", "main")
	run("checkout", "-b", "twin-a")
	twinHead := commit("twin.txt", "twin")
	run("branch", "twin-b")
	run("checkout", "main")

	pulls := []protocol.PullRequest{
		{ID: "steer", HeadBranch: "fix/steer-reply-new-message", BaseBranch: "main", HeadSHA: steerHead},
		{ID: "other", HeadBranch: "glitched-nova/52-other", BaseBranch: "main", HeadSHA: "deadbeef"},
		{ID: "old", HeadBranch: "old-feature-remote", BaseBranch: "main", HeadSHA: oldHead},
		{ID: "twin", HeadBranch: "twin-remote", BaseBranch: "main", HeadSHA: twinHead},
		{ID: "foreign", HeadBranch: "someone-else", BaseBranch: "main", HeadSHA: "0123456789abcdef"},
		{ID: "preset", HeadBranch: "x", BaseBranch: "main", HeadSHA: otherHead, LinkedThreadID: "thr_keep"},
	}
	cands := []PullLinkCandidate{
		{ThreadID: "thr_a", Branch: "glitched-nova/51-steered-reply"},
		{ThreadID: "thr_b", Branch: "glitched-nova/52-other"},
		{ThreadID: "thr_main", Branch: "main"},
		{ThreadID: "thr_twin_a", Branch: "twin-a"},
		{ThreadID: "thr_twin_b", Branch: "twin-b"},
	}
	r.LinkPullsToThreads(ctx, dir, pulls, cands)

	want := map[string]string{
		"steer":   "thr_a",    // head SHA reachable from crew A's branch despite different name
		"other":   "thr_b",    // branch name match
		"old":     "",         // merged into base: shared history, no link
		"twin":    "",         // two threads equally close: ambiguous, no link
		"foreign": "",         // unknown commit
		"preset":  "thr_keep", // existing link preserved
	}
	for _, pr := range pulls {
		if pr.LinkedThreadID != want[pr.ID] {
			t.Errorf("pull %s: LinkedThreadID = %q, want %q", pr.ID, pr.LinkedThreadID, want[pr.ID])
		}
	}
}

func TestLinkPullsToThreadsWithoutBaseRefMatchesTipOnly(t *testing.T) {
	r := NewRunner()
	dir := initTestRepo(t, r)
	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		out, _, err := r.Run(ctx, dir, PriorityInteractive, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	root := run("rev-parse", "HEAD")
	run("checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "f.txt")
	run("commit", "-m", "feature")
	tip := run("rev-parse", "HEAD")

	pulls := []protocol.PullRequest{
		{ID: "tip", HeadBranch: "pushed-name", BaseBranch: "release", HeadSHA: tip},
		{ID: "root", HeadBranch: "elsewhere", BaseBranch: "release", HeadSHA: root},
	}
	r.LinkPullsToThreads(ctx, dir, pulls, []PullLinkCandidate{{ThreadID: "thr_f", Branch: "feature"}})
	if pulls[0].LinkedThreadID != "thr_f" {
		t.Errorf("tip pull: got %q, want thr_f", pulls[0].LinkedThreadID)
	}
	if pulls[1].LinkedThreadID != "" {
		t.Errorf("root pull: got %q, want unlinked", pulls[1].LinkedThreadID)
	}
}
