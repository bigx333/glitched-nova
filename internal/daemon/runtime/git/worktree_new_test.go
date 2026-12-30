package git

import (
	"context"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
)

func (f *folderRig) ensureNew(p EnsureWorktreeParams) protocol.Worktree {
	f.Helper()
	p.RepoPath, p.New = f.repo, true
	wt, err := f.m.Ensure(context.Background(), p)
	if err != nil {
		f.Fatal(err)
	}
	return wt
}

// New worktrees of one name are apart, also when they are made at once, and
// don't go on with the branch of one that was deleted (CAP-141).
func TestNewWorktreesAreNotShared(t *testing.T) {
	f := newFolderRig(t)
	const n = 6
	made := make([]protocol.Worktree, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			made[i], errs[i] = f.m.Ensure(context.Background(), EnsureWorktreeParams{RepoPath: f.repo, Name: "Fix it", New: true})
		})
	}
	wg.Wait()
	paths, branches := map[string]bool{}, map[string]bool{}
	for i, wt := range made {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		paths[wt.Path], branches[wt.Branch] = true, true
	}
	if len(paths) != n || len(branches) != n || !paths[f.at("data/worktrees/repo/Fix-it")] {
		t.Fatalf("made %v on %v", paths, branches)
	}
	for _, wt := range made { // Each is found again by its own name.
		f.want(f.repo, wt.Name, "data/worktrees/repo/"+wt.Name)
	}

	long := strings.Repeat("x", 79)
	for _, name := range []string{long, long + "x", long + "x", long + " y"} {
		wt := f.ensureNew(EnsureWorktreeParams{Name: name})
		f.want(f.repo, wt.Name, "data/worktrees/repo/"+wt.Name)
	}

	old := f.ensureNew(EnsureWorktreeParams{Name: "Old"})
	f.git(old.Path, "commit", "-q", "--allow-empty", "-m", "of the old thread")
	f.git(f.repo, "worktree", "remove", old.Path)
	if again := f.ensureNew(EnsureWorktreeParams{Name: "Old"}); again.Branch == old.Branch || again.HeadSHA != strings.TrimSpace(f.git(f.repo, "rev-parse", "main")) {
		t.Errorf("a new worktree has the old one's work: %+v", again)
	}
}

// A worktree for a pull request has its commits, and its branch where that is
// free (CAP-141).
func TestWorktreeOfAPullRequest(t *testing.T) {
	f := newFolderRig(t)
	origin := f.initRepo("far/origin")
	commit := func(message, ref string) string {
		sha := strings.TrimSpace(f.git(origin, "commit-tree", "-p", "main", "-m", message, "main^{tree}"))
		f.git(origin, "update-ref", ref, sha)
		return sha
	}
	head := commit("theirs", "refs/heads/feature")
	f.git(origin, "update-ref", "refs/pull/1/head", head)
	fork := commit("from a fork", "refs/pull/2/head")
	f.git(f.repo, "remote", "add", "origin", origin)
	pull := func(n int, branch string) EnsureWorktreeParams {
		return EnsureWorktreeParams{Name: "PR", BaseBranch: "main", Pull: &protocol.PullHead{Number: n, Branch: branch}}
	}
	check := func(what string, wt protocol.Worktree, branch, sha string) {
		t.Helper()
		if (branch != "" && wt.Branch != branch) || (branch == "" && (wt.Branch == "main" || wt.Branch == "feature")) || wt.HeadSHA != sha || wt.BaseBranch != "main" {
			t.Errorf("%s: %+v, want %s on %q", what, wt, sha, branch)
		}
	}

	first := f.ensureNew(pull(1, "feature"))
	check("free", first, "feature", head)
	second := f.ensureNew(pull(1, "feature"))
	check("checked out elsewhere", second, "", head)
	if got := strings.TrimSpace(f.git(second.Path, "rev-parse", "--abbrev-ref", "@{upstream}")); got != "origin/feature" {
		t.Errorf("it follows %s", got)
	}
	before := f.git(f.repo, "rev-parse", "main")
	check("a fork's main", f.ensureNew(pull(2, "main")), "", fork)
	if f.git(f.repo, "rev-parse", "main") != before {
		t.Error("the project's main has moved")
	}

	fromFork := pull(1, "feature")
	fromFork.Pull.Fork = true
	if wt := f.ensureNew(fromFork); wt.HeadSHA != head || strings.Contains(f.git(f.repo, "for-each-ref", "--format=%(upstream)", "refs/heads/"+wt.Branch), "feature") {
		t.Errorf("a fork's branch follows one here: %+v", wt)
	}

	// The branch is here, behind and then with a commit that was never pushed.
	f.git(f.repo, "worktree", "remove", first.Path)
	f.git(f.repo, "branch", "-f", "feature", head+"~1")
	behind := f.ensureNew(pull(1, "feature"))
	check("behind", behind, "feature", head)
	f.git(f.repo, "worktree", "remove", behind.Path)
	mine := strings.TrimSpace(f.git(f.repo, "commit-tree", "-p", "main", "-m", "mine", "main^{tree}"))
	f.git(f.repo, "branch", "-f", "feature", mine)
	check("other commits", f.ensureNew(pull(1, "feature")), "", head)
	if got := strings.TrimSpace(f.git(f.repo, "rev-parse", "feature")); got != mine {
		t.Error("the user's commit is gone from the branch")
	}

	// Of a fork's clone, the pull requests are those of the upstream.
	f.git(f.repo, "remote", "rename", "origin", "upstream")
	f.git(f.repo, "remote", "add", "origin", "https://github.com/ada/nova.git")
	p := pull(1, "feature")
	p.RepoPath, p.New, p.Pull.Repo = f.repo, true, "Ada/other"
	_, err := f.m.Ensure(context.Background(), p)
	f.refused(err, "no remote for Ada/other")
	f.git(f.repo, "config", "remote.upstream.url", "https://github.com/org/nova.git")
	for repo, want := range map[string]string{"org/nova": "upstream", "ada/Nova": "origin"} {
		if got, err := f.r.remoteOf(context.Background(), f.repo, repo); err != nil || got != want {
			t.Errorf("%s is at %q (%v)", repo, got, err)
		}
	}
	f.git(f.repo, "config", "remote.upstream.url", origin)

	p = pull(9, "feature")
	p.RepoPath, p.New = f.repo, true
	_, err = f.m.Ensure(context.Background(), p)
	f.refused(err, "pull request #9")
}
