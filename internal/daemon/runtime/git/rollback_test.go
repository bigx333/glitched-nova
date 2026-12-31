package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		if i == 1 { // Right after a rollback, to another checkpoint.
			was := rig.target
			rig.checkpoint()
			rig.target, was = was, rig.target
		}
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
	rig.m.maxRollbackBytes = 100
	p := rig.preview()
	if p.CopyBytes <= p.CopyLimit || p.CopyLimit != 100 {
		t.Fatalf("the preview says %d of %d", p.CopyBytes, p.CopyLimit)
	}
	before := rig.all()
	params := RollbackParams{RollbackTarget: rig.target, State: p.State}
	if _, err := rig.m.Rollback(context.Background(), params); !errors.Is(err, ErrRollbackTooBig) || rig.all() != before {
		t.Fatalf("without a yes: %v", err)
	}
	params.WithoutUndo = true
	if u, err := rig.m.Rollback(context.Background(), params); err != nil || u != nil || rig.read("a.txt") != "one\n" || rig.offered() {
		t.Fatalf("with a yes: %v, %v", u, err)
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
			u := rig.rollback(p.State)
			after := rig.all()
			was, is := files(before), files(after)
			said := map[string]bool{}
			for _, f := range p.Files {
				said[f.Path] = true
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
