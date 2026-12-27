package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

type revertRig struct {
	*folderRig
	v *Reverter
}

func newRevertRig(t *testing.T, base string) *revertRig {
	t.Helper()
	r := &revertRig{folderRig: newFolderRig(t)}
	r.v = NewReverter(r.r, func(_ context.Context, root, rel string, content []byte, expected string) error {
		now, err := readState(root, rel)
		if err != nil {
			return err
		}
		if now.digest() != expected {
			return ErrFileMoved
		}
		return os.WriteFile(filepath.Join(root, rel), content, 0o644)
	})
	r.put("a.txt", base)
	r.git(r.repo, "add", ".")
	r.git(r.repo, "commit", "-q", "-m", "base")
	return r
}

func (r *revertRig) put(name, text string) { r.write("src/repo/"+name, text) }

func (r *revertRig) text(name string) string {
	raw, err := os.ReadFile(filepath.Join(r.repo, name))
	if err != nil {
		return "<none>"
	}
	return string(raw)
}

func (r *revertRig) patch(name string) string {
	r.Helper()
	d, err := r.r.DiffUncommitted(context.Background(), r.repo, "")
	if err != nil {
		r.Fatal(err)
	}
	i := slices.IndexFunc(d.Files, func(f protocol.DiffFile) bool { return f.Path == name })
	if i < 0 {
		return ""
	}
	return d.Files[i].Patch
}

func (r *revertRig) revert(name string, n int) (undo string, staged bool, err error) {
	r.Helper()
	_, undo, staged, err = r.v.Revert(context.Background(), r.repo, name, PatchDigest(r.patch(name)), n)
	return undo, staged, err
}

// One change goes and the rest stays to the byte; Undo puts it back (294).
func TestRevertTakesOneChangeBack(t *testing.T) {
	mid := strings.Repeat("same\n", 12)
	for name, c := range map[string]struct {
		base, now string
		n         int
		want      string
	}{
		"replaced":           {"a\nb\n" + mid + "y\nz\n", "a\nB1\nB2\n" + mid + "Y\nz\n", 0, "a\nb\n" + mid + "Y\nz\n"},
		"the second":         {"a\nb\n" + mid + "y\nz\n", "a\nB1\nB2\n" + mid + "Y\nz\n", 1, "a\nB1\nB2\n" + mid + "y\nz\n"},
		"two in one hunk":    {"a\nb\nc\n", "A\nb\nC\n", 1, "A\nb\nc\n"},
		"added lines":        {"a\nb\n", "a\nnew\nb\n", 0, "a\nb\n"},
		"deleted at the top": {"a\nb\n", "b\n", 0, "a\nb\n"},
		"all of it":          {"a\nb\n", "", 0, "a\nb\n"},
		"no newline before":  {"a\nb", "a\nb\nc\n", 0, "a\nb"},
		"no newline now":     {"a\nb\n", "a\nc", 0, "a\nb\n"},
		"windows line ends":  {"a\r\nb\r\n", "a\r\nB\r\n", 0, "a\r\nb\r\n"},
		"mixed line ends":    {"a\r\nb\nc\n", "a\r\nb\nC\n", 0, "a\r\nb\nc\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRevertRig(t, c.base)
			r.git(r.repo, "config", "core.autocrlf", "false")
			r.put("a.txt", c.now)
			undo, _, err := r.revert("a.txt", c.n)
			if err != nil || r.text("a.txt") != c.want {
				t.Fatalf("%v; the file is %q, want %q", err, r.text("a.txt"), c.want)
			}
			if _, _, err := r.v.Undo(context.Background(), undo); err != nil || r.text("a.txt") != c.now {
				t.Fatalf("undone: %v; the file is %q", err, r.text("a.txt"))
			}
			if _, _, err := r.v.Undo(context.Background(), undo); err == nil {
				t.Error("it can be undone twice")
			}
		})
	}
}

// Lines that git shows without their \r keep it (294).
func TestRevertKeepsLineEndsGitHides(t *testing.T) {
	r := newRevertRig(t, "a\nb\nc\n")
	r.git(r.repo, "config", "core.autocrlf", "true")
	r.put("a.txt", "a\r\nB\r\nc\r\n")
	if _, _, err := r.revert("a.txt", 0); err != nil || r.text("a.txt") != "a\r\nb\r\nc\r\n" {
		t.Fatalf("%v; the file is %q", err, r.text("a.txt"))
	}
}

