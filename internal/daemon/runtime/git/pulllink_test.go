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
	r.LinkPullsToThreads(ctx, dir, "main", pulls, cands)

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
	r.LinkPullsToThreads(ctx, dir, "", pulls, []PullLinkCandidate{{ThreadID: "thr_f", Branch: "feature"}})
	if pulls[0].LinkedThreadID != "thr_f" {
		t.Errorf("tip pull: got %q, want thr_f", pulls[0].LinkedThreadID)
	}
	if pulls[1].LinkedThreadID != "" {
		t.Errorf("root pull: got %q, want unlinked", pulls[1].LinkedThreadID)
	}
}

// linkRepo is a test repo with helpers for building branch topologies.
type linkRepo struct {
	t   *testing.T
	r   *Runner
	dir string
}

func newLinkRepo(t *testing.T) *linkRepo {
	r := NewRunner()
	return &linkRepo{t: t, r: r, dir: initTestRepo(t, r)}
}

func (l *linkRepo) runIn(dir string, args ...string) string {
	l.t.Helper()
	out, _, err := l.r.Run(context.Background(), dir, PriorityInteractive, nil, args...)
	if err != nil {
		l.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func (l *linkRepo) run(args ...string) string { l.t.Helper(); return l.runIn(l.dir, args...) }

func (l *linkRepo) commitIn(dir, file string) string {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644); err != nil {
		l.t.Fatal(err)
	}
	l.runIn(dir, "add", file)
	l.runIn(dir, "commit", "-m", file)
	return l.runIn(dir, "rev-parse", "HEAD")
}

// Stacked PRs: the lower PR's head branch is the upper PR's base. The lower
// PR must still link to its own thread, not be subtracted as a base.
func TestLinkPullsToThreadsStackedPRs(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")

	l.run("checkout", "-b", "glitched-nova/51-steer")
	lowerHead := l.commitIn(l.dir, "lower.txt")
	l.run("update-ref", "refs/remotes/origin/fix/steer-reply-new-message", lowerHead)

	l.run("checkout", "-b", "glitched-nova/53-acks")
	upperHead := l.commitIn(l.dir, "upper.txt")
	l.run("update-ref", "refs/remotes/origin/fix/claude-steer-acks", upperHead)
	l.run("checkout", "main")

	pulls := []protocol.PullRequest{
		{ID: "lower", HeadBranch: "fix/steer-reply-new-message", BaseBranch: "main", HeadSHA: lowerHead},
		{ID: "upper", HeadBranch: "fix/claude-steer-acks", BaseBranch: "fix/steer-reply-new-message", HeadSHA: upperHead},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_51", Branch: "glitched-nova/51-steer"},
		{ThreadID: "thr_53", Branch: "glitched-nova/53-acks"},
	})
	if pulls[0].LinkedThreadID != "thr_51" {
		t.Errorf("lower stacked PR: got %q, want thr_51 (closest tip, not the upper thread)", pulls[0].LinkedThreadID)
	}
	if pulls[1].LinkedThreadID != "thr_53" {
		t.Errorf("upper stacked PR: got %q, want thr_53", pulls[1].LinkedThreadID)
	}
}

// A crew's worktree moved off the thread's recorded branch: one onto a new
// branch (PR head named after it), one detached (PR head named differently).
func TestLinkPullsToThreadsUsesWorktreeHead(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")
	root := t.TempDir()

	// Thread A: recorded branch feat/sent-thumbnails; worktree now on fix/sent-thumbnail-review.
	wtA := filepath.Join(root, "wt-a")
	l.run("worktree", "add", "-b", "feat/sent-thumbnails", wtA)
	l.commitIn(wtA, "a1.txt")
	l.runIn(wtA, "checkout", "-b", "fix/sent-thumbnail-review")
	aHead := l.commitIn(wtA, "a2.txt")

	// Thread B: recorded branch glitched-nova/PR-42; worktree moved to another
	// branch with an extra commit, and the PR was pushed under a third name.
	wtB := filepath.Join(root, "wt-b")
	l.run("worktree", "add", "-b", "glitched-nova/PR-42", wtB, "main")
	l.commitIn(wtB, "b1.txt")
	l.runIn(wtB, "checkout", "-b", "local/busy-delivery")
	bHead := l.commitIn(wtB, "b2.txt")

	// Thread C: detached worktree HEAD.
	wtC := filepath.Join(root, "wt-c")
	l.run("worktree", "add", "-b", "glitched-nova/c", wtC, "main")
	l.runIn(wtC, "checkout", "--detach")
	cHead := l.commitIn(wtC, "c1.txt")

	pulls := []protocol.PullRequest{
		{ID: "a", HeadBranch: "fix/sent-thumbnail-review", BaseBranch: "main", HeadSHA: aHead},
		{ID: "b", HeadBranch: "fix/review-comment-busy-delivery", BaseBranch: "main", HeadSHA: bHead},
		{ID: "c", HeadBranch: "fix/detached-push", BaseBranch: "main", HeadSHA: cHead},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_a", Branch: "feat/sent-thumbnails", WorktreePath: wtA},
		{ThreadID: "thr_b", Branch: "glitched-nova/PR-42", WorktreePath: wtB},
		{ThreadID: "thr_c", Branch: "glitched-nova/c", WorktreePath: wtC},
	})
	for i, want := range []string{"thr_a", "thr_b", "thr_c"} {
		if pulls[i].LinkedThreadID != want {
			t.Errorf("pull %s: got %q, want %q", pulls[i].ID, pulls[i].LinkedThreadID, want)
		}
	}
}

