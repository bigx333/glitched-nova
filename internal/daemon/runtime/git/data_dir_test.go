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

// dataDirRepo is a checkout with Nova's data folder in nova/data, which git
// doesn't ignore.
type dataDirRepo struct {
	t    *testing.T
	top  string
	data string
	run  *Runner
}

const secretText = "s3cret"

func newDataDirRepo(t *testing.T) *dataDirRepo {
	t.Helper()
	d := &dataDirRepo{t: t, top: canonicalPath(t.TempDir()), run: NewRunner()}
	d.data = filepath.Join(d.top, "nova", "data")
	d.git("init", "-q", "-b", "main")
	d.git("config", "user.name", "Test")
	d.git("config", "user.email", "test@example.com")
	d.write("a.txt", "one\n")
	d.write("nova/readme.txt", "one\n")
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "first")
	d.write("nova/data/secrets/env", "KEY="+secretText+"\n")
	d.write("nova/data/nova.db", "live\n")
	// The data folder by another name.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(d.data, link); err != nil {
		t.Fatal(err)
	}
	d.run.SetDataDir(link)
	return d
}

func (d *dataDirRepo) git(args ...string) string {
	d.t.Helper()
	out, err := NewRunner().RunText(context.Background(), d.top, PriorityInteractive, nil, args...)
	if err != nil {
		d.t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func (d *dataDirRepo) write(rel, text string) {
	d.t.Helper()
	p := filepath.Join(d.top, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

func (d *dataDirRepo) want(rel, text string) {
	d.t.Helper()
	if got, err := os.ReadFile(filepath.Join(d.top, rel)); err != nil || string(got) != text {
		d.t.Errorf("%s = %q, %v, want %q", rel, got, err, text)
	}
}

func diffPaths(files []protocol.DiffFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out
}

func TestDataDirIsNotInStatusOrDiff(t *testing.T) {
	ctx := context.Background()
	for _, tracked := range []bool{false, true} {
		d := newDataDirRepo(t)
		if tracked { // Somebody committed the folder once.
			d.git("add", "-A")
			d.git("commit", "-q", "-m", "all")
			d.write("nova/data/secrets/env", "KEY=changed "+secretText+"\n")
		}
		if st, err := d.run.Status(ctx, d.top); err != nil || !st.Clean || st.DiffStat.FilesChanged != 0 {
			t.Fatalf("tracked %v: status with changes in the data folder only = %+v, %v", tracked, st, err)
		}
		d.write("a.txt", "two\n")
		d.write("nova/new.txt", "new\n")
		st, err := d.run.Status(ctx, filepath.Join(d.top, "nova"))
		if err != nil || !slices.Equal(st.Modified, []string{"a.txt"}) || !slices.Equal(st.Untracked, []string{"nova/new.txt"}) || st.DiffStat.FilesChanged != 2 {
			t.Errorf("tracked %v: status = %+v, %v", tracked, st, err)
		}
		for filter, want := range map[string][]string{
			"":                      {"a.txt", "nova/new.txt"},
			"nova":                  {"nova/new.txt"},
			"nova/data/secrets/env": nil,
		} {
			diff, err := d.run.DiffUncommitted(ctx, d.top, filter)
			if got := diffPaths(diff.Files); err != nil || !slices.Equal(got, want) {
				t.Errorf("tracked %v: diff of %q = %q, %v, want %q", tracked, filter, got, err, want)
			}
		}
	}
}

func TestDataDirIsNotCommitted(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.write("a.txt", "two\n")
	d.write("nova/new.txt", "new\n")
	if _, err := d.run.Commit(ctx, filepath.Join(d.top, "nova"), "all", nil); err != nil {
		t.Fatal(err)
	}
	if got := d.git("ls-files"); got != "a.txt\nnova/new.txt\nnova/readme.txt" {
		t.Errorf("committed files = %q", got)
	}
	if got := d.git("show", "HEAD:a.txt"); got != "two" {
		t.Errorf("a.txt is committed as %q", got)
	}

	for _, p := range []string{"nova/data/secrets/env", "nova/data", filepath.Join(d.data, "nova.db")} {
		if _, err := d.run.Commit(ctx, d.top, "secrets", []string{p}); !errors.Is(err, ErrDataDir) {
			t.Errorf("commit of %s = %v, want ErrDataDir", p, err)
		}
	}
	d.write("nova/new.txt", "newer\n")
	if _, err := d.run.Commit(ctx, d.top, "folder", []string{"nova"}); err != nil {
		t.Fatal(err)
	}
	if got := d.git("ls-files", "nova/data"); got != "" {
		t.Errorf("a commit of the folder above took %q along", got)
	}

	d.git("add", "nova/data/secrets/env")
	d.write("a.txt", "three\n")
	if _, err := d.run.Commit(ctx, d.top, "staged", nil); !errors.Is(err, ErrDataDir) {
		t.Errorf("commit with a staged secret = %v, want ErrDataDir", err)
	}
	if got := d.git("log", "-1", "--format=%s"); got != "folder" {
		t.Errorf("last commit = %q", got)
	}
}

func TestDataDirIsNotInSnapshots(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	m := NewSnapshotManager(d.run, d.data)
	clean, err := m.Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: d.top})
	if err != nil || !clean.CleanFastPath {
		t.Fatalf("with changes in the data folder only: %+v, %v", clean, err)
	}
	d.write("nova/new.txt", "new\n")
	snap, err := m.Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: d.top})
	if err != nil {
		t.Fatal(err)
	}
	cp := snap.Checkpoint
	env := map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": cp.StorePath}
	out, err := NewRunner().RunText(ctx, d.top, PriorityInteractive, env, "ls-tree", "-r", "--name-only", cp.TreeSHA)
	if err != nil || out != "a.txt\nnova/new.txt\nnova/readme.txt" {
		t.Fatalf("snapshot = %q, %v", out, err)
	}

	// Going back leaves the data folder as it is now.
	d.write("nova/new.txt", "later\n")
	d.write("nova/data/nova.db", "live now\n")
	if err := d.run.RestoreTree(ctx, d.top, env, cp.TreeSHA); err != nil {
		t.Fatal(err)
	}
	d.want("nova/new.txt", "new\n")
	d.want("nova/data/nova.db", "live now\n")
	d.want("nova/data/secrets/env", "KEY="+secretText+"\n")
}

