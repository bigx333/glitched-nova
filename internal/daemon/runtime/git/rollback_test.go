package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type rollbackRig struct {
	t      *testing.T
	m      *SnapshotManager
	r      *Runner
	top    string
	target RollbackTarget
}

// newRollbackRig has a repository with a commit.
func newRollbackRig(t *testing.T) *rollbackRig {
	t.Helper()
	isolateGitConfig(t)
	r := NewRunner()
	rig := &rollbackRig{t: t, r: r, top: canonicalPath(t.TempDir()), m: NewSnapshotManager(r, t.TempDir())}
	rig.git("init", "-q", "-b", "main")
	rig.git("config", "user.name", "T")
	rig.git("config", "user.email", "t@example.com")
	rig.write("a.txt", "one\n")
	rig.write("dir/b.txt", "b\n")
	rig.write(".gitignore", "*.env\n")
	rig.git("add", "-A")
	rig.git("commit", "-qm", "base")
	return rig
}

func (rig *rollbackRig) git(args ...string) string {
	rig.t.Helper()
	return gitIn(rig.t, rig.top, args...)
}

func (rig *rollbackRig) write(name, text string) {
	rig.t.Helper()
	abs := filepath.Join(rig.top, name)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		rig.t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(text), 0o644); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *rollbackRig) read(name string) string {
	data, err := os.ReadFile(filepath.Join(rig.top, name))
	if err != nil {
		return "none"
	}
	return string(data)
}

func (rig *rollbackRig) checkpoint() {
	rig.t.Helper()
	res, err := rig.m.Capture(context.Background(), CaptureParams{ThreadID: "thr_1", WorktreePath: rig.top})
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.target = RollbackTarget{ThreadID: "thr_1", Dir: rig.top, Checkpoint: res.Checkpoint}
}

func (rig *rollbackRig) preview() protocol.ThreadRollbackPreview {
	rig.t.Helper()
	p, err := rig.m.PreviewRollback(context.Background(), rig.target)
	if err != nil {
		rig.t.Fatal(err)
	}
	return p
}

func (rig *rollbackRig) rollback(state string) *protocol.RollbackUndo {
	rig.t.Helper()
	u, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target, State: state})
	if err != nil || u == nil {
		rig.t.Fatalf("rollback: %v, %v", u, err)
	}
	return u
}

func (rig *rollbackRig) undo(id string) error {
	return rig.m.UndoRollback(context.Background(), "thr_1", rig.top, id, func([]protocol.Checkpoint, []protocol.TurnDiff) error { return nil })
}

func (rig *rollbackRig) offered() bool {
	return rig.m.RollbackUndo(context.Background(), "thr_1", rig.top) != nil
}

// all is every file, link and folder of the checkout, and what is staged.
func (rig *rollbackRig) all() string {
	rig.t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(rig.top, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		text := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(abs)
			if err != nil {
				return err
			}
			text = string(data)
		} else if info.Mode()&fs.ModeSymlink != 0 {
			text, _ = os.Readlink(abs)
		}
		rel, _ := filepath.Rel(rig.top, abs)
		fmt.Fprintf(&out, "%s %v %q\n", rel, info.Mode(), text)
		return nil
	})
	if err != nil {
		rig.t.Fatal(err)
	}
	return out.String() + rig.git("ls-files", "-s", "-v") + rig.git("status", "--porcelain")
}

func TestRollbackShowsAndKeepsTheUsersWork(t *testing.T) {
	rig := newRollbackRig(t)
	rig.write("a.txt", "one\nagent\n")
	rig.write("new.txt", "of the agent\n")
	rig.write("gone.txt", "comes back\n")
	rig.checkpoint()

	rig.git("add", "-A")
	rig.write("a.txt", "one\nagent\nmine, committed\n")
	rig.git("commit", "-qam", "mine")
	rig.write("a.txt", "one\nagent\nmine, committed\nmine, not committed\n")
	rig.write("dir/b.txt", "b, committed later\n")
	rig.git("commit", "-qm", "b", "dir/b.txt")
	rig.git("rm", "-q", "--cached", "new.txt")
	rig.git("commit", "-qm", "untrack")
	rig.write("new.txt", "mine, untracked\n")
	os.Remove(filepath.Join(rig.top, "gone.txt"))
	rig.write("staged.txt", "staged\n")
	rig.git("add", "staged.txt")
	rig.write("staged.txt", "staged, then changed\n")
	rig.write("other.txt", "in nobody's way\n")
	rig.write("x.env", "secret\n")
	before, commit := rig.all(), rig.git("rev-parse", "HEAD")

	p := rig.preview()
	want := []protocol.RollbackFile{
		{Path: "a.txt", Action: protocol.RollbackChanges, Uncommitted: true},
		{Path: "gone.txt", Action: protocol.RollbackRestores, Uncommitted: true},
		{Path: "new.txt", Action: protocol.RollbackChanges, Uncommitted: true},
		{Path: "staged.txt", Action: protocol.RollbackDeletes, Uncommitted: true},
		{Path: "dir/b.txt", Action: protocol.RollbackChanges},
	}
	if !slices.Equal(p.Files, want) || p.Commits != 3 {
		t.Fatalf("the preview has %d commits and %+v", p.Commits, p.Files)
	}
	if rig.all() != before {
		t.Fatal("the preview changed something")
	}
	u := rig.rollback(p.State)
	if rig.read("a.txt") != "one\nagent\n" || rig.read("new.txt") != "of the agent\n" || rig.read("gone.txt") != "comes back\n" ||
		rig.read("staged.txt") != "none" || rig.read("other.txt") != "in nobody's way\n" || rig.read("x.env") != "secret\n" {
		t.Fatalf("after the rollback there is\n%s", rig.all())
	}
	if rig.git("rev-parse", "HEAD") != commit {
		t.Fatal("the rollback moved the branch")
	}
	if len(rig.preview().Files) != 0 {
		t.Fatalf("a second rollback would change %+v", rig.preview().Files)
	}
	if !rig.offered() {
		t.Fatal("no undo is offered")
	}
	if err := rig.undo(u.ID); err != nil {
		t.Fatal(err)
	}
	if after := rig.all(); after != before {
		t.Fatalf("before:\n%s\nafter the undo:\n%s", before, after)
	}
	if rig.git("show", ":staged.txt") != "staged" || rig.offered() || len(rig.m.undoFolders("thr_1")) != 0 {
		t.Error("the undo left something")
	}
}

