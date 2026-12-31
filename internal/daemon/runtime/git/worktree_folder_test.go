package git

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// folderRig is a home folder with a repository in src/repo, and Nova's data.
type folderRig struct {
	*testing.T
	root, repo string
	r          *Runner
	m          *WorktreeManager
}

func newFolderRig(t *testing.T) *folderRig {
	t.Helper()
	f := &folderRig{T: t, root: canonicalPath(t.TempDir()), r: NewRunner()}
	t.Setenv("HOME", f.at("home"))
	t.Setenv("NOVA_WORKTREES_DIR", "")
	f.mkdir("home", "data")
	f.repo = f.initRepo("src/repo")
	f.restart()
	return f
}

func (f *folderRig) at(rel string) string { return filepath.Join(f.root, rel) }

func (f *folderRig) restart() { f.m = NewWorktreeManager(f.r, f.at("data"), "") }

func (f *folderRig) mkdir(rel ...string) {
	f.Helper()
	for _, p := range rel {
		if err := os.MkdirAll(f.at(p), 0o755); err != nil {
			f.Fatal(err)
		}
	}
}

func (f *folderRig) write(rel, text string) {
	f.Helper()
	if err := os.WriteFile(f.at(rel), []byte(text), 0o644); err != nil {
		f.Fatal(err)
	}
}

func (f *folderRig) git(dir string, args ...string) string {
	f.Helper()
	return gitIn(f.T, dir, append([]string{"-c", "user.name=A", "-c", "user.email=a@example.com"}, args...)...)
}

func (f *folderRig) initRepo(rel string) string {
	f.Helper()
	f.mkdir(rel)
	dir := f.at(rel)
	f.git(dir, "init", "-q", "-b", "main")
	f.write(rel+"/README.md", "x")
	f.git(dir, "add", ".")
	f.git(dir, "commit", "-q", "-m", "one")
	return dir
}

// choose does what the settings do: set up, then follow.
func (f *folderRig) choose(folder string) {
	f.Helper()
	if err := f.m.SetUpFolder(folder); err != nil {
		f.Fatal(err)
	}
	f.m.SetFolder(folder)
}

func (f *folderRig) ensure(repo, name string) (string, error) {
	wt, err := f.m.Ensure(context.Background(), EnsureWorktreeParams{RepoPath: repo, Name: name, BaseBranch: "main"})
	return wt.Path, err
}

func (f *folderRig) want(repo, name, rel string) {
	f.Helper()
	if got, err := f.ensure(repo, name); err != nil || got != f.at(rel) {
		f.Fatalf("%s went to %q (%v), want %q", name, got, err, f.at(rel))
	}
}

func (f *folderRig) refused(err error, why string) {
	f.Helper()
	if err == nil || !strings.Contains(err.Error(), why) {
		f.Fatalf("got %v, want %q", err, why)
	}
}

func (f *folderRig) del(repo, rel string, force bool) error {
	return f.m.Delete(context.Background(), repo, f.at(rel), DeleteOptions{Force: force, DeleteBranch: true})
}

