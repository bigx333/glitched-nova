package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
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

// After a repository was renamed on GitHub, its remote still has the old name.
func TestRemoteOfARenamedRepository(t *testing.T) {
	f := newFolderRig(t)
	bin, log := filepath.Join(t.TempDir(), "gh"), filepath.Join(t.TempDir(), "log")
	testscript.Write(t, bin, `#!/bin/sh
echo "$*" >> '`+log+`'
case "$*" in
*" repos/org/old "*) echo Org/New ;;
*" repos/org/offline "*) echo "error connecting to api.github.com" >&2; exit 1 ;;
*" repos/"*) echo "$4" | sed 's|repos/||' ;;
esac
`)
	f.m.SetGitHub(NewPullsClient(f.r, WithGHBinary(bin)))
	asked := func() string {
		raw, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(raw)
	}
	remote := func(repo string) (string, error) {
		_, name, err := f.m.RemoteOf(context.Background(), repo, f.repo)
		return name, err
	}

	f.git(f.repo, "remote", "add", "elsewhere", "https://gitlab.com/org/old.git")
	f.git(f.repo, "remote", "add", "mine", "git@github.com:ada/other.git")
	_, err := remote("org/new")
	f.refused(err, "no remote for org/new")
	if got := asked(); strings.Contains(got, "org/old") {
		t.Errorf("GitHub was asked about a repository on another host: %s", got)
	}
	f.git(f.repo, "remote", "add", "origin", "https://github.com/org/old.git")
	if name, err := remote("org/new"); err != nil || name != "origin" {
		t.Errorf("the renamed repository is at %q (%v)", name, err)
	}
	asked()
	if name, err := remote("Ada/Other"); err != nil || name != "mine" || asked() != "" {
		t.Errorf("a remote with the right name is at %q (%v), or GitHub was asked", name, err)
	}
	_, err = remote("org/unrelated")
	f.refused(err, "no remote for org/unrelated")
	// Git fetches from the first address of a remote.
	f.git(f.repo, "remote", "set-url", "origin", "https://github.com/org/unrelated.git")
	f.git(f.repo, "remote", "set-url", "--add", "origin", "https://github.com/org/old.git")
	f.git(f.repo, "remote", "add", "folder", "org/old")
	_, err = remote("org/new")
	f.refused(err, "no remote for org/new")
	f.git(f.repo, "config", "--unset-all", "remote.origin.url")

	// All folders are looked at before GitHub is asked.
	second := t.TempDir()
	f.git(second, "init", "-q")
	f.git(second, "remote", "add", "up", "https://github.com/org/new.git")
	f.git(f.repo, "remote", "set-url", "folder", "https://github.com/org/old.git")
	asked()
	if dir, name, err := f.m.RemoteOf(context.Background(), "org/new", f.repo, second); err != nil || dir != second || name != "up" || asked() != "" {
		t.Errorf("the repository is at %q in %s (%v), or GitHub was asked", name, dir, err)
	}
	// What git fetches from counts, not an address that it leaves out or turns
	// into another, and not one on another host.
	f.git(second, "remote", "set-url", "up", "https://gitlab.com/org/new.git")
	f.git(second, "remote", "add", "both", "https://github.com/org/first.git")
	f.git(second, "remote", "set-url", "--add", "both", "https://github.com/org/new.git")
	f.git(second, "remote", "add", "turned", "https://github.com/org/old.git")
	f.git(second, "config", "url.https://github.com/org/unrelated.insteadOf", "https://github.com/org/old")
	f.git(second, "config", "remote.empty.url", "")
	f.git(second, "config", "--add", "remote.empty.url", "https://github.com/org/new.git")
	// Since Git 2.46, an empty address clears the ones before it, so there Git does
	// fetch from the second one.
	if strings.TrimSpace(f.git(second, "remote", "get-url", "empty")) != "" {
		if dir, name, err := f.m.RemoteOf(context.Background(), "org/new", f.repo, second); err != nil || dir != second || name != "empty" {
			t.Errorf("the repository is at %q in %s (%v)", name, dir, err)
		}
		f.git(second, "remote", "remove", "empty")
		f.git(second, "remote", "add", "empty", "https://gitlab.com/org/new.git")
	}
	f.git(f.repo, "remote", "remove", "folder")
	if dir, name, err := f.m.RemoteOf(context.Background(), "", f.repo, second); err == nil {
		t.Errorf("no repository is at %q in %s", name, dir)
	}
	if dir, name, err := f.m.RemoteOf(context.Background(), "org/new", f.repo, second); err == nil {
		t.Errorf("the repository is at %q in %s", name, dir)
	}
	// A mirror has the same repository.
	f.git(second, "config", "url.https://mirror.example/old.insteadOf", "https://github.com/org/old")
	f.git(second, "config", "--remove-section", "url.https://github.com/org/unrelated")
	if dir, name, err := f.m.RemoteOf(context.Background(), "org/new", f.repo, second); err != nil || dir != second || name != "turned" {
		t.Errorf("the mirror is at %q in %s (%v)", name, dir, err)
	}
	for _, name := range []string{"up", "both", "turned", "empty"} {
		f.git(second, "remote", "remove", name)
	}
	f.git(f.repo, "remote", "add", "folder", "https://github.com/org/old.git")
	if dir, name, err := f.m.RemoteOf(context.Background(), "org/new", second, f.repo); err != nil || dir != f.repo || name != "folder" {
		t.Errorf("the renamed repository is at %q in %s (%v)", name, dir, err)
	}
	f.git(f.repo, "remote", "set-url", "folder", "https://github.com/org/offline.git")
	f.git(f.repo, "remote", "add", "later", "git@github.com:Org/Offline.git")
	asked()
	_, err = remote("org/new")
	f.refused(err, "error connecting")
	if got := asked(); strings.Count(strings.ToLower(got), "org/offline") != 1 {
		t.Errorf("GitHub was asked more than once about one repository: %s", got)
	}
}