// What only the snapshot has must be in the repository after a rollback, or git
// can't commit it.
func TestRollbackLeavesARepositoryThatCanCommit(t *testing.T) {
	rig := newRollbackRig(t)
	rig.write("a.txt", "of the agent\n")
	rig.write("new.txt", "new\n")
	rig.checkpoint()
	rig.write("a.txt", "later\n")
	os.Remove(filepath.Join(rig.top, "new.txt"))
	rig.rollback("")
	rig.git("commit", "-qm", "what the agent did")
	if got := rig.git("show", "HEAD:new.txt"); got != "new" {
		t.Fatalf("committed %q", got)
	}
	rig.git("fsck", "--strict")

	// An older Nova left an index that names what only the snapshot has.
	rig = newRollbackRig(t)
	rig.write("new.txt", "new\n")
	rig.checkpoint()
	if _, _, err := rig.r.Run(context.Background(), rig.top, PriorityInteractive, rig.target.env(), "read-tree", "--reset", "-u", rig.target.Checkpoint.TreeSHA); err != nil {
		t.Fatal(err)
	}
	rig.write("a.txt", "later\n")
	rig.rollback("")
	rig.git("commit", "-qm", "what the agent did")
}

func TestRollbackRefusesWhatTheUserDidNotSee(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", "mine\n")
	state := rig.preview().State
	for name, change := range map[string]func(){
		"edit":   func() { rig.write("a.txt", "mine, more\n") },
		"staged": func() { rig.git("add", "a.txt") },
		"file":   func() { rig.write("dir/b.txt", "also\n") },
	} {
		change()
		before := rig.all()
		_, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target, State: state})
		if !errors.Is(err, ErrRollbackChanged) || rig.all() != before || len(rig.m.undoFolders("thr_1")) != 0 {
			t.Errorf("%s: %v", name, err)
		}
		state = rig.preview().State
	}
}

func TestUndoIsGoneOnceItWouldLoseSomething(t *testing.T) {
	for name, change := range map[string]func(*rollbackRig){
		"edited":     func(rig *rollbackRig) { rig.write("a.txt", "newer\n") },
		"deleted":    func(rig *rollbackRig) { os.Remove(filepath.Join(rig.top, "a.txt")) },
		"in the way": func(rig *rollbackRig) { rig.write("late.txt", "newer\n") },
		"staged":     func(rig *rollbackRig) { rig.write("x.txt", "x"); rig.git("add", "x.txt") },
		"committed":  func(rig *rollbackRig) { rig.git("commit", "-q", "--allow-empty", "-m", "newer") },
		"branch":     func(rig *rollbackRig) { rig.git("checkout", "-q", "-b", "other") },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRollbackRig(t)
			rig.checkpoint()
			rig.write("a.txt", "mine\n")
			rig.write("late.txt", "mine\n")
			rig.git("add", "late.txt")
			u := rig.rollback("")
			rig.write("elsewhere.txt", "this is in nobody's way\n")
			if !rig.offered() {
				t.Fatal("no undo is offered")
			}
			change(rig)
			before := rig.all()
			if rig.offered() {
				t.Error("the undo is still offered")
			}
			err := rig.undo(u.ID)
			if !errors.Is(err, ErrUndoChanged) || rig.all() != before {
				t.Errorf("the undo says %v", err)
			}
			if name == "edited" && !strings.Contains(err.Error(), "a.txt") {
				t.Errorf("%v doesn't name the file", err)
			}
		})
	}
}