// A folder is checked before it is taken, and made (150).
func TestWorktreeFolderIsChecked(t *testing.T) {
	f := newFolderRig(t)
	f.mkdir("data/worktrees", "home/locked")
	f.write("home/file", "x")
	for link, to := range map[string]string{"home/shortcut": "src/repo", "home/inner": "data"} {
		if err := os.Symlink(f.at(to), f.at(link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, good := range []string{"", f.at("data/worktrees"), "~/Work/trees"} {
		if err := f.m.SetUpFolder(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	if !isThere(f.at("home/Work/trees/" + folderMark)) {
		t.Error("the folder wasn't made and marked")
	}
	for typed, why := range map[string]string{
		"Worktrees": "full path", "~ada/x": "full path", "/": "top folder", "/a\nb": "line breaks",
		f.at("data"): "Nova's own data", f.at("data/agents"): "Nova's own data", "~/inner/trees": "Nova's own data",
		f.repo: "in the repository " + f.repo, f.repo + "/a/b": "in the repository", "~/shortcut/trees": "in the repository",
		"~/shortcut": "is a link", "~/file": "is a file",
	} {
		f.refused(f.m.SetUpFolder(typed), why)
	}
	if isThere(f.repo + "/a") {
		t.Error("a refused folder was made")
	}
	if os.Geteuid() != 0 {
		_ = os.Chmod(f.at("home/locked"), 0o500)
		f.refused(f.m.SetUpFolder("~/locked"), "can't write")
		f.refused(f.m.SetUpFolder("~/locked/trees"), "can't be made")
	}
}

// New worktrees go to the chosen folder; those from before stay and are found (150).
func TestWorktreesGoToTheChosenFolder(t *testing.T) {
	f := newFolderRig(t)
	f.want(f.repo, "old", "data/worktrees/repo/old")
	f.choose(f.at("one"))
	f.want(f.repo, "first", "one/repo/first")
	f.want(f.repo, "old", "data/worktrees/repo/old")
	f.restart() // The next start knows them all.
	f.want(f.repo, "first", "one/repo/first")
	f.want(f.repo, "second", "data/worktrees/repo/second")
	if err := f.del(f.repo, "one/repo/first", false); err != nil || isThere(f.at("one/repo/first")) {
		t.Fatalf("not deleted: %v", err)
	}
	f.want(f.repo, "first", "data/worktrees/repo/first")
	// One that was saved when the setting did nothing is set up at first use.
	f.m.SetFolder(f.at("early"))
	f.want(f.repo, "third", "early/repo/third")
	if !isThere(f.at("early/" + folderMark)) {
		t.Error("the folder isn't marked")
	}
}

// What the user has in the folder is never taken for Nova's (150).
func TestWorktreesLeaveTheUsersFilesAlone(t *testing.T) {
	f := newFolderRig(t)
	// They keep the repository itself there, with a folder named as a thread.
	alpha := f.initRepo("code/alpha")
	f.mkdir("code/alpha/src", "else")
	f.choose(f.at("code"))
	f.want(alpha, "src", "code/alpha-worktrees/src")
	// Another repository of theirs, a file and a link, where it would go.
	beta := f.initRepo("far/beta")
	f.initRepo("code/beta/fix")
	f.write("code/beta/notes", "mine")
	if err := os.Symlink(f.at("else"), f.at("code/beta/link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fix", "notes", "link", "fix"} { // The same name finds it again.
		f.want(beta, name, "code/beta/"+name+"-2")
	}
	f.refused(f.del(beta, "code/beta/fix", true), "wasn't made by Nova")
	if err := f.del(beta, "code/beta/fix-2", true); err != nil {
		t.Fatal(err)
	}
	// A worktree they made by hand is theirs too, also in the usual folder.
	f.git(f.repo, "worktree", "add", "-q", "-b", "mine", f.at("code/repo/hand"))
	f.want(f.repo, "hand", "code/repo/hand-2")
	f.refused(f.del(f.repo, "code/repo/hand", true), "wasn't made by Nova")
	f.git(f.repo, "worktree", "move", f.at("code/repo/hand-2"), f.at("code/repo/kept"))
	f.want(f.repo, "kept", "code/repo/kept-2")
	f.choose("")
	f.git(f.repo, "worktree", "add", "-q", "-b", "other", f.at("data/worktrees/repo/own"))
	f.want(f.repo, "own", "data/worktrees/repo/own-2")
	if raw, _ := os.ReadFile(f.at("code/beta/notes")); string(raw) != "mine" || !isThere(f.at("code/beta/fix/README.md")) || !isThere(f.at("code/repo/hand/README.md")) {
		t.Error("something of the user's is gone")
	}
	if runtime.GOOS == "darwin" { // Gamma and gamma are one folder.
		gamma := f.initRepo("far/Gamma")
		f.initRepo("code/gamma")
		f.choose(f.at("code"))
		f.want(gamma, "x", "code/Gamma-worktrees/x")
	}
}

// No link leads new worktrees out of their folder (150).
func TestWorktreesDoNotFollowALink(t *testing.T) {
	f := newFolderRig(t)
	f.mkdir("else")
	f.choose(f.at("trees"))
	if err := os.Symlink(f.at("else"), f.at("trees/repo")); err != nil {
		t.Fatal(err)
	}
	_, err := f.ensure(f.repo, "a")
	f.refused(err, "leads to another folder")
	if in, _ := os.ReadDir(f.at("else")); len(in) != 0 {
		t.Error("something was made there")
	}
}

// Worktrees from before the mark are Nova's by its database (150).
func TestOldWorktreesAreAdopted(t *testing.T) {
	f := newFolderRig(t)
	var rows []protocol.Worktree
	for _, rel := range []string{"data/worktrees/repo/old", "data/worktrees/repo/unknown", "trees/repo/chosen"} {
		f.git(f.repo, "worktree", "add", "-q", "-b", filepath.Base(rel), f.at(rel))
		if !strings.HasSuffix(rel, "unknown") {
			rows = append(rows, protocol.Worktree{Path: f.at(rel), RepoPath: f.repo})
		}
	}
	rows = append(rows, protocol.Worktree{Path: f.repo, RepoPath: f.repo}, protocol.Worktree{Path: f.at("none"), RepoPath: f.repo})
	f.choose(f.at("trees"))
	f.m.Adopt(context.Background(), rows)
	for rel, want := range map[string]bool{"data/worktrees/repo/old": true, "data/worktrees/repo/unknown": false, "trees/repo/chosen": false, "src/repo": false} {
		if got := wasMadeHere(f.at(rel)); got != want {
			t.Errorf("%s: Nova's %v, want %v", rel, got, want)
		}
	}
	f.want(f.repo, "old", "data/worktrees/repo/old")
	f.want(f.repo, "chosen", "trees/repo/chosen-2")
	if err := f.del(f.repo, "data/worktrees/repo/old", false); err != nil {
		t.Error(err)
	}
}

// Worktrees on a disk that isn't connected aren't forgotten, and nothing goes
// to the main disk instead (150).
func TestWorktreesOnADiskThatIsAway(t *testing.T) {
	for _, stays := range []bool{false, true} { // The folder where the disk belongs.
		f := newFolderRig(t)
		f.mkdir("disk/trees")
		f.want(f.repo, "here", "data/worktrees/repo/here")
		f.choose(f.at("disk/trees"))
		f.want(f.repo, "far", "disk/trees/repo/far")
		if err := os.Rename(f.at("disk"), f.at("away")); err != nil {
			t.Fatal(err)
		}
		if stays {
			f.mkdir("disk/trees")
		}
		for _, name := range []string{"more", "far"} {
			_, err := f.ensure(f.repo, name)
			f.refused(err, "may not be connected")
		}
		if in, _ := os.ReadDir(f.at("disk/trees")); isThere(f.at("disk")) != stays || len(in) != 0 {
			t.Error("something was made on the main disk")
		}
		// Deleting one that is here leaves the others known.
		if err := f.del(f.repo, "data/worktrees/repo/here", false); err != nil {
			t.Fatal(err)
		}
		f.refused(f.del(f.repo, "disk/trees/repo/far", false), "may not be connected")
		if known, _ := f.m.knownWorktrees(context.Background(), f.repo); !slices.Contains(known, f.at("disk/trees/repo/far")) {
			t.Fatal("it is forgotten")
		}
		f.choose(f.at("other"))
		f.want(f.repo, "far", "other/repo/far-2")
		if stays {
			_ = os.RemoveAll(f.at("disk"))
		}
		if err := os.Rename(f.at("away"), f.at("disk")); err != nil {
			t.Fatal(err)
		}
		f.m.SetFolder(f.at("disk/trees"))
		f.want(f.repo, "far", "disk/trees/repo/far")
		// One that the user has thrown away can be made again.
		_ = os.RemoveAll(f.at("disk/trees/repo/far"))
		f.want(f.repo, "far", "disk/trees/repo/far")
	}
}
