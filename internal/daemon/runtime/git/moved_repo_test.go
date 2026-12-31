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
	all := []MovedWorktree{{a, a}, {b, b}, {f.at("gone"), f.at("gone")}}
	if err := FollowRepo(common, all[:1]); err != nil { // cut off after one
		t.Fatal(err)
	}
	for range 2 {
		if err := FollowRepo(common, all); err != nil {
			t.Fatal(err)
		}
		for _, wt := range []string{a, b} {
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
	if err := FollowRepo(back, append(all, MovedWorktree{Was: in, Is: filepath.Join(from, "in")})); err != nil {
		t.Fatal(err)
	}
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
	if err := FollowRepo(back, []MovedWorktree{{f.at("elsewhere/a"), f.at("elsewhere/a")}}); err != nil {
		t.Fatal(err)
	}
	if got := f.git(f.at("elsewhere/a"), "rev-parse", "--path-format=absolute", "--git-common-dir"); filepath.Clean(got) != filepath.Join(other, ".git") {
		t.Errorf("the other worktree belongs to %s", got)
	}
}