// A snapshot from before the data folder was left out has it.
func TestDataDirInOldSnapshot(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.write("a.txt", "two\n")
	old, err := NewSnapshotManager(NewRunner(), d.data).Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: d.top})
	if err != nil {
		t.Fatal(err)
	}
	cp := old.Checkpoint
	bundle, err := NewSnapshotManager(d.run, d.data).DiffTrees(ctx, d.top, []string{cp.StorePath}, cp.BaseSHA, cp.TreeSHA, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := diffPaths(bundle.Diff.Files); !slices.Equal(got, []string{"a.txt"}) || len(bundle.Manifest) != 1 {
		t.Errorf("diff of the old snapshot = %q, manifest %+v", got, bundle.Manifest)
	}
	for _, filter := range []string{"nova/data/secrets/env", "nova"} {
		bundle, err = NewSnapshotManager(d.run, d.data).DiffTrees(ctx, d.top, []string{cp.StorePath}, cp.BaseSHA, cp.TreeSHA, filter)
		if err != nil || len(bundle.Diff.Files) != 0 {
			t.Errorf("diff of %s = %q, %v", filter, diffPaths(bundle.Diff.Files), err)
		}
	}

	d.write("a.txt", "three\n")
	d.write("nova/data/nova.db", "live now\n")
	env := map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": cp.StorePath}
	if err := d.run.RestoreTree(ctx, d.top, env, cp.TreeSHA); !errors.Is(err, ErrDataDir) {
		t.Errorf("going back to a snapshot with the data folder = %v, want ErrDataDir", err)
	}
	// With the folder in the index, git would delete what the tree hasn't got.
	d.git("add", "-A")
	if err := d.run.RestoreTree(ctx, d.top, nil, "HEAD"); !errors.Is(err, ErrDataDir) {
		t.Errorf("going back with the data folder staged = %v, want ErrDataDir", err)
	}
	d.want("a.txt", "three\n")
	d.want("nova/data/nova.db", "live now\n")
	d.want("nova/data/secrets/env", "KEY="+secretText+"\n")
}

func TestDataDirIsNotReverted(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	const secret = "nova/data/secrets/env"
	full, err := NewRunner().DiffUncommitted(ctx, d.top, secret) // As if the client knew it.
	if err != nil || len(full.Files) != 1 {
		t.Fatalf("%+v, %v", full, err)
	}
	v := NewReverter(d.run, func(context.Context, string, string, []byte, string) error {
		t.Error("a file of the data folder was written")
		return nil
	})
	if _, _, _, err := v.Revert(ctx, d.top, secret, PatchDigest(full.Files[0].Patch), 0); !errors.Is(err, ErrDataDir) {
		t.Errorf("revert = %v, want ErrDataDir", err)
	}
	d.want(secret, "KEY="+secretText+"\n")
}

// Without a data folder in it, a repository gets the commands it always got.
func TestDataDirElsewhereChangesNothing(t *testing.T) {
	top := canonicalPath(t.TempDir())
	r := NewRunner()
	r.SetDataDir(t.TempDir())
	if got := r.WithoutDataDir(top); got != nil {
		t.Errorf("arguments = %q", got)
	}
	if got := strings.Join(r.WithoutDataDir(top, "a"), " "); got != "-- a" {
		t.Errorf("arguments with a path = %q", got)
	}
	r.SetDataDir(filepath.Join(top, "data", "worktrees", "x"))
	if got := r.WithoutDataDir(filepath.Join(top, "data", "worktrees", "x")); got != nil {
		t.Errorf("arguments in the folder itself = %q", got)
	}
}