// A new file goes and a deleted one comes back, with its mode; what is staged
// follows if all of the file's change was (294).
func TestRevertWholeFilesAndTheIndex(t *testing.T) {
	ctx := context.Background()
	r := newRevertRig(t, "a\nb\n")
	staged := func() string { return strings.TrimSpace(r.git(r.repo, "diff", "--cached", "--name-status")) }
	r.put("run.sh", "#!/bin/sh\n")
	_ = os.Chmod(filepath.Join(r.repo, "run.sh"), 0o755)
	r.git(r.repo, "add", ".")
	r.git(r.repo, "commit", "-q", "-m", "script")

	for _, stage := range []bool{false, true} {
		r.put("new.txt", "one\ntwo\n")
		_ = os.Remove(filepath.Join(r.repo, "run.sh"))
		if stage {
			r.git(r.repo, "add", "-A")
		}
		before := staged()
		undoNew, _, err := r.revert("new.txt", 0)
		if err != nil || r.text("new.txt") != "<none>" {
			t.Fatalf("staged %v, a new file: %v, %q", stage, err, r.text("new.txt"))
		}
		undoRun, _, err := r.revert("run.sh", 0)
		if fi, serr := os.Stat(filepath.Join(r.repo, "run.sh")); err != nil || serr != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Fatalf("staged %v, a deleted file: %v, %v", stage, err, serr)
		}
		if got := staged(); got != "" {
			t.Errorf("staged %v: git still has %q", stage, got)
		}
		for _, u := range []string{undoNew, undoRun} {
			if _, _, err := r.v.Undo(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
		if r.text("new.txt") != "one\ntwo\n" || r.text("run.sh") != "<none>" || staged() != before {
			t.Errorf("staged %v, undone: %q, %q, staged %q, was %q", stage, r.text("new.txt"), r.text("run.sh"), staged(), before)
		}
		r.git(r.repo, "reset", "-q")
	}

	// Of a file that is staged in part, the index stays, and that is said.
	r.put("a.txt", "a\nB\n")
	r.git(r.repo, "add", "a.txt")
	r.put("a.txt", "A\nB\n")
	if _, still, err := r.revert("a.txt", 0); err != nil || !still || r.text("a.txt") != "a\nb\n" || staged() != "M\ta.txt" {
		t.Errorf("%v, still staged %v, %q, %q", err, still, r.text("a.txt"), staged())
	}
}

// Nothing is changed in a file that isn't as the diff showed it, nor through a
// link, nor in one that git keeps in another form (294).
func TestRevertRefuses(t *testing.T) {
	ctx := context.Background()
	r := newRevertRig(t, "a\nb\n")
	r.put("a.txt", "a\nB\n")
	seen := PatchDigest(r.patch("a.txt"))
	r.put("a.txt", "a\nB\nmore\n")
	if _, _, _, err := r.v.Revert(ctx, r.repo, "a.txt", seen, 0); !errors.Is(err, ErrFileMoved) || r.text("a.txt") != "a\nB\nmore\n" {
		t.Errorf("a file that was written since: %v", err)
	}
	if _, _, err := r.revert("a.txt", 5); !errors.Is(err, ErrFileMoved) {
		t.Errorf("a change that isn't there: %v", err)
	}
	undo, _, err := r.revert("a.txt", 0)
	if err != nil {
		t.Fatal(err)
	}
	r.put("a.txt", "mine\n")
	if _, _, err := r.v.Undo(ctx, undo); !errors.Is(err, ErrFileMoved) || r.text("a.txt") != "mine\n" {
		t.Errorf("undo in a file that was written since: %v", err)
	}
	for _, name := range []string{"../home/x", "/etc/hosts", ".git/config/../../../x"} {
		if _, _, _, err := r.v.Revert(ctx, r.repo, name, seen, 0); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	r.put(".gitattributes", "*.txt filter=lfs\n")
	if _, _, err := r.revert("a.txt", 0); err == nil || !strings.Contains(err.Error(), "another form") {
		t.Errorf("a filtered file: %v", err)
	}
	_ = os.Remove(filepath.Join(r.repo, ".gitattributes"))
	r.write("home/target", "a\nB\n")
	_ = os.Remove(filepath.Join(r.repo, "a.txt"))
	if err := os.Symlink(r.at("home/target"), filepath.Join(r.repo, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.revert("a.txt", 0); err == nil || !strings.Contains(err.Error(), "link") {
		t.Errorf("a link: %v", err)
	}
}