func TestUndoGoesBackStepByStep(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	var before []string
	for i := range 4 {
		rig.write("a.txt", fmt.Sprintf("mine %d\n", i))
		rig.write(fmt.Sprintf("new%d.txt", i), "new\n")
		rig.git("add", "-A")
		before = append(before, rig.all())
		rig.rollback("")
	}
	for i := 3; i > 0; i-- {
		u := rig.m.RollbackUndo(context.Background(), "thr_1", rig.top)
		if i < 3 && u != nil {
			t.Fatal("an edit was made after the rollback before, so its undo would lose it")
		}
		if i < 3 {
			break
		}
		if err := rig.undo(u.ID); err != nil || rig.all() != before[i] {
			t.Fatalf("undo %d: %v", i, err)
		}
	}
	if n := len(rig.m.undoFolders("thr_1")); n != 2 {
		t.Errorf("there are %d copies left", n)
	}

	// Three rollbacks with nothing done between them.
	rig = newRollbackRig(t)
	var targets []RollbackTarget
	for i := range 4 {
		rig.write("a.txt", fmt.Sprintf("turn %d\n", i))
		rig.checkpoint()
		targets = append(targets, rig.target)
	}
	rig.write("a.txt", "mine\n")
	before = []string{rig.all()}
	for i := 3; i >= 1; i-- {
		rig.target = targets[i]
		rig.rollback("")
		before = append(before, rig.all())
	}
	for i := 2; i >= 0; i-- {
		u := rig.m.RollbackUndo(context.Background(), "thr_1", rig.top)
		if u == nil {
			t.Fatalf("step %d isn't offered", i)
		}
		if err := rig.undo(u.ID); err != nil || rig.all() != before[i] {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if rig.read("a.txt") != "mine\n" {
		t.Errorf("the user's edit is %q", rig.read("a.txt"))
	}
}

func TestRollbackThatIsTooBigToKeep(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", strings.Repeat("mine\n", 100))
	if err := os.Chmod(filepath.Join(rig.top, "a.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig.m.maxRollbackBytes = 100
	p := rig.preview()
	if p.CopyBytes <= p.CopyLimit || p.CopyLimit != 100 {
		t.Fatalf("the preview says %d of %d", p.CopyBytes, p.CopyLimit)
	}
	// Another text of the same size and time, as a program that syncs makes it.
	info, err := os.Stat(filepath.Join(rig.top, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rig.write("a.txt", strings.Repeat("also\n", 100))
	if err := os.Chtimes(filepath.Join(rig.top, "a.txt"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if rig.preview().State == p.State {
		t.Error("another text has the same state")
	}
	p = rig.preview()
	before := rig.all()
	params := RollbackParams{RollbackTarget: rig.target, State: p.State}
	if _, err := rig.m.Rollback(context.Background(), params); !errors.Is(err, ErrRollbackTooBig) || rig.all() != before {
		t.Fatalf("without a yes: %v", err)
	}
	params.WithoutUndo = true
	if u, err := rig.m.Rollback(context.Background(), params); err != nil || u != nil || rig.read("a.txt") != "one\n" || rig.offered() {
		t.Fatalf("with a yes: %v, %v", u, err)
	}
	if info, err := os.Stat(filepath.Join(rig.top, "a.txt")); err != nil || info.Mode() != 0o600 {
		t.Errorf("a.txt is %v, %v", info.Mode(), err)
	}
	left, _ := filepath.Glob(filepath.Join(rig.m.threadFolder("thr_1"), "*rollback*"))
	if again := rig.preview(); len(again.Files) != 0 || len(left) != 0 {
		t.Errorf("still to do is %v, and it left %v", again.Files, left)
	}
}

func TestRollbackThatFailsPutsEverythingBack(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", "mine\n")
	before := rig.all()
	lock := filepath.Join(rig.top, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target})
	if err == nil {
		t.Fatal("it went on beside another git command")
	}
	os.Remove(lock)
	if rig.all() != before {
		t.Errorf("%v, and there is\n%s", err, rig.all())
	}
}

func TestRollbackLeavesARepositoryInsideAlone(t *testing.T) {
	rig := newRollbackRig(t)
	rig.write("sub", "a file\n")
	rig.checkpoint()
	os.Remove(filepath.Join(rig.top, "sub"))
	rig.write("sub/x.txt", "x\n")
	gitIn(t, filepath.Join(rig.top, "sub"), "init", "-q")
	before := rig.all()
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target}); err == nil || rig.all() != before {
		t.Fatalf("it says %v", err)
	}
}

func TestRollbackShowsWhatIsOnlyStaged(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", "staged\n")
	rig.write("new.txt", "staged\n")
	rig.write("folder", "staged\n")
	rig.git("add", "-A")
	rig.write("a.txt", "one\n") // As in the checkpoint.
	os.Remove(filepath.Join(rig.top, "new.txt"))
	os.Remove(filepath.Join(rig.top, "folder"))
	rig.write("folder/untracked.txt", "stays\n")
	before, p := rig.all(), rig.preview()
	want := []protocol.RollbackFile{
		{Path: "a.txt", Action: protocol.RollbackUnstages, Uncommitted: true},
		{Path: "folder", Action: protocol.RollbackUnstages, Uncommitted: true},
		{Path: "new.txt", Action: protocol.RollbackUnstages, Uncommitted: true},
	}
	if !slices.Equal(p.Files, want) {
		t.Fatalf("the preview has %+v", p.Files)
	}
	if err := rig.undo(rig.rollback(p.State).ID); err != nil || rig.all() != before || rig.git("show", ":new.txt") != "staged" {
		t.Errorf("undo: %v\n%s", err, rig.all())
	}
}

func TestRollbackShowsNewLineEndings(t *testing.T) {
	rig := newRollbackRig(t)
	rig.write(".gitattributes", "*.txt text eol=lf\n")
	rig.git("add", "-A")
	rig.git("commit", "-qm", "attributes")
	rig.checkpoint()
	rig.write("a.txt", "one\r\n")
	p := rig.preview()
	if len(p.Files) != 1 || p.Files[0].Path != "a.txt" || p.Files[0].Action != protocol.RollbackChanges {
		t.Fatalf("the preview has %+v", p.Files)
	}
	u := rig.rollback(p.State)
	if rig.read("a.txt") != "one\n" {
		t.Fatalf("it is %q", rig.read("a.txt"))
	}
	if err := rig.undo(u.ID); err != nil || rig.read("a.txt") != "one\r\n" {
		t.Errorf("undo: %v, %q", err, rig.read("a.txt"))
	}
}

func TestRollbackWritesFilesAsGitDoes(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write(".git/info/exclude", ".gitattributes\n")
	rig.write("dir/.gitattributes", "*.txt text eol=crlf\n") // git doesn't have it.
	rig.write("dir/b.txt", "mine\r\n")
	rig.write("a.txt", "mine\n")
	p := rig.preview()
	rig.git("config", "core.autocrlf", "true")
	if rig.preview().State == p.State {
		t.Error("another outcome has the same state")
	}
	u := rig.rollback("")
	if rig.read("dir/b.txt") != "b\r\n" || rig.read("a.txt") != "one\r\n" || !rig.offered() {
		t.Fatalf("b.txt is %q, a.txt %q", rig.read("dir/b.txt"), rig.read("a.txt"))
	}
	if err := rig.undo(u.ID); err != nil || rig.read("dir/b.txt") != "mine\r\n" {
		t.Errorf("undo: %v", err)
	}
}

func TestRollbackLeavesOutWhatASparseCheckoutDoes(t *testing.T) {
	rig := newRollbackRig(t)
	rig.write("dir/c.txt", "c\n")
	rig.write("late/x.txt", "x\n")
	rig.git("add", "-A")
	rig.git("commit", "-qm", "c")
	rig.checkpoint()
	rig.write("dir/b.txt", "newer\n")
	rig.git("rm", "-q", "dir/c.txt", "late/x.txt")
	rig.git("commit", "-qam", "newer")
	rig.git("sparse-checkout", "set", "--no-cone", "/a.txt")
	rig.write("late", "in the way of late/x.txt\n")
	rig.write("a.txt", "mine\n")
	before, p := rig.all(), rig.preview()
	if len(p.Files) != 1 || p.Files[0].Path != "a.txt" {
		t.Fatalf("the preview has %+v", p.Files)
	}
	u := rig.rollback(p.State)
	if got := rig.git("status", "--porcelain"); rig.read("a.txt") != "one\n" || rig.read("dir/b.txt") != "none" || got != "M  dir/b.txt\nA  dir/c.txt\nA  late/x.txt\n?? late" || rig.read("late") != "in the way of late/x.txt\n" {
		t.Errorf("a.txt is %q, dir/b.txt %q, and git says %q", rig.read("a.txt"), rig.read("dir/b.txt"), got)
	}
	if err := rig.undo(u.ID); err != nil || rig.all() != before {
		t.Errorf("undo: %v", err)
	}
}

func TestRollbackLeavesWhoMayReadAFile(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	mode := func(name string) fs.FileMode {
		info, err := os.Stat(filepath.Join(rig.top, name))
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode()
	}
	for name, mode := range map[string]fs.FileMode{"dir/b.txt": 0o600, "a.txt": 0o700} {
		if err := os.Chmod(filepath.Join(rig.top, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	rig.write("other.txt", "mine\n")
	rig.git("add", "-A") // For git a.txt has changed.
	p := rig.preview()
	if len(p.Files) != 2 || p.Files[0].Path != "a.txt" || p.Files[1].Path != "other.txt" {
		t.Fatalf("the preview has %+v", p.Files)
	}
	const want = fs.FileMode(0o664) // More than the umask leaves.
	if err := os.Chmod(filepath.Join(rig.top, ".git", "index"), want); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target, State: "another"}); !errors.Is(err, ErrRollbackChanged) || mode(".git/index") != want {
		t.Errorf("it says %v, and the index is %v", err, mode(".git/index"))
	}
	u := rig.rollback(p.State)
	if mode(".git/index") != want {
		t.Errorf("the index is %v", mode(".git/index"))
	}
	if mode("a.txt") != 0o600 || mode("dir/b.txt") != 0o600 {
		t.Errorf("a.txt is %v and b.txt %v", mode("a.txt"), mode("dir/b.txt"))
	}
	if err := rig.undo(u.ID); err != nil || mode("a.txt") != 0o700 || mode("dir/b.txt") != 0o600 || mode(".git/index") != want {
		t.Errorf("undo: %v, a.txt is %v and b.txt %v", err, mode("a.txt"), mode("dir/b.txt"))
	}
}

// The file itself comes back, with all that belongs to it.
func TestUndoBringsTheSameFileBack(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", "mine\n")
	rig.write("late.txt", "mine\n")
	rig.git("add", "late.txt")
	stat := func(name string) os.FileInfo {
		info, err := os.Stat(filepath.Join(rig.top, name))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	a, late := stat("a.txt"), stat("late.txt")
	open, err := os.OpenFile(filepath.Join(rig.top, "a.txt"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	u := rig.rollback("")
	if os.SameFile(a, stat("a.txt")) {
		t.Fatal("the rollback wrote into the user's file")
	}
	if err := rig.undo(u.ID); err != nil || !os.SameFile(a, stat("a.txt")) || !os.SameFile(late, stat("late.txt")) || !stat("a.txt").ModTime().Equal(a.ModTime()) {
		t.Fatalf("other files came back: %v", err)
	}

	u = rig.rollback("")
	if _, err := open.WriteString("more\n"); err != nil { // Into the file that was kept.
		t.Fatal(err)
	}
	if rig.offered() {
		t.Error("an undo to something else is offered")
	}
	if err := rig.undo(u.ID); !errors.Is(err, ErrUndoChanged) || !strings.Contains(err.Error(), "went on writing") || !strings.Contains(err.Error(), "a.txt") {
		t.Errorf("the undo says %v", err)
	}
}

// There the file can't be kept itself, so its text and mode are.
func TestUndoFromAnotherFileSystem(t *testing.T) {
	rig := newRollbackRig(t)
	other, err := os.MkdirTemp("/dev/shm", "nova-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(other) })
	if os.Link(filepath.Join(rig.top, "a.txt"), filepath.Join(other, "a.txt")) == nil {
		t.Skip("it is the same file system")
	}
	rig.m.dataDir = other
	rig.checkpoint()
	rig.write("a.txt", "mine\n")
	if err := os.Chmod(filepath.Join(rig.top, "a.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := rig.all()
	u := rig.rollback("")
	if rig.read("a.txt") != "one\n" || !rig.offered() {
		t.Fatalf("a.txt is %q", rig.read("a.txt"))
	}
	if err := rig.undo(u.ID); err != nil || rig.all() != before {
		t.Errorf("undo: %v", err)
	}
}

// Git can't move a pack from the repository's disk to another one, which the temp
// folder and Nova's data folder can be on.
func TestRollbackAcrossDisks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has a second file system, /dev/shm, without setting one up")
	}
	for _, which := range []string{"temp folder", "data folder"} {
		t.Run(which, func(t *testing.T) {
			rig := newRollbackRig(t)
			other, err := os.MkdirTemp("/dev/shm", "nova-test-")
			if err != nil {
				t.Fatal(err) // A skip would hide that nothing tests this.
			}
			t.Cleanup(func() { os.RemoveAll(other) })
			if err := os.Link(filepath.Join(rig.top, "a.txt"), filepath.Join(other, "a.txt")); !errors.Is(err, syscall.EXDEV) {
				t.Fatalf("%s and %s are no two file systems: %v", rig.top, other, err)
			}
			if which == "temp folder" {
				t.Setenv("TMPDIR", other)
			} else {
				rig.m.dataDir = other
			}
			rig.write("a.txt", "of the agent\n")
			rig.write("new.txt", "new\n")
			rig.checkpoint() // Only it has these two texts.
			rig.write("a.txt", "mine\n")
			rig.write("staged.txt", "only staged\n")
			rig.git("add", "staged.txt")
			staged := rig.git("rev-parse", ":staged.txt")
			rig.write("staged.txt", "staged, then changed\n")
			before := rig.all()

			u := rig.rollback("")
			if rig.read("a.txt") != "of the agent\n" || rig.read("new.txt") != "new\n" || rig.read("staged.txt") != "none" {
				t.Fatalf("after the rollback there is\n%s", rig.all())
			}
			if rig.git("show", ":a.txt") != "of the agent" || rig.git("show", ":new.txt") != "new" {
				t.Error("git can't read what the index names")
			}
			if left, _ := filepath.Glob(filepath.Join(rig.top, ".git", "objects", "pack", "*")); len(left) != 0 {
				t.Errorf("left in the repository: %q", left)
			}
			if left, _ := filepath.Glob(filepath.Join(other, "nova-*")); len(left) != 0 {
				t.Errorf("left in the temp folder: %q", left)
			}
			// As after git gc: only the undo's copy has what was staged.
			if err := os.Remove(filepath.Join(rig.top, ".git", "objects", staged[:2], staged[2:])); err != nil {
				t.Fatal(err)
			}
			if err := rig.undo(u.ID); err != nil || rig.all() != before || rig.git("show", ":staged.txt") != "only staged" {
				t.Errorf("undo: %v\n%s", err, rig.all())
			}
		})
	}
}

func TestRollbackShowsAStagedSubmodule(t *testing.T) {
	rig := newRollbackRig(t)
	sub := filepath.Join(rig.top, "sub")
	gitIn(t, rig.top, "init", "-q", "sub")
	for _, n := range []string{"1", "2"} {
		gitIn(t, sub, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", n)
		if rig.git("add", "sub"); n == "1" {
			rig.git("commit", "-qm", "sub")
			rig.checkpoint()
		}
	}
	rig.write("a.txt", "mine\n")
	before, p := rig.all(), rig.preview()
	if len(p.Files) != 2 || p.Files[1] != (protocol.RollbackFile{Path: "sub", Action: protocol.RollbackUnstages, Uncommitted: true}) {
		t.Fatalf("the preview has %+v", p.Files)
	}
	if err := rig.undo(rig.rollback(p.State).ID); err != nil || rig.all() != before {
		t.Errorf("undo: %v", err)
	}
	rig.git("commit", "-qm", "newer sub")
	if p = rig.preview(); len(p.Files) != 2 || p.Files[1] != (protocol.RollbackFile{Path: "sub", Action: protocol.RollbackUnstages}) {
		t.Errorf("once it is committed, the preview has %+v", p.Files)
	}
}

// Such a rollback has no copy to go back to, so it must be possible to end it.
func TestRollbackThatStoppedBeforeTheIndexCanBeRepeated(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	rig.write("a.txt", "newer\n")
	rig.git("commit", "-qam", "newer")
	rig.write("a.txt", "one\n") // It was written, and the index wasn't.
	p := rig.preview()
	if len(p.Files) != 1 || p.Files[0].Action != protocol.RollbackUnstages {
		t.Fatalf("the preview has %+v", p.Files)
	}
	if rig.rollback(p.State); rig.git("show", ":a.txt") != "one" || len(rig.preview().Files) != 0 {
		t.Errorf("staged is %q", rig.git("show", ":a.txt"))
	}
}

func TestRollbackRefusesNamesItCantKeep(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	os.Remove(filepath.Join(rig.top, "a.txt"))
	if err := os.Symlink("\xff", filepath.Join(rig.top, "a.txt")); err != nil {
		t.Skip(err) // Not every file system has such names.
	}
	before := rig.all()
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target}); err == nil || !strings.Contains(err.Error(), "UTF-8") || rig.all() != before {
		t.Errorf("it says %v", err)
	}

	rig = newRollbackRig(t)
	if err := os.Symlink("\xff", filepath.Join(rig.top, "link")); err != nil {
		t.Fatal(err)
	}
	rig.checkpoint()
	os.Remove(filepath.Join(rig.top, "link"))
	before = rig.all()
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target}); err == nil || !strings.Contains(err.Error(), "UTF-8") || rig.all() != before {
		t.Errorf("with the link in the checkpoint it says %v", err)
	}
}

func TestGlanceSeesASave(t *testing.T) {
	name := filepath.Join(t.TempDir(), "a.txt")
	write := func(to string) {
		if err := os.WriteFile(to, []byte("text\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	none := glanceAt(name)
	write(name)
	was := glanceAt(name)
	if none.same() || !was.same() {
		t.Error("a new file")
	}
	old := was.info.ModTime().Add(-time.Hour)
	if err := os.Chtimes(name, old, old); err != nil {
		t.Fatal(err)
	}
	was = glanceAt(name)
	if write(name); was.same() {
		t.Error("the same text, saved in place")
	}
	was = glanceAt(name)
	time.Sleep(20 * time.Millisecond) // A file system's clock can be that coarse.
	if err := os.WriteFile(name, []byte("TEXT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, was.info.ModTime(), was.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && was.same() {
		t.Error("another text in place, with the time set back")
	}
	was = glanceAt(name)
	write(name + ".new")
	if err := os.Chtimes(name+".new", was.info.ModTime(), was.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name+".new", name); err != nil || was.same() {
		t.Errorf("another file of the same time and size: %v", err)
	}
}

// A link that comes in between leads nowhere.
func TestMoveStaysInTheCheckout(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "b.txt"), []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(rig.top, "dir"))
	if err := os.Symlink(outside, filepath.Join(rig.top, "dir")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rig.top)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pruneDirs(root, "dir")
	if err := makeDir(root, "dir/new", 0); err == nil {
		t.Error("it made a folder outside")
	}
	if err := root.Rename("a.txt", "dir/b.txt"); err == nil {
		t.Error("it wrote a file outside")
	}
	if text, _ := os.ReadFile(filepath.Join(outside, "b.txt")); string(text) != "theirs\n" {
		t.Errorf("outside is %q", text)
	}
}

// A file that is saved while git restores it is never taken for git's.
func TestUndoKeepsWhatWasSavedDuringTheRollback(t *testing.T) {
	for during, is := range map[string]string{"checkout-index": "mine", "--refresh": "one"} { // As the files are compared, and once they are restored.
		rig := newRollbackRig(t)
		rig.checkpoint()
		rig.write("a.txt", "mine\n")
		rig.write("dir/b.txt", "mine\n")
		real, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\n" + real + ` "$@"` + "\ncode=$?\ncase \" $* \" in *\" " + during + " \"*) if [ \"$(cat '" + filepath.Join(rig.top, "a.txt") + "')\" = " + is + " ]; then echo saved > '" + filepath.Join(rig.top, "a.txt") + "'; fi;; esac\nexit $code\n"
		rig.r.gitBin = filepath.Join(t.TempDir(), "git")
		if err := os.WriteFile(rig.r.gitBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		u, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target})
		if rig.read("a.txt") != "saved\n" {
			t.Errorf("%s: a.txt is %q", during, rig.read("a.txt"))
		}
		if during == "checkout-index" {
			if !errors.Is(err, ErrRollbackChanged) || rig.read("dir/b.txt") != "mine\n" {
				t.Errorf("it went on: %v", err)
			}
		} else if err != nil || u != nil || rig.offered() {
			t.Errorf("an undo is offered that would lose the file: %v, %v", u, err)
		}
	}
}

// Nova can end at any time. What it was doing can still be undone.
func TestUndoAfterNovaEndedInTheMiddle(t *testing.T) {
	start := func() (*rollbackRig, string, *undoRecord) {
		rig := newRollbackRig(t)
		rig.checkpoint()
		rig.write("a.txt", "mine\n")
		rig.write("dir/b.txt", "mine\n")
		rig.git("add", "a.txt")
		before := rig.all()
		rig.rollback("")
		u, err := rig.m.lastUndo("thr_1")
		if err != nil {
			t.Fatal(err)
		}
		return rig, before, u
	}
	undo := func(rig *rollbackRig, before string, u *undoRecord) {
		t.Helper()
		if !rig.offered() {
			t.Fatal("no undo is offered")
		}
		if err := rig.undo(u.ID); err != nil || rig.all() != before {
			t.Errorf("undo: %v\n%s", err, rig.all())
		}
	}

	rig, before, u := start() // One of the files was written, one was being replaced, and the index wasn't.
	rig.write("dir/b.txt", "mine\n")
	os.Remove(filepath.Join(rig.top, "a.txt"))
	was, err := os.ReadFile(filepath.Join(u.folder, "index"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.top, ".git", "index"), was, 0o644); err != nil {
		t.Fatal(err)
	}
	u.Moving = true
	if err := u.save(); err != nil {
		t.Fatal(err)
	}
	undo(rig, before, u)

	rig, before, u = start() // The undo had taken a file away.
	u.Moving = true
	if err := u.save(); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(rig.top, "a.txt"))
	os.MkdirAll(filepath.Join(rig.top, ".nova-undo-"+u.ID), 0o700)
	undo(rig, before, u)

	rig, _, _ = start() // It was making a copy.
	draft := filepath.Join(rig.m.threadFolder("thr_1"), rollbackDraft+"1")
	if err := os.MkdirAll(draft, 0o700); err != nil {
		t.Fatal(err)
	}
	if !rig.offered() {
		t.Error("the copy before it isn't offered")
	}
	if _, err := os.Stat(draft); err != nil {
		t.Error("to look took the copy away")
	}
}

func TestUndoIsGoneOnceAFileIsMarked(t *testing.T) {
	for _, mark := range []string{"--assume-unchanged", "--skip-worktree"} {
		rig := newRollbackRig(t)
		rig.checkpoint()
		rig.write("a.txt", "mine\n")
		rig.rollback("")
		rig.git("status") // This writes the index too.
		if !rig.offered() {
			t.Fatal("no undo is offered")
		}
		rig.git("update-index", mark, "dir/b.txt")
		if rig.offered() {
			t.Errorf("the undo would take %s back", mark)
		}
	}
}

func TestRollbackAndUndoStayInTheCheckout(t *testing.T) {
	for _, there := range []bool{true, false} { // the folder outside, at the undo
		rig := newRollbackRig(t)
		rig.write("dir/sub/c.txt", "c\n")
		rig.checkpoint()
		outside := t.TempDir()
		if err := os.Mkdir(filepath.Join(outside, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		os.RemoveAll(filepath.Join(rig.top, "dir"))
		if err := os.Symlink(outside, filepath.Join(rig.top, "dir")); err != nil {
			t.Fatal(err)
		}
		before := rig.all()
		u := rig.rollback("")
		if there {
			if err := rig.undo(u.ID); err != nil || rig.all() != before {
				t.Fatalf("undo: %v", err)
			}
		} else {
			os.Remove(filepath.Join(outside, "sub"))
			if err := rig.undo(u.ID); err != nil || rig.all() != before {
				t.Fatalf("undo: %v", err)
			}
		}
		if found, _ := os.ReadDir(outside); (len(found) != 0) != there {
			t.Errorf("there is %v outside", found)
		}
	}
}

func TestRollbackRefusesWhatCantBeCopied(t *testing.T) {
	rig := newRollbackRig(t)
	rig.checkpoint()
	// A path that can't be read stands for all that can go wrong with a copy.
	rig.write("a.txt", "mine\n")
	rig.m.dataDir = filepath.Join(rig.top, "a.txt")
	before := rig.all()
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target}); err == nil || rig.all() != before {
		t.Fatalf("without a place for the copy: %v", err)
	}
	rig.m.dataDir = t.TempDir()
	os.Remove(filepath.Join(rig.top, "a.txt"))
	l, err := net.Listen("unix", filepath.Join(rig.top, "a.txt"))
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	if _, err := rig.m.Rollback(context.Background(), RollbackParams{RollbackTarget: rig.target}); err == nil || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("with a socket: %v", err)
	}
	if left, _ := os.ReadDir(rig.m.threadFolder("thr_1")); len(left) != 0 {
		t.Errorf("it left %v", left)
	}
}

// Whatever there is, a rollback changes what the preview says and nothing else,
// and the undo gives all of it back.
func TestRollbackAndUndoOfRandomChanges(t *testing.T) {
	names := []string{"a.txt", "dir/b.txt", "dir", "dir/c", "dir/c/d.txt", "e", "e/f.txt", "g.env", "h ü.txt", "i"}
	mess := func(rig *rollbackRig, rnd *rand.Rand) {
		for range 1 + rnd.Intn(8) {
			name := names[rnd.Intn(len(names))]
			abs := filepath.Join(rig.top, name)
			switch n := rnd.Intn(12); {
			case n < 6:
				if above := obstacle(rig.top, name); above != "" {
					os.Remove(filepath.Join(rig.top, above))
				}
				os.MkdirAll(filepath.Dir(abs), 0o755)
				if rnd.Intn(4) == 0 {
					os.RemoveAll(abs)
				}
				switch rnd.Intn(5) {
				case 0:
					os.Symlink("a.txt", abs)
				case 1:
					os.WriteFile(abs, []byte("run\n"), 0o755)
				default:
					os.WriteFile(abs, []byte(fmt.Sprintf("text %d\n", rnd.Intn(4))), 0o644)
				}
			case n < 8:
				os.RemoveAll(abs)
			case n == 8:
				os.RemoveAll(abs)
				if obstacle(rig.top, name) == "" {
					os.MkdirAll(abs, 0o755)
				}
			case n == 9:
				rig.git("add", "-A")
			case n == 10:
				rig.git("add", "-A")
				rig.git("commit", "-q", "--allow-empty", "-m", "c")
			case n == 11:
				if rig.git("ls-files", "a.txt") != "" {
					rig.git("update-index", "--assume-unchanged", "a.txt")
				}
			}
		}
	}
	files := func(all string) map[string]string {
		out := map[string]string{}
		for _, line := range strings.Split(all, "\n") {
			if i := strings.Index(line, " -rw"); i > 0 {
				out[line[:i]] = line[i:]
			} else if i := strings.Index(line, " L"); i > 0 {
				out[line[:i]] = line[i:]
			}
		}
		return out
	}
	for seed := range int64(40) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rnd := rand.New(rand.NewSource(seed))
			rig := newRollbackRig(t)
			mess(rig, rnd)
			rig.checkpoint()
			mess(rig, rnd)
			before, p := rig.all(), rig.preview()
			// What git itself makes of a copy of the checkout.
			byGit := *rig
			byGit.top = filepath.Join(canonicalPath(t.TempDir()), "copy")
			if out, err := exec.Command("cp", "-a", rig.top, byGit.top).CombinedOutput(); err != nil {
				t.Fatalf("cp: %v: %s", err, out)
			}
			if byGit.git("ls-files", "a.txt") != "" {
				byGit.git("update-index", "--no-assume-unchanged", "a.txt")
			}
			if _, _, err := rig.r.Run(context.Background(), byGit.top, PriorityInteractive, rig.target.env(), "read-tree", "--reset", "-u", rig.target.Checkpoint.TreeSHA); err != nil {
				t.Fatal(err)
			}
			u := rig.rollback(p.State)
			after := rig.all()
			was, is := files(before), files(after)
			if want := files(byGit.all()); !maps.Equal(is, want) {
				t.Errorf("there is\n%v\nand git makes\n%v", is, want)
			}
			if is, want := rig.git("ls-files", "-s"), byGit.git("ls-files", "-s"); is != want {
				t.Errorf("staged is\n%s\nand git stages\n%s", is, want)
			}
			said := map[string]bool{}
			for _, f := range p.Files {
				said[f.Path] = f.Action != protocol.RollbackUnstages
			}
			for _, name := range names {
				if (was[name] != is[name]) != said[name] {
					t.Errorf("%s: %q becomes %q, and the preview has %v", name, was[name], is[name], p.Files)
				}
			}
			if err := rig.undo(u.ID); err != nil {
				t.Fatal(err)
			}
			if now := rig.all(); now != before {
				t.Fatalf("before:\n%s\nrolled back:\n%s\nafter the undo:\n%s", before, after, now)
			}
		})
	}
}

// The edits that are only in the copies are named, newest and older ones, until
// their rollback is undone. What a commit has isn't lost with the copy.
func TestRollbackLossesNamesWhatIsOnlyInTheCopies(t *testing.T) {
	rig := newRollbackRig(t)
	names := func() (out []string) {
		for _, l := range rig.m.RollbackLosses("thr_1") {
			if l.ID == "" || l.Path != rig.top || l.RolledBack == nil || l.ChangedCount != len(l.Changed) {
				t.Errorf("a loss is %+v", l)
			}
			out = append(out, strings.Join(l.Changed, " "))
		}
		return out
	}
	rig.checkpoint()
	rig.write("a.txt", "committed\n")
	rig.git("commit", "-qam", "more")
	rig.rollback("")
	if got := names(); len(got) != 0 {
		t.Fatalf("a commit has it, and lost would be %q", got)
	}
	rig.write("a.txt", "mine\n")
	first := rig.rollback("")
	rig.write("dir/b.txt", "mine\n")
	second := rig.rollback("")
	if got := names(); !slices.Equal(got, []string{"a.txt", "dir/b.txt"}) {
		t.Fatalf("lost would be %q", got)
	}
	if err := rig.undo(second.ID); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("after the undo, lost would be %q", got)
	}
	// One that can't be undone any more is still the only copy.
	rig.write("a.txt", "newer\n")
	if got := names(); rig.offered() || !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("offered %v, lost would be %q", rig.offered(), got)
	}
	folder := rig.m.undoFolders("thr_1")
	if err := os.WriteFile(filepath.Join(folder[len(folder)-1], rollbackRecord), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	losses := rig.m.RollbackLosses("thr_1")
	if n := len(losses); n != 1 || losses[0].ID == "" || losses[0].Unchecked == "" {
		t.Errorf("with a broken record, lost would be %+v, after %v", losses, first.ID)
	}
}