func TestLinkPullsToThreadsSkipsDefaultAndAmbiguousBranches(t *testing.T) {
	l := newLinkRepo(t)
	pulls := []protocol.PullRequest{
		{ID: "rel", HeadBranch: "main", BaseBranch: "release"},
		{ID: "shared", HeadBranch: "shared-topic", BaseBranch: "main"},
		{ID: "unique", HeadBranch: "unique-topic", BaseBranch: "main"},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_main", Branch: "main"},
		{ThreadID: "thr_s1", Branch: "shared-topic"},
		{ThreadID: "thr_s2", Branch: "shared-topic"},
		{ThreadID: "thr_u", Branch: "unique-topic"},
	})
	if pulls[0].LinkedThreadID != "" {
		t.Errorf("default branch PR must not link, got %q", pulls[0].LinkedThreadID)
	}
	if pulls[1].LinkedThreadID != "" {
		t.Errorf("ambiguous branch PR must not link, got %q", pulls[1].LinkedThreadID)
	}
	if pulls[2].LinkedThreadID != "thr_u" {
		t.Errorf("unique branch PR got %q, want thr_u", pulls[2].LinkedThreadID)
	}
}

// An integration branch (develop) that is itself a PR head: a human PR merged
// into develop, and the develop->main release PR, must not link to a crew
// branch cut from develop. The crew's own PR still links.
func TestLinkPullsToThreadsIntegrationBranchNotAttributed(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")

	l.run("checkout", "-b", "develop")
	l.commitIn(l.dir, "develop.txt")
	l.run("checkout", "-b", "human-feat")
	humanHead := l.commitIn(l.dir, "human.txt")
	l.run("checkout", "develop")
	l.run("merge", "--no-ff", "-m", "merge human-feat", "human-feat")
	developHead := l.run("rev-parse", "HEAD")
	l.run("update-ref", "refs/remotes/origin/develop", developHead)

	l.run("checkout", "-b", "crew/2")
	crewHead := l.commitIn(l.dir, "crew.txt")
	l.run("checkout", "main")

	pulls := []protocol.PullRequest{
		{ID: "rel", HeadBranch: "develop", BaseBranch: "main", HeadSHA: developHead, State: protocol.PullStateOpen},
		{ID: "human", HeadBranch: "human-feat", BaseBranch: "develop", HeadSHA: humanHead, State: protocol.PullStateMerged},
		{ID: "crew", HeadBranch: "fix/crew-pushed-name", BaseBranch: "develop", HeadSHA: crewHead, State: protocol.PullStateOpen},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_2", Branch: "crew/2"},
	})
	for i, want := range []string{"", "", "thr_2"} {
		if pulls[i].LinkedThreadID != want {
			t.Errorf("pull %s: got %q, want %q", pulls[i].ID, pulls[i].LinkedThreadID, want)
		}
	}
}

// Safety net when no merged PR marks develop as integration (e.g. the merged
// PR fell outside the listed page): a PR whose head is already in its own
// base is never attributed by SHA.
func TestLinkPullsToThreadsHeadInOwnBaseNotAttributed(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")
	l.run("checkout", "-b", "develop")
	l.run("checkout", "-b", "human-feat")
	humanHead := l.commitIn(l.dir, "human.txt")
	l.run("checkout", "develop")
	l.run("merge", "--no-ff", "-m", "merge human-feat", "human-feat")
	l.run("update-ref", "refs/remotes/origin/develop", "develop")
	l.run("checkout", "-b", "crew/2")
	l.commitIn(l.dir, "crew.txt")
	l.run("checkout", "main")

	pulls := []protocol.PullRequest{
		{ID: "rel", HeadBranch: "develop", BaseBranch: "main", HeadSHA: l.run("rev-parse", "develop"), State: protocol.PullStateOpen},
		// Closed without merge, so develop isn't marked as integration by state.
		{ID: "human", HeadBranch: "human-feat", BaseBranch: "develop", HeadSHA: humanHead, State: protocol.PullStateClosed},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_2", Branch: "crew/2"},
	})
	if pulls[1].LinkedThreadID != "" {
		t.Errorf("human PR already in develop linked to %q", pulls[1].LinkedThreadID)
	}
}

