package git

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type lossRig struct {
	*testing.T
	m        *WorktreeManager
	repo, wt string
}

func newLossRig(t *testing.T) *lossRig {
	r := NewRunner()
	repo := initTestRepo(t, r)
	data := t.TempDir()
	m := NewWorktreeManager(r, data, filepath.Join(data, "worktrees"))
	wt, err := m.Ensure(t.Context(), EnsureWorktreeParams{RepoPath: repo, Name: "work", Branch: "nova/work", NoRift: true})
	if err != nil {
		t.Fatal(err)
	}
	return &lossRig{t, m, repo, wt.Path}
}

func (r *lossRig) put(name, text string) {
	r.Helper()
	at := filepath.Join(r.wt, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		r.Fatal(err)
	}
}

func (r *lossRig) mkdir(name string) {
	r.Helper()
	if err := os.MkdirAll(filepath.Join(r.wt, name), 0o755); err != nil {
		r.Fatal(err)
	}
}

// ignore has Git ignore rules that are in no file of the worktree.
func (r *lossRig) ignore(rules string) {
	r.Helper()
	at := filepath.Join(r.TempDir(), "excludes")
	if err := os.WriteFile(at, []byte(rules), 0o644); err != nil {
		r.Fatal(err)
	}
	gitIn(r.T, r.wt, "config", "core.excludesFile", at)
}

func (r *lossRig) look() protocol.WorkLoss {
	r.Helper()
	l, err := r.m.WorkLoss(r.Context(), r.repo, r.wt)
	if err != nil {
		r.Fatal(err)
	}
	return l
}

