package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func (f *folderRig) worktree(name string) string {
	f.Helper()
	wt, err := f.m.Ensure(context.Background(), EnsureWorktreeParams{RepoPath: f.repo, Name: name, New: true, NoRift: true})
	if err != nil {
		f.Fatal(err)
	}
	return wt.Path
}

func TestFollowRepo(t *testing.T) {
	f := newFolderRig(t)
	a, b := f.worktree("a"), f.worktree("b")
	from, to := f.repo, f.at("src/moved")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(to, ".git")
	follow := func(common, was, is string, want bool) {
		t.Helper()
		if ok, err := FollowRepo(common, was, is); err != nil || ok != want {
			t.Fatalf("%s: %v, %v", is, ok, err)
		}
	}
	// A new clone knows none of them.
	clone := f.at("src/clone")
	f.git(to, "clone", "-q", to, clone)
	follow(filepath.Join(clone, ".git"), a, a, false)
	follow(common, a, a, true) // cut off after one
	follow(common, f.at("gone"), f.at("gone"), true)
	for range 2 {
		for _, wt := range []string{a, b} {
			follow(common, wt, wt, true)
			f.git(wt, "status")
			if place, repo, ok := readMark(wt); !ok || place != wt || repo != common {
				t.Errorf("the mark of %s says %s, %s", wt, place, repo)
			}
		}
	}

	// A worktree in the folder moved with it.
	in := filepath.Join(to, "in")
	f.git(to, "worktree", "add", "-q", "-b", "in", in)
	if err := markMade(common, in); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(to, from); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(from, ".git")
	if n := CutOffWorktrees(back); n != 0 {
		t.Errorf("%d worktrees are said to be the user's", n)
	}
	follow(back, a, a, true)
	follow(back, b, b, true)
	follow(back, in, filepath.Join(from, "in"), true)
	f.git(filepath.Join(from, "in"), "status")
	if place, repo, _ := readMark(filepath.Join(from, "in")); place != filepath.Join(from, "in") || repo != back {
		t.Errorf("its mark says %s, %s", place, repo)
	}
	if got := gitIn(t, from, "worktree", "prune", "-n", "-v"); got != "" {
		t.Errorf("Git would drop %s", got)
	}

	// A worktree of the same name that belongs to another repository.
	other := f.initRepo("src/other")
	f.git(other, "worktree", "add", "-q", "-b", "x", f.at("elsewhere/a"))
	follow(back, f.at("elsewhere/a"), f.at("elsewhere/a"), false)
	if got := f.git(f.at("elsewhere/a"), "rev-parse", "--path-format=absolute", "--git-common-dir"); filepath.Clean(got) != filepath.Join(other, ".git") {
		t.Errorf("the other worktree belongs to %s", got)
	}
}

func TestSameCheckout(t *testing.T) {
	f := newFolderRig(t)
	ctx, r := context.Background(), NewRunner()
	sub, link := filepath.Join(f.repo, "sub"), f.at("link")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.repo, link); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{f.repo: true, sub: true, link: true, f.worktree("a"): false, f.at("gone"): false, t.TempDir(): false} {
		if got := r.SameCheckout(ctx, f.repo, dir); got != want {
			t.Errorf("%s: %v", dir, got)
		}
	}
}