// Side threads and crews without their own worktree inherit the parent's
// WorktreePath. The worktree's HEAD belongs to the parent, not to whichever
// sharer has the lowest ID, and a shared detached HEAD must not tie.
func TestLinkPullsToThreadsSharedWorktreeOwnedByRoot(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")
	root := t.TempDir()

	wt := filepath.Join(root, "wt-parent")
	l.run("worktree", "add", "-b", "glitched-nova/parent", wt, "main")
	l.runIn(wt, "checkout", "-b", "fix/parent-pushed")
	branchHead := l.commitIn(wt, "p1.txt")

	wtDet := filepath.Join(root, "wt-detached")
	l.run("worktree", "add", "-b", "glitched-nova/det", wtDet, "main")
	l.runIn(wtDet, "checkout", "--detach")
	detHead := l.commitIn(wtDet, "d1.txt")

	wtOrphan := filepath.Join(root, "wt-orphan")
	l.run("worktree", "add", "-b", "glitched-nova/orphan", wtOrphan, "main")
	l.runIn(wtOrphan, "checkout", "-b", "fix/orphan-live")
	orphanHead := l.commitIn(wtOrphan, "o1.txt")

	pulls := []protocol.PullRequest{
		{ID: "named", HeadBranch: "fix/parent-pushed", BaseBranch: "main", HeadSHA: branchHead},
		{ID: "det", HeadBranch: "fix/det-pushed", BaseBranch: "main", HeadSHA: detHead},
		{ID: "orphan", HeadBranch: "fix/orphan-pushed", BaseBranch: "main", HeadSHA: orphanHead},
	}
	// Side threads sort before their parents by ID, so lowest-ID-wins would pick them.
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "z_parent", Branch: "glitched-nova/parent", WorktreePath: wt},
		{ThreadID: "a_side", ParentThreadID: "z_parent", Branch: "glitched-nova/parent", WorktreePath: wt},
		{ThreadID: "b_grandchild", ParentThreadID: "a_side", Branch: "glitched-nova/parent", WorktreePath: wt},
		{ThreadID: "z_det", Branch: "glitched-nova/det", WorktreePath: wtDet},
		{ThreadID: "a_det_side", ParentThreadID: "z_det", Branch: "glitched-nova/det", WorktreePath: wtDet},
		// Two unrelated threads on one worktree: no single owner for its HEAD.
		{ThreadID: "u1", WorktreePath: wtOrphan},
		{ThreadID: "u2", WorktreePath: wtOrphan},
	})
	for i, want := range []string{"z_parent", "z_det", ""} {
		if pulls[i].LinkedThreadID != want {
			t.Errorf("pull %s: got %q, want %q", pulls[i].ID, pulls[i].LinkedThreadID, want)
		}
	}
}

// Stack where B merged into feat-a while A (feat-a->main) is still open:
// feat-a must not be subtracted as long-lived, so A still links to the crew whose local
// branch (different name) sits at feat-a's tip.
func TestLinkPullsToThreadsMergedIntoOpenStackBase(t *testing.T) {
	l := newLinkRepo(t)
	l.run("update-ref", "refs/remotes/origin/main", "main")

	l.run("checkout", "-b", "crew/a")
	l.commitIn(l.dir, "a1.txt")
	l.run("checkout", "-b", "crew/b")
	bHead := l.commitIn(l.dir, "b1.txt")
	l.run("checkout", "crew/a")
	l.run("merge", "--no-ff", "-m", "merge b into feat-a", "crew/b")
	aHead := l.run("rev-parse", "HEAD")
	l.run("update-ref", "refs/remotes/origin/feat-a", aHead)
	l.run("checkout", "main")

	pulls := []protocol.PullRequest{
		{ID: "A", HeadBranch: "feat-a", BaseBranch: "main", HeadSHA: aHead, State: protocol.PullStateOpen},
		{ID: "B", HeadBranch: "feat-b", BaseBranch: "feat-a", HeadSHA: bHead, State: protocol.PullStateMerged},
	}
	l.r.LinkPullsToThreads(context.Background(), l.dir, "main", pulls, []PullLinkCandidate{
		{ThreadID: "thr_a", Branch: "crew/a"},
	})
	if pulls[0].LinkedThreadID != "thr_a" {
		t.Errorf("open stack base PR A: got %q, want thr_a", pulls[0].LinkedThreadID)
	}
	if pulls[1].LinkedThreadID != "" {
		t.Errorf("merged PR B (already in feat-a): got %q, want unlinked", pulls[1].LinkedThreadID)
	}
}