func TestWorkLossNamesWhatGoes(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(r *lossRig)
		want string // part of what the user reads, or "" if nothing is lost
		not  string
	}{
		"nothing": {do: func(r *lossRig) {}},
		"Nova's own files": {do: func(r *lossRig) {
			r.put(".nova/drive/.gitignore", "*\n")
			r.put(".nova/drive/thr_1/user/notes.md", "x")
			r.put(".nova/drive/thr_1/.state.json", `{"user/notes.md":{"sha256":"2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}}`)
			r.put(".nova/artifacts/.gitignore", "*\n")
		}},
		"a Drive file that isn't synced": {do: func(r *lossRig) {
			r.put(".nova/drive/.gitignore", "*\n")
			r.put(".nova/drive/thr_1/user/notes.md", "newer")
			r.put(".nova/drive/thr_1/user/new.md", "x")
			r.put(".nova/drive/thr_1/.state.json", `{"user/notes.md":{"sha256":"2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}}`)
		}, want: "2 entries (.nova/drive/thr_1/user/new.md, .nova/drive/thr_1/user/notes.md)"},
		"a Drive file with something else staged": {do: func(r *lossRig) {
			r.put(".nova/drive/thr_1/.state.json", `{"user/notes.md":{"sha256":"2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}}`)
			r.put(".nova/drive/thr_1/user/notes.md", "staged")
			gitIn(r.T, r.wt, "add", "-f", ".nova/drive/thr_1/user/notes.md")
			r.put(".nova/drive/thr_1/user/notes.md", "x")
		}, want: "Not committed: 1 file (.nova/drive/thr_1/user/notes.md)."},
		"a .gitignore that the Drive doesn't take": {do: func(r *lossRig) {
			r.put(".nova/drive/.gitignore", "*\n")
			r.put(".nova/drive/thr_1/user/project/.gitignore", "x")
		}, want: ".nova/drive/thr_1/user/project/.gitignore"},
		"a Drive file under an ignored .nova": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "config", "core.excludesFile", filepath.Join(r.wt, ".git-excludes"))
			r.put(".git-excludes", ".nova/\n.git-excludes\n")
			r.put(".nova/drive/thr_1/user/new.md", "x")
			r.put(".nova/mine.txt", "x")
		}, want: "3 entries (.git-excludes, .nova/mine.txt, .nova/drive/thr_1/user/new.md)"},
		"a screenshot": {do: func(r *lossRig) {
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.put(".nova/artifacts/thr_1/shot.png", "x")
		}, want: ".nova/artifacts/thr_1/"},
		"no screenshot": {do: func(r *lossRig) {
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.mkdir(".nova/artifacts/thr_1")
		}},
		"no screenshot in an ignored folder": {do: func(r *lossRig) {
			r.ignore(".nova/artifacts/\n")
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.mkdir(".nova/artifacts/thr_1")
		}},
		"a screenshot in an ignored folder": {do: func(r *lossRig) {
			r.ignore(".nova/artifacts/\n")
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.put(".nova/artifacts/thr_1/shot.png", "x")
		}, want: "1 entry (.nova/artifacts/ (1 file))"},
		"no screenshot under an ignored .nova": {do: func(r *lossRig) {
			r.ignore(".nova/\n")
			r.put(".nova/artifacts/.gitignore", "*\n")
			r.mkdir(".nova/artifacts/thr_1")
		}},
		"an ignored folder without files": {do: func(r *lossRig) {
			r.ignore("cache/\n")
			r.mkdir("cache/deep")
		}},
		"an ignored folder that can't be read": {do: func(r *lossRig) {
			if os.Geteuid() == 0 {
				r.Skip("root reads every folder")
			}
			r.ignore("cache/\n")
			r.mkdir("cache")
			at := filepath.Join(r.wt, "cache")
			if err := os.Chmod(at, 0); err != nil {
				r.Fatal(err)
			}
			r.Cleanup(func() { _ = os.Chmod(at, 0o755) })
		}, want: "cache/"},
		"a Drive folder that can't be read": {do: func(r *lossRig) {
			if os.Geteuid() == 0 {
				r.Skip("root reads every folder")
			}
			r.ignore(".nova/\n")
			r.mkdir(".nova/drive")
			at := filepath.Join(r.wt, ".nova", "drive")
			if err := os.Chmod(at, 0); err != nil {
				r.Fatal(err)
			}
			r.Cleanup(func() { _ = os.Chmod(at, 0o755) })
		}, want: ".nova/drive/"},
		"an edit that Git was told not to look for": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "update-index", "--assume-unchanged", "README.md")
			r.put("README.md", "mine\n")
		}, want: "Not committed: 1 file (README.md)."},
		"an edit outside a sparse checkout": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "update-index", "--skip-worktree", "README.md")
			r.put("README.md", "mine\n")
		}, want: "Not committed: 1 file (README.md)."},
		"a file outside a sparse checkout": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "update-index", "--skip-worktree", "README.md")
			if err := os.Remove(filepath.Join(r.wt, "README.md")); err != nil {
				r.Fatal(err)
			}
		}},
		"an edit":            {do: func(r *lossRig) { r.put("README.md", "mine\n") }, want: "Not committed: 1 file (README.md)."},
		"a file beside Nova": {do: func(r *lossRig) { r.put(".nova/mine.txt", "x") }, want: ".nova/mine.txt"},
		"a hidden new file": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "config", "status.showUntrackedFiles", "no")
			r.put("new dir/ü.txt", "x")
		}, want: "Not committed: 1 file (new dir/ü.txt)."},
		"a renamed file": {do: func(r *lossRig) { gitIn(r.T, r.wt, "mv", "README.md", "LIESMICH.md") }, want: "1 file (LIESMICH.md)"},
		"many": {do: func(r *lossRig) {
			for _, n := range strings.Split("abcdefg", "") {
				r.put(n, n)
			}
		}, want: "Not committed: 7 files:\n– a\n– b\n– c\n– d\n– e\n– f\n– g."},
		"ignored files": {do: func(r *lossRig) {
			r.put(".gitignore", ".env\ncache/\n")
			gitIn(r.T, r.wt, "add", ".gitignore")
			gitIn(r.T, r.wt, "commit", "-qm", "Ignore")
			gitIn(r.T, r.repo, "update-ref", "refs/remotes/origin/work", gitIn(r.T, r.wt, "rev-parse", "HEAD"))
			r.put(".env", "KEY=1")
			r.put("cache/a", "x")
			r.put("cache/b", "x")
		}, want: "Ignored by Git: 2 entries (.env, cache/ (2 files)).", not: "Not pushed"},
		"commits": {do: func(r *lossRig) { gitIn(r.T, r.wt, "commit", "-q", "--allow-empty", "-m", "Finish it") },
			want: "Not pushed: 1 commit (“Finish it”). It stays in the project's repository on the branch nova/work."},
		"commits on no branch": {do: func(r *lossRig) {
			gitIn(r.T, r.wt, "checkout", "-q", "--detach")
			gitIn(r.T, r.wt, "commit", "-q", "--allow-empty", "-m", "Try it")
		}, want: "1 commit (“Try it”). It is on no branch, so it goes too."},
		"a broken repository": {do: func(r *lossRig) { r.put(".git", "gitdir: /nowhere\n") }, want: "Nova couldn't check it"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLossRig(t)
			c.do(r)
			l := r.look()
			text := l.Consequences()
			if (l.ID != "") != (c.want != "") || !strings.Contains(text, c.want) || (c.not != "" && strings.Contains(text, c.not)) {
				t.Fatalf("got %+v:\n%s\nwant %q", l, text, c.want)
			}
			if again := r.look(); again.ID != l.ID {
				t.Error("the ID changes by itself")
			}
			err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{})
			if c.want == "" {
				if err != nil || isThere(r.wt) {
					t.Fatalf("nothing would be lost, but: %v", err)
				}
				return
			}
			if l.Unchecked != "" {
				if err == nil || !isThere(r.wt) {
					t.Fatalf("it wasn't refused: %v", err)
				}
				return
			}
			if got := protocol.WorkLossesToConfirm(err); len(got) != 1 || got[0].ID != l.ID || !isThere(r.wt) {
				t.Fatalf("it wasn't refused: %v", err)
			}
			if err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{Agreed: []string{l.ID}}); err != nil || isThere(r.wt) {
				t.Fatalf("after a yes: %v", err)
			}
			gitIn(t, r.repo, "rev-parse", "--verify", "refs/heads/nova/work")
		})
	}
}

