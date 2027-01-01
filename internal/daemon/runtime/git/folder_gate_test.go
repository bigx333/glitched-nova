package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// busyWorktree is a worktree of Nova's in which one status takes a second once there is a
// file started+".soon". There is started meanwhile, and a deletion that begins then makes
// started+".clash": git fails if the status writes its index.lock just then.
func busyWorktree(t *testing.T) (m *WorktreeManager, wt protocol.Worktree, admin, started string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	dir := canonicalPath(t.TempDir())
	started = filepath.Join(dir, "started")
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
*" status "*)
	if mv %[2]s.soon %[2]s 2>/dev/null; then
		sleep 1
		rm %[2]s
	fi ;;
*" worktree remove "*)
	[ -e %[2]s ] && : > %[2]s.clash ;;
esac
exec %[1]s "$@"
`, real, started)
	bin := filepath.Join(dir, "git")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_, repo := commitRepo(t, "a.txt")
	m = NewWorktreeManager(NewRunner(WithGitBinary(bin)), filepath.Join(dir, "data"), "")
	if wt, err = m.Ensure(t.Context(), EnsureWorktreeParams{RepoPath: repo, Name: "busy", NoRift: true}); err != nil {
		t.Fatal(err)
	}
	admin, ok := ownGitDir(wt.Path)
	if !ok {
		t.Fatal("no folder of git's")
	}
	return m, wt, admin, started
}

func TestDeleteAWorktreeWhoseStatusIsRead(t *testing.T) {
	m, wt, admin, started := busyWorktree(t)
	if err := os.WriteFile(started+".soon", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, _, err := m.runner.Run(t.Context(), filepath.Join(wt.Path, "."), PriorityBackground, nil, "status", "--porcelain")
		read <- err
	}()
	for !isThere(started) {
		time.Sleep(time.Millisecond)
	}
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err != nil {
		t.Errorf("delete: %v", err)
	}
	if isThere(started + ".clash") {
		t.Error("the deletion began while git was at work there")
	}
	if err := <-read; err != nil {
		t.Errorf("the status was cut off: %v", err)
	}
	if isThere(wt.Path) || isThere(admin) {
		t.Error("something is left of the worktree")
	}
}

// Git deletes its own folder of a worktree last, file by file. If that ends half way,
// the next try finishes it.
func TestDeleteAWorktreeThatIsHalfGone(t *testing.T) {
	for _, known := range []bool{true, false} {
		m, wt, admin, _ := busyWorktree(t)
		if err := os.RemoveAll(wt.Path); err != nil {
			t.Fatal(err)
		}
		if !known {
			if err := os.Remove(filepath.Join(admin, "gitdir")); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err != nil {
			t.Errorf("git knows it: %v: %v", known, err)
		}
	}
}

// Another program, such as a dev server, can keep git from emptying the folder. Git
// forgets the worktree all the same, and Nova has to finish once that program is done.
func TestDeleteAWorktreeInUseByAnotherProgram(t *testing.T) {
	m, wt, admin, _ := busyWorktree(t)
	busy := filepath.Join(wt.Path, "build")
	if err := os.MkdirAll(filepath.Join(busy, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(busy, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(busy, 0o755) })
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err == nil {
		t.Skip("this user can delete anything")
	}
	if isThere(admin) || !isThere(wt.Path) {
		t.Fatal("git left something else")
	}
	if err := os.Chmod(busy, 0o755); err != nil {
		t.Fatal(err)
	}
	// What is in the folder now can be new, so without force Nova asks.
	err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{})
	var ask *protocol.RPCError
	if !errors.As(err, &ask) || !isThere(busy) {
		t.Fatalf("without force: %v", err)
	}
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err != nil || isThere(wt.Path) {
		t.Fatalf("again: %v", err)
	}
	// The same path is nobody's now.
	if err := os.MkdirAll(wt.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err == nil || !isThere(wt.Path) {
		t.Errorf("a folder that isn't Nova's was deleted: %v", err)
	}
}

// The folder's .git file can go first. Nova's data can lie in a repository of the user's,
// which git would then take for the worktree's.
func TestDeleteAWorktreeWithoutItsGitFile(t *testing.T) {
	m, wt, admin, _ := busyWorktree(t)
	git := func(dir string, args ...string) {
		t.Helper()
		if _, _, err := m.runner.Run(t.Context(), dir, PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	git(m.dataDir, "init", "-q", "-b", "precious")
	git(wt.RepoPath, "branch", "precious")
	if err := m.noteDeletion(wt.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wt.Path, ".git")); err != nil {
		t.Fatal(err)
	}
	if loss, err := m.WorkLoss(t.Context(), wt.RepoPath, wt.Path); err != nil || loss.Unchecked == "" || loss.ChangedCount+loss.IgnoredCount != 0 {
		t.Errorf("what would go: %+v %v", loss, err)
	}
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true, DeleteBranch: true}); err != nil {
		t.Fatal(err)
	}
	if isThere(wt.Path) || isThere(admin) {
		t.Error("something is left of the worktree")
	}
	git(wt.RepoPath, "rev-parse", "--verify", "-q", "refs/heads/precious")
}

// Git keeps a worktree that the user locked, and so it isn't gone.
func TestDeleteALockedWorktreeWithoutItsFolder(t *testing.T) {
	m, wt, _, _ := busyWorktree(t)
	if _, _, err := m.runner.Run(t.Context(), wt.RepoPath, PriorityInteractive, nil, "worktree", "lock", wt.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(t.Context(), wt.RepoPath, wt.Path, DeleteOptions{Force: true}); err == nil {
		t.Error("a locked worktree counts as deleted")
	}
}

func TestFolderGate(t *testing.T) {
	t.Parallel()
	var g folderGate
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "ab")
	leave, err := g.enter(t.Context(), filepath.Join(a, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := g.shut(soon, a); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shut with a command inside: %v", err)
	}
	leave()
	open, err := g.shut(t.Context(), a) // The one that gave up left it open.
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.enter(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	other()
	in := make(chan error, 1)
	go func() {
		leave, err := g.enter(t.Context(), a)
		if err == nil {
			leave()
		}
		in <- err
	}()
	select {
	case <-in:
		t.Error("a command began in a worktree that is deleted")
	case <-time.After(20 * time.Millisecond):
	}
	open()
	if err := <-in; err != nil || len(g.running)+len(g.closed) != 0 {
		t.Errorf("%v, left %v %v", err, g.running, g.closed)
	}
}
