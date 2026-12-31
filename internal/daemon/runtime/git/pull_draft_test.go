package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// A pull request says what its commits say.
func TestPullDraftIsFromTheCommits(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	dir := initTestRepo(t, r)
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitIn(t, dir, "checkout", "-qb", "feat/diff-viewer")
	draft := func(head, base string) protocol.PullDraft {
		t.Helper()
		d, err := r.PullDraft(t.Context(), dir, head, base)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := draft("", "main"); d.Title != "" || !d.Known || d.Commits != 0 || !d.Local || d.Branch != "feat/diff-viewer" {
		t.Fatalf("without commits: %+v", d)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "Show diffs side by side", "-m", "They were hard to read.\n\nCloses #4")
	if d := draft("HEAD", "main"); d.Title != "Show diffs side by side" || d.Body != "They were hard to read.\n\nCloses #4" {
		t.Fatalf("with one commit: %+v", d)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "Wrap long lines", "-m", "A detail")
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d := draft("feat/diff-viewer", "main"); d.Title != "Show diffs side by side" || d.Body != "- Show diffs side by side\n- Wrap long lines" || d.Commits != 2 || d.Uncommitted != 1 {
		t.Fatalf("with two commits: %+v", d)
	}
	if d := draft("someone:their-branch", "main"); d.Local || d.Title != "" {
		t.Fatalf("a branch of a fork: %+v", d)
	}
	if _, err := r.PullDraft(t.Context(), dir, "--all", "main"); err == nil {
		t.Fatal("an option passes for a branch")
	}
}

func TestStatusCountsWhatIsNotPushed(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	dir := initTestRepo(t, r)
	bare := t.TempDir()
	gitIn(t, bare, "init", "-q", "--bare")
	gitIn(t, dir, "remote", "set-url", "origin", bare)
	gitIn(t, dir, "push", "-q", "-u", "origin", "main")
	unsent := func() string {
		t.Helper()
		st, err := r.Status(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		return st.Unsent()
	}
	if got := unsent(); got != "" {
		t.Fatalf("all is pushed, but %q", got)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "One")
	if got := unsent(); got != "1 commit not pushed" {
		t.Fatalf("got %q", got)
	}
	gitIn(t, dir, "checkout", "-qb", "new-branch") // without an upstream
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "Two")
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := unsent(); got != "2 commits not pushed · 2 files uncommitted" {
		t.Fatalf("got %q", got)
	}
}

// Only what the user saw is merged, and nothing with conflicts.
func TestMergeRefusesWhatTheUserDidNotSee(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		seen, now, mergeable string
		url, base            string // that the user saw
		why                  string // "" if it is merged
	}{
		"as seen":            {"abc", "abc", "MERGEABLE", "https://github.com/Org/repo/pull/7", "main", ""},
		"not known yet":      {"abc", "abc", "UNKNOWN", "", "", ""},
		"pushed since":       {"abc", "def", "MERGEABLE", "", "", "other commits"},
		"conflicts":          {"abc", "abc", "CONFLICTING", "", "", "conflicts with main"},
		"an app that is old": {"", "abc", "MERGEABLE", "", "", "Update it"},
		"another base":       {"abc", "abc", "MERGEABLE", "https://github.com/org/repo/pull/7", "release", "goes into main now, not release"},
		"another host":       {"abc", "abc", "MERGEABLE", "https://git.example.com/org/repo/pull/7", "main", "you saw https://git.example.com/org/repo/pull/7"},
	} {
		dir := t.TempDir()
		gh, log := filepath.Join(dir, "gh"), filepath.Join(dir, "merged")
		testscript.Write(t, gh, "#!/bin/sh\ncase \"$2\" in\n view) echo '{\"url\":\"https://github.com/org/repo/pull/7\",\"headRefOid\":\""+c.now+"\",\"mergeable\":\""+c.mergeable+"\",\"baseRefName\":\"main\"}';;\n merge) echo \"$*\" > '"+log+"';;\n *) exit 1;;\nesac\n")
		err := NewPullsClient(NewRunner(), WithGHBinary(gh)).Merge(t.Context(), protocol.PRMergeParams{RepoPath: dir, Number: 7, Method: "squash", HeadSHA: c.seen, URL: c.url, BaseBranch: c.base})
		merged, readErr := os.ReadFile(log)
		if c.why == "" {
			pr := "7"
			if c.url != "" {
				pr = "https://github.com/org/repo/pull/7"
			}
			if err != nil || strings.TrimSpace(string(merged)) != "pr merge "+pr+" --match-head-commit abc --squash" {
				t.Errorf("%s: %v, ran %q", name, err, merged)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.why) || !errors.Is(readErr, os.ErrNotExist) {
			t.Errorf("%s: %v, ran %q", name, err, merged)
		}
	}
}

// A pull request is pushed to the branch of its name, where the user pushes, and
// gh is told which repository that is.
func TestWhereAPullRequestIsPushed(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	dir := initTestRepo(t, r)
	gitIn(t, dir, "checkout", "-qb", "feature")
	bin := t.TempDir()
	gh := filepath.Join(bin, "gh")
	testscript.Write(t, gh, "#!/bin/sh\n[ \"$1 $2\" = 'repo view' ] || exit 1\necho '{\"nameWithOwner\":\"org/repo\",\"url\":\"https://github.com/org/repo\"}'\n")
	c := NewPullsClient(r, WithGHBinary(gh))
	gitIn(t, dir, "remote", "set-url", "origin", "git@github.com:me/repo.git")
	want := func(why, remote, repo, head string) {
		t.Helper()
		gotRemote, gotRepo, gotHead, err := c.PullHead(t.Context(), dir, "feature")
		if err != nil || gotRemote != remote || gotRepo != repo || gotHead != head {
			t.Fatalf("%s: %q, %q, %q, %v", why, gotRemote, gotRepo, gotHead, err)
		}
	}
	want("a fork as the only remote", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "remote", "set-url", "origin", "https://github.com/org/repo.git")
	want("one remote", "origin", "github.com/org/repo", "feature")
	gitIn(t, dir, "remote", "set-url", "--push", "origin", "git@github.com:me/repo.git")
	want("one remote that pushes to a fork", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "remote", "add", "upstream", "https://github.com/org/repo.git")
	want("a fork", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "config", "branch.feature.remote", "upstream")
	gitIn(t, dir, "config", "branch.feature.merge", "refs/heads/main")
	want("started from upstream's main", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "config", "branch.feature.merge", "refs/heads/feature")
	want("pushed there before", "upstream", "github.com/org/repo", "feature")
	gitIn(t, dir, "config", "remote.pushDefault", "origin")
	want("set by the user", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "remote", "set-url", "--push", "origin", "https://git.example.com/org/repo.git")
	if _, _, _, err := c.PullHead(t.Context(), dir, "feature"); err == nil || !strings.Contains(err.Error(), "pushes to git.example.com, and the pull request would be on github.com") {
		t.Fatalf("another host: %v", err)
	}
	gitIn(t, dir, "remote", "set-url", "--push", "origin", "ssh://git@ssh.github.com:443/me/repo.git")
	want("SSH through port 443", "origin", "github.com/org/repo", "me:feature")
	gitIn(t, dir, "remote", "set-url", "--push", "--add", "origin", "https://example.com/mirror/repo.git")
	if _, _, _, err := c.PullHead(t.Context(), dir, "feature"); err == nil || !strings.Contains(err.Error(), "2 places") {
		t.Fatalf("a remote with a mirror: %v", err)
	}
}

func TestPushForPullGoesToTheBranchOfItsName(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	dir, bare := initTestRepo(t, r), t.TempDir()
	gitIn(t, bare, "init", "-q", "--bare")
	gitIn(t, dir, "remote", "set-url", "origin", bare)
	gitIn(t, dir, "config", "remote.origin.push", "refs/heads/feature:refs/heads/release")
	gitIn(t, dir, "checkout", "-qb", "feature")
	gitIn(t, dir, "config", "push.followTags", "true")
	gitIn(t, dir, "tag", "-a", "private", "-m", "mine")
	if err := r.PushForPull(t.Context(), dir, "origin", protocol.PullDraft{Branch: "feature"}); err != nil {
		t.Fatal(err)
	}
	refs, err := r.RunText(t.Context(), bare, PriorityInteractive, nil, "for-each-ref", "--format=%(refname)")
	if err != nil || strings.TrimSpace(refs) != "refs/heads/feature" {
		t.Fatalf("the remote has %q, %v", refs, err)
	}
	if up, err := r.RunText(t.Context(), dir, PriorityInteractive, nil, "config", "branch.feature.merge"); err != nil || strings.TrimSpace(up) != "refs/heads/feature" {
		t.Fatalf("it follows %q, %v", up, err)
	}
}