// A Rift copy has a repository of its own: its commits and branches go with it,
// but not what the project's repository has too.
func TestWorkLossOfARiftCopy(t *testing.T) {
	r := newLossRig(t)
	gitIn(t, r.repo, "commit", "-q", "--allow-empty", "-m", "Not pushed in the project")
	copied := filepath.Join(filepath.Dir(r.wt), "copy")
	if err := os.CopyFS(copied, os.DirFS(r.repo)); err != nil {
		t.Fatal(err)
	}
	r.wt = copied
	r.put(riftMarkerFile, "ws\n")
	gitIn(t, copied, "checkout", "-qb", "side")
	if l := r.look(); l.ID != "" || !strings.Contains(l.Consequences(), "branch side goes with it") {
		t.Fatalf("a copy without work of its own: %+v", l)
	}
	gitIn(t, copied, "commit", "-q", "--allow-empty", "-m", "Only here")
	gitIn(t, copied, "checkout", "-q", "main")
	gitIn(t, copied, "checkout", "-q", "--detach")
	gitIn(t, copied, "commit", "-q", "--allow-empty", "-m", "Only tagged")
	gitIn(t, copied, "tag", "mine")
	gitIn(t, copied, "checkout", "-q", "main")
	if l := r.look(); l.CommitCount != 2 || !strings.Contains(l.Consequences(), "Only tagged") {
		t.Fatalf("a commit that only a tag has: %+v", l)
	}
	gitIn(t, copied, "tag", "-d", "mine")
	l := r.look()
	if l.CommitCount != 1 || l.CommitsKept || !strings.Contains(l.Consequences(), "“Only here”). The project's repository doesn't have it.") {
		t.Fatalf("a commit on another branch of the copy: %+v\n%s", l, l.Consequences())
	}
}

// A yes is for the files that were there: Git goes on naming only the folder.
func TestWorkLossSeesNewFilesInAnIgnoredFolder(t *testing.T) {
	r := newLossRig(t)
	gitIn(t, r.wt, "config", "core.excludesFile", filepath.Join(r.repo, "excludes"))
	if err := os.WriteFile(filepath.Join(r.repo, "excludes"), []byte("cache/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.put("cache/a", "x")
	seen := r.look()
	r.put("cache/deep/b", "x")
	err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{Agreed: []string{seen.ID}})
	if got := protocol.WorkLossesToConfirm(err); len(got) != 1 || got[0].ID == seen.ID || !isThere(r.wt) {
		t.Fatalf("a file that nobody was asked about went: %v", err)
	}
}

// A copy that was to go to Rift's trash isn't deleted for good instead.
func TestRiftCopyForTheTrashIsNotDeletedForGood(t *testing.T) {
	r := newLossRig(t)
	r.put(riftMarkerFile, "ws\n")
	r.m.SetRiftBinary(filepath.Join(t.TempDir(), "gone"))
	if err := r.m.deleteRiftWorkspace(t.Context(), r.repo, r.wt, false); err == nil || !isThere(r.wt) {
		t.Fatalf("got %v", err)
	}
}

// A copy without a commit on its branch still has its other branches.
func TestWorkLossOfARiftCopyWithoutACommitCheckedOut(t *testing.T) {
	r := newLossRig(t)
	copied := filepath.Join(filepath.Dir(r.wt), "copy")
	if err := os.CopyFS(copied, os.DirFS(r.repo)); err != nil {
		t.Fatal(err)
	}
	r.wt = copied
	r.put(riftMarkerFile, "ws\n")
	gitIn(t, copied, "commit", "-q", "--allow-empty", "-m", "Only here")
	gitIn(t, copied, "checkout", "-q", "--orphan", "fresh")
	gitIn(t, copied, "rm", "-rqf", ".")
	if l := r.look(); l.CommitCount != 1 || !strings.Contains(l.Consequences(), "Only here") {
		t.Fatalf("got %+v", l)
	}
}

func TestWorkLossEndsWithItsContext(t *testing.T) {
	r := newLossRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.m.WorkLoss(ctx, r.repo, r.wt); err == nil {
		t.Error("a look that was cut short passes for a full one")
	}
}

// riftCopy has r.wt be a Rift copy on a machine where Rift isn't installed.
func (r *lossRig) riftCopy() {
	r.Helper()
	copied := filepath.Join(filepath.Dir(r.wt), "copy")
	if err := os.CopyFS(copied, os.DirFS(r.repo)); err != nil {
		r.Fatal(err)
	}
	if err := markMade(filepath.Join(canonicalPath(r.repo), ".git"), copied); err != nil {
		r.Fatal(err)
	}
	r.wt = copied
	r.put(riftMarkerFile, "ws\n")
	r.m.SetRiftBinary(filepath.Join(r.TempDir(), "gone"))
}

func TestDeleteARiftCopyWithoutRift(t *testing.T) {
	r := newLossRig(t)
	r.riftCopy()
	if l := r.look(); l.ID != "" || !strings.Contains(l.Consequences(), "Rift's own record of the copy stays") {
		t.Fatalf("a copy without work of its own: %+v", l)
	}
	if err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{}); err != nil || isThere(r.wt) || isThere(r.m.deletionPath(r.wt)) {
		t.Fatalf("nothing would be lost, but: %v", err)
	}
}

// The deletion waits for a command of Nova's in the copy. What comes there meanwhile
// isn't deleted without a question.
func TestDeleteARiftCopySeesWorkFromDuringItsWait(t *testing.T) {
	r := newLossRig(t)
	r.riftCopy()
	gate := &r.m.runner.folders
	leave, err := gate.enter(t.Context(), r.wt)
	if err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{}) }()
	for waits := false; !waits; time.Sleep(time.Millisecond) {
		select {
		case err := <-deleted:
			t.Fatalf("it didn't wait: %v", err)
		default:
		}
		gate.mu.Lock()
		waits = gate.closed[canonicalPath(r.wt)]
		gate.mu.Unlock()
	}
	r.put("new.go", "x")
	leave()
	if l := protocol.WorkLossesToConfirm(<-deleted); len(l) != 1 || l[0].ChangedCount != 1 || !isThere(filepath.Join(r.wt, "new.go")) {
		t.Errorf("asks about %+v", l)
	}
}

// Another program can keep a folder of the copy from going. Nova finishes once that is
// over, whatever was deleted before.
func TestFinishDeletingARiftCopyWithoutRift(t *testing.T) {
	for _, held := range []string{".", "build", ".git/held"} {
		t.Run(held, func(t *testing.T) {
			r := newLossRig(t)
			r.riftCopy()
			r.put(held+"/out", "x")
			at := filepath.Join(r.wt, held)
			if err := os.Chmod(at, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(at, 0o755) })
			for range 2 {
				err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{Force: true})
				if err == nil {
					t.Skip("this user can delete anything")
				}
				if !errors.Is(err, fs.ErrPermission) || !isThere(at) {
					t.Fatalf("while it is held: %v", err)
				}
			}
			if err := os.Chmod(at, 0o755); err != nil {
				t.Fatal(err)
			}
			err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{})
			seen := protocol.WorkLossesToConfirm(err)
			if len(seen) != 1 || seen[0].Unchecked == "" || !isThere(at) {
				t.Fatalf("without force: %v", err)
			}
			r.put("new.go", "x")
			err = r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{Agreed: []string{seen[0].ID}})
			if l := protocol.WorkLossesToConfirm(err); len(l) != 1 || !isThere(at) {
				t.Fatalf("with a yes from before a new file: %v", err)
			}
			if err := r.m.Delete(t.Context(), r.repo, r.wt, DeleteOptions{Force: true}); err != nil || isThere(r.wt) || isThere(r.m.deletionPath(r.wt)) {
				t.Fatalf("again: %v", err)
			}
		})
	}
}

// The .git of a copy can lead to the folder of another checkout, which stays whole.
func TestEndCheckoutLeavesOthersAlone(t *testing.T) {
	r := newLossRig(t)
	other := filepath.Join(r.repo, ".git")
	for name, lead := range map[string]func(at string) error{
		"file": func(at string) error { return os.WriteFile(at, []byte("gitdir: "+other+"\n"), 0o644) },
		"link": func(at string) error { return os.Symlink(other, at) },
	} {
		copied := t.TempDir()
		if err := lead(filepath.Join(copied, ".git")); err != nil {
			t.Fatal(err)
		}
		if !isCheckout(copied) {
			t.Fatalf("%s: no checkout before", name)
		}
		if err := endCheckout(copied); err != nil || isCheckout(copied) || !isCheckout(r.repo) {
			t.Errorf("%s: %v, the copy is one: %v, the other is one: %v", name, err, isCheckout(copied), isCheckout(r.repo))
		}
	}
}
