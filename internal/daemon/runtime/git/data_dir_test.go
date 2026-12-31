package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/gittest"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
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

// goBack rolls the checkout top back.
func (d *dataDirRepo) goBack(top string, cp protocol.Checkpoint) error {
	target := RollbackTarget{ThreadID: "t", Dir: top, Checkpoint: cp}
	_, err := NewSnapshotManager(d.run, d.data).Rollback(context.Background(), RollbackParams{RollbackTarget: target})
	return err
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

func TestCommitWithIgnoredDataDir(t *testing.T) {
	for _, how := range []string{"git.commitFiles", "git.commit", "Nova"} {
		t.Run(how, func(t *testing.T) {
			d := newDataDirRepo(t)
			d.write(".gitignore", "/nova/data/\n*.log\n")
			d.write("other.log", "ignored\n")
			d.write("a.txt", "two\n")
			d.write("nova/[new].txt", "new\n")
			ctx := t.Context()
			var err error
			switch how {
			case "git.commitFiles":
				err = commitFiles(t, d.run, d.top, []string{".gitignore", "a.txt", "nova/[new].txt"}, nil)
			case "git.commit":
				_, err = d.run.CommitWith(Asked(ctx), d.top, "all", CommitOptions{})
			case "Nova":
				_, err = d.run.Commit(ctx, filepath.Join(d.top, "nova"), "all", nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := committed(t, d.top); got != "A .gitignore,M a.txt,A nova/[new].txt" {
				t.Errorf("committed %q", got)
			}
			if got := d.git("ls-files", "nova/data", "other.log"); got != "" {
				t.Errorf("ignored files in the index: %q", got)
			}
		})
	}
}

func TestCommitLeavesTrackedDataDirAlone(t *testing.T) {
	for _, ignored := range []bool{false, true} {
		d := newDataDirRepo(t)
		d.git("add", "nova/data/nova.db")
		if ignored {
			d.write(".gitignore", "/nova/data/\n")
			d.git("add", ".gitignore")
		}
		d.commit()
		d.write("nova/data/nova.db", "changed\n")
		removeIn(t, d.top, "nova/readme.txt")
		if _, err := d.run.Commit(t.Context(), d.top, "folder", []string{"nova"}); err != nil {
			t.Fatal(err)
		}
		if got := committed(t, d.top); got != "D nova/readme.txt" {
			t.Errorf("committed %q", got)
		}
		if got := d.git("show", ":nova/data/nova.db"); got != "live" {
			t.Errorf("database in the index = %q", got)
		}
		if st, err := d.run.Status(t.Context(), d.top); err != nil || !st.Clean {
			t.Errorf("status = %+v, %v", st, err)
		}
	}
}

func TestCommitKeepsTheIndexOnStagingFailure(t *testing.T) {
	gittest.NoIdentity(t)
	d := newDataDirRepo(t)
	d.write("nova/readme.txt", "already staged\n")
	d.git("add", "nova/readme.txt")
	d.write("nova/new.txt", "new\n")
	d.write("a.txt", "changed\n")
	d.write(".git/info/attributes", "a.txt filter=fail\n")
	d.git("config", "filter.fail.clean", "false")
	d.git("config", "filter.fail.required", "true")
	head, index := d.git("rev-parse", "HEAD"), d.git("ls-files", "-s")
	ctx := Asked(t.Context())
	if _, err := d.run.Commit(ctx, d.top, "all", nil); err == nil || !strings.Contains(err.Error(), "add -u") {
		t.Fatalf("staging the tracked file: %v", err)
	}
	if got := d.git("ls-files", "-s"); got != index {
		t.Errorf("index after failed staging = %q, want %q", got, index)
	}

	// Once staging succeeds, a signing failure leaves both changes staged.
	d.write(".git/info/attributes", "")
	if _, err := d.run.CommitWith(ctx, d.top, "signed", CommitOptions{Sign: true}); err == nil || !strings.Contains(err.Error(), "no key to sign with") {
		t.Fatalf("signing without a key: %v", err)
	}
	if got := d.git("diff", "--cached", "--name-only"); got != "a.txt\nnova/new.txt\nnova/readme.txt" {
		t.Errorf("staged after failed signing = %q", got)
	}
	if got := d.git("rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved to %s", got)
	}
}

func TestCommitIncludesMovedSubmodule(t *testing.T) {
	_, sub := commitRepo(t, "file")
	d := newDataDirRepo(t)
	d.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "mod")
	d.commit()
	d.git("config", "submodule.mod.ignore", "all")
	mod := filepath.Join(d.top, "mod")
	gitIn(t, mod, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "next")
	want := gitIn(t, mod, "rev-parse", "HEAD")
	d.write("a.txt", "already staged\n")
	d.git("add", "a.txt")
	if _, err := d.run.Commit(t.Context(), d.top, "all", nil); err != nil {
		t.Fatal(err)
	}
	if got := d.git("rev-parse", "HEAD:mod"); got != want {
		t.Errorf("committed submodule = %s, want %s", got, want)
	}
}

func TestCommitAfterRemovingAllTrackedFiles(t *testing.T) {
	d := newDataDirRepo(t)
	d.git("rm", "-q", "a.txt", "nova/readme.txt")
	if _, err := d.run.Commit(t.Context(), d.top, "remove both", nil); err != nil {
		t.Fatal(err)
	}
	if got := d.git("ls-tree", "-r", "--name-only", "HEAD"); got != "" {
		t.Errorf("committed files = %q", got)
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
	if err := d.goBack(d.top, cp); err != nil {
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
	if err := d.goBack(d.top, cp); !errors.Is(err, ErrDataDir) {
		t.Errorf("going back to a snapshot with the data folder = %v, want ErrDataDir", err)
	}
	// With the folder in the index, git would delete what the tree hasn't got.
	d.git("add", "-A")
	if err := d.goBack(d.top, protocol.Checkpoint{TreeSHA: "HEAD"}); !errors.Is(err, ErrDataDir) {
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
	if _, err := r.RunText(context.Background(), top, PriorityInteractive, nil, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	r.SetDataDir(t.TempDir())
	if got, err := r.WithoutDataDir(context.Background(), top); got != nil || err != nil {
		t.Errorf("arguments = %q, %v", got, err)
	}
	if got, err := r.WithoutDataDir(context.Background(), top, "a"); strings.Join(got, " ") != "-- a" || err != nil {
		t.Errorf("arguments with a path = %q, %v", got, err)
	}
	inner := filepath.Join(top, "data", "worktrees", "x")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunText(context.Background(), inner, PriorityInteractive, nil, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	r.SetDataDir(filepath.Join(top, "data"))
	// A .git that leads nowhere is no reason to stop.
	if err := os.WriteFile(filepath.Join(top, "data", "worktrees", ".git"), []byte("gitdir: /gone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.SetDataDir(filepath.Join(top, "data", "worktrees", "y"))
	if got, err := r.WithoutDataDir(context.Background(), inner); got != nil || err != nil {
		t.Errorf("arguments beside a broken checkout = %q, %v", got, err)
	}
	r.SetDataDir(filepath.Join(top, "data"))
	if got, err := r.WithoutDataDir(context.Background(), inner); got != nil || err != nil {
		t.Errorf("arguments in a folder inside = %q, %v", got, err)
	}
}

func (d *dataDirRepo) wantRefused(what string, err error) {
	d.t.Helper()
	if !errors.Is(err, ErrDataDir) {
		d.t.Errorf("%s = %v, want ErrDataDir", what, err)
	}
	d.want("nova/data/nova.db", "live\n")
	d.want("nova/data/secrets/env", "KEY="+secretText+"\n")
}

// Below the root of a commit, the data folder has another path.
func TestDataDirByAnotherRevision(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.git("add", "-A")
	// A folder with a name that git can take for a request for a commit.
	index := map[string]string{"GIT_INDEX_FILE": filepath.Join(d.top, ".git", "index")}
	if _, err := NewRunner().RunText(ctx, d.top, PriorityInteractive, index, "update-index", "--add", "--cacheinfo", "100644,"+d.git("rev-parse", "HEAD:a.txt")+",odd^{commit}/secret"); err != nil {
		t.Fatal(err)
	}
	const odd = "HEAD:odd"
	d.git("commit", "-q", "-m", "all")
	snapshot := d.git("rev-parse", "HEAD~1^{tree}")
	check, err := d.run.ClientRevs(ctx, d.top, []string{snapshot}, map[string]string{"clean": "HEAD~1", "odd": "HEAD:nova"})
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{"HEAD:nova", "HEAD:nova/data", d.git("rev-parse", "HEAD:nova"), "HEAD:nova/data/nova.db", "HEAD^{tree}", "odd", odd} {
		_, err := check(rev)
		d.wantRefused(rev, err)
	}
	for rev, want := range map[string]string{"HEAD": d.git("rev-parse", "HEAD"), snapshot: snapshot, EmptyTreeSHA: EmptyTreeSHA, "clean": d.git("rev-parse", "HEAD~1")} {
		if got, err := check(rev); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", rev, got, err, want)
		}
	}

	// Another worktree has the same commits, but not the folder.
	other := filepath.Join(t.TempDir(), "other")
	d.git("worktree", "add", "-q", "-b", "other", other)
	bundle, err := NewSnapshotManager(d.run, d.data).DiffTrees(ctx, other, nil, "HEAD~1", "HEAD", "")
	if got := diffPaths(bundle.Diff.Files); err != nil || !slices.Equal(got, []string{"odd^{commit}/secret"}) {
		t.Errorf("diff in another worktree = %q, %v", diffPaths(bundle.Diff.Files), err)
	}
}

// Snapshots from before the data folder was left out aren't used any more, as a
// thread can have moved to another checkout since. Others don't lose theirs.
func TestDataDirSnapshotUsable(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.write("a.txt", "two\n")
	trees := map[string]string{}
	capture := func(r *Runner) string {
		t.Helper()
		snap, err := NewSnapshotManager(r, d.data).Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: d.top})
		if err != nil || snap.Checkpoint.StorePath == "" {
			t.Fatalf("%+v, %v", snap, err)
		}
		trees[snap.Checkpoint.StorePath] = snap.Checkpoint.TreeSHA
		return snap.Checkpoint.StorePath
	}
	old, now := capture(NewRunner()), capture(d.run)
	usable := func(store string) bool { return d.run.SnapshotUsable(ctx, d.top, store, trees[store]) }
	if usable(old) || !usable(now) || !usable("") {
		t.Error("only the old snapshot is one that may have the data folder")
	}
	paths := []string{"a.txt", "nova/data/nova.db"}
	if got := d.run.ChangedPaths(ctx, d.top, old, paths); got != nil {
		t.Errorf("files of the old one = %q", got)
	}
	if got := d.run.ChangedPaths(ctx, d.top, now, paths); !slices.Equal(got, paths[:1]) {
		t.Errorf("files of the new one = %q", got)
	}
	// The folder can have been in a checkout before.
	d.run.SetDataDir(t.TempDir())
	if !usable(old) || !slices.Equal(d.run.ChangedPaths(ctx, d.top, old, paths), paths) {
		t.Error("with the data folder outside all checkouts, an old snapshot is refused")
	}
	if !nameDataDir([]string{"a", "nova/data/secrets/thr_1/KEY"}) || nameDataDir([]string{"deploy/secrets/env", "thr_1/KEY"}) {
		t.Error("a thread's secrets aren't told from other files")
	}
	d.write("nova/data/remote-token", secretText)
	paths = append(paths, "nova/data/remote-token")
	if old = capture(NewRunner()); usable(old) || d.run.ChangedPaths(ctx, d.top, old, paths) != nil {
		t.Error("an old snapshot with a data folder is used")
	}
}

func TestDataDirIgnoresPathspecSettings(t *testing.T) {
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")
	d := newDataDirRepo(t)
	d.write("a.txt", "two\n")
	for filter, want := range map[string][]string{"": {"a.txt"}, "nova/data/secrets/env": nil} {
		diff, err := d.run.DiffUncommitted(context.Background(), d.top, filter)
		if got := diffPaths(diff.Files); err != nil || !slices.Equal(got, want) {
			t.Errorf("diff of %q = %q, %v, want %q", filter, got, err, want)
		}
	}
}

// A file where a folder above the data folder is would replace all of it.
func TestDataDirUnderAFile(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	blob := d.git("rev-parse", "HEAD:a.txt")
	index := map[string]string{"GIT_INDEX_FILE": filepath.Join(t.TempDir(), "index")}
	if _, err := NewRunner().RunText(ctx, d.top, PriorityInteractive, index, "update-index", "--add", "--cacheinfo", "100644,"+blob+",nova"); err != nil {
		t.Fatal(err)
	}
	tree, err := NewRunner().RunText(ctx, d.top, PriorityInteractive, index, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	d.wantRefused("going back", d.goBack(d.top, protocol.Checkpoint{TreeSHA: tree}))
	d.git("branch", "file", d.git("commit-tree", "-m", "file", "-p", "HEAD", tree))
	d.wantRefused("switching", d.run.Checkout(ctx, d.top, "file", false))
}

func TestDataDirIsNotCheckedOut(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "all")
	d.git("branch", "with")
	d.git("branch", "same")
	d.git("rm", "-r", "-q", "--cached", "nova/data")
	d.write(".gitignore", "/nova/data\n") // git overwrites ignored files.
	d.git("add", ".gitignore")
	d.git("commit", "-q", "-m", "without")
	d.wantRefused("switching to files of the folder", d.run.Checkout(ctx, d.top, "with", false))
	d.wantRefused("switching to a commit", d.run.Checkout(ctx, d.top, "HEAD~1", false))

	d.git("update-ref", "refs/remotes/origin/far", "with")
	d.git("config", "remote.origin.url", d.top)
	d.git("config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	d.wantRefused("switching to a branch of the remote", d.run.Checkout(ctx, d.top, "far", false))
	d.git("update-ref", "-d", "refs/remotes/origin/far")
	d.git("update-ref", "refs/elsewhere/far", "with")
	d.git("config", "remote.origin.fetch", "+refs/heads/*:refs/elsewhere/*")
	if err := d.run.Checkout(ctx, d.top, "far", false); err == nil {
		t.Error("switched to a branch that wasn't looked at")
	}
	d.want("nova/data/nova.db", "live\n")
	d.git("config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	d.git("update-ref", "refs/remotes/origin/fine", "main")
	for _, branch := range []string{"fine", "main"} {
		if err := d.run.Checkout(ctx, d.top, branch, false); err != nil || d.git("symbolic-ref", "--short", "HEAD") != branch {
			t.Errorf("switching to %s: %v", branch, err)
		}
	}

	// Between two commits with the same files in it, git leaves them alone.
	d.git("symbolic-ref", "HEAD", "refs/heads/with")
	d.git("reset", "-q", "--mixed")
	if err := d.run.Checkout(ctx, d.top, "same", false); err != nil {
		t.Error(err)
	}
	d.wantRefused("switching away from files of the folder", d.run.Checkout(ctx, d.top, "main", false))
}

func TestDataDirIsNotPushed(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	remote := t.TempDir()
	d.git("init", "-q", "--bare", remote)
	d.git("remote", "add", "origin", remote)
	if err := d.run.Push(ctx, d.top, "", "", true); err != nil {
		t.Fatal(err)
	}
	if got := d.git("rev-parse", "--abbrev-ref", "main@{upstream}"); got != "origin/main" {
		t.Errorf("upstream = %q", got)
	}
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "all")
	d.git("rm", "-r", "-q", "--cached", "nova/data")
	d.git("commit", "-q", "-m", "without again")
	other := filepath.Join(t.TempDir(), "other")
	d.git("worktree", "add", "-q", "-b", "other", other)
	d.wantRefused("push", d.run.Push(ctx, d.top, "", "", false))
	d.wantRefused("push of a branch", d.run.Push(ctx, d.top, "origin", "main", true))
	d.wantRefused("push from another worktree", d.run.Push(ctx, other, "origin", "other", false))
	d.git("checkout", "-q", "-b", "fine", "origin/main")
	d.git("config", "push.default", "matching")
	if err := d.run.Push(ctx, d.top, "", "", false); err != nil { // Only the branch that is checked out.
		t.Error(err)
	}
	if got := d.git("ls-remote", "origin"); got != d.git("rev-parse", "fine")+"\trefs/heads/fine\n"+d.git("rev-parse", "fine")+"\trefs/heads/main" {
		t.Errorf("sent %q", got)
	}
	d.git("config", "push.default", "simple")
	d.wantRefused("forced push of all branches", d.run.Push(ctx, d.top, "", "+:", false))
	if err := d.run.Push(ctx, d.top, "", "fine", false); err != nil {
		t.Error(err)
	}
	// What the user pushed is no reason to refuse the next commit.
	d.git("push", "-q", "origin", "main")
	d.git("checkout", "-q", "main")
	d.git("commit", "-q", "--allow-empty", "-m", "more")
	if err := d.run.Push(ctx, d.top, "", "main", false); err != nil {
		t.Error(err)
	}
	d.git("update-ref", "-d", "refs/remotes/origin/main") // The remote is asked.
	if err := d.run.Push(ctx, d.top, "", "main", false); err != nil {
		t.Error(err)
	}
	d.git("update-ref", "refs/remotes/origin/main", "main")
	d.wantRefused("push to a place that isn't set up", d.run.Push(ctx, d.top, remote, "main", false))
	d.wantRefused("push of a tree", d.run.Push(ctx, d.top, "", "HEAD~1^{tree}:refs/tags/tree", false))
	d.git("tag", "tree", "HEAD^{tree}")
	d.wantRefused("push of all, with a tree", d.run.Push(ctx, d.top, "", ":", false))
	second := t.TempDir()
	d.git("init", "-q", "--bare", second)
	d.git("config", "remote.origin.pushurl", second)
	d.wantRefused("push to a place that hasn't got it", d.run.Push(ctx, d.top, "", "main", false))
}

// newPushRepo returns a repository whose branch main never had the data folder,
// and the ID of a commit with it that no branch has.
func newPushRepo(t *testing.T) (d *dataDirRepo, clean, secret string) {
	t.Helper()
	d = newDataDirRepo(t)
	remote := t.TempDir()
	d.git("init", "-q", "--bare", remote)
	d.git("remote", "add", "origin", remote)
	clean = d.git("rev-parse", "HEAD")
	d.git("add", "-A")
	secret = d.git("commit-tree", "-p", clean, "-m", "all", d.git("write-tree"))
	d.git("reset", "-q")
	return d, clean, secret
}

// A replacement or a graft can show another parent than the one that git sends.
// The stored one is what is checked and pushed.
func TestDataDirIsNotPushedWithOtherParents(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"replacement", "graft"} {
		t.Run(how, func(t *testing.T) {
			d, clean, secret := newPushRepo(t)
			tip := func(parent, shown string) {
				d.git("update-ref", "HEAD", d.git("commit-tree", "-p", parent, "-m", "tip on "+parent, clean+"^{tree}"))
				if how == "graft" {
					d.write(".git/info/grafts", d.git("rev-parse", "HEAD")+" "+shown+"\n")
				} else {
					d.git("replace", "--graft", "HEAD", shown)
				}
			}
			tip(secret, clean)
			d.wantRefused("push of the parent", d.run.Push(ctx, d.top, "", "HEAD~1:refs/heads/out", false))
			d.wantRefused("push of the branch", d.run.Push(ctx, d.top, "", "main", false))
			tip(clean, secret)
			// The tag is on the branch only as git shows it.
			d.git("tag", "-a", "-m", "x", "v1", secret)
			d.git("config", "push.followTags", "true")
			if err := d.run.Push(ctx, d.top, "", "HEAD~1:refs/heads/out", false); err != nil {
				t.Error(err)
			}
			if got := d.git("ls-remote", "origin"); got != clean+"\trefs/heads/out" {
				t.Errorf("sent %q, want only %s", got, clean)
			}
			// Nor is the parent sent that only git shows.
			if err := d.run.Push(ctx, d.top, "", "main", false); err != nil {
				t.Error(err)
			}
			remote := d.git("remote", "get-url", "origin")
			if _, _, err := d.run.Run(ctx, remote, PriorityInteractive, nil, "cat-file", "-e", secret); err == nil {
				t.Error("the remote got the commit with the data folder")
			}
		})
	}
}

// Whatever names and settings there are, git gets one commit for one branch.
func TestDataDirIsNotPushedByAnotherName(t *testing.T) {
	ctx := context.Background()
	d, clean, secret := newPushRepo(t)
	push := func(ref string, setUpstream bool) {
		t.Helper()
		if err := d.run.Push(ctx, d.top, "", ref, setUpstream); err != nil {
			t.Errorf("push of %q: %v", ref, err)
		}
	}
	d.git("update-ref", "refs/heads/HEAD", secret)
	d.git("tag", "main", secret)
	d.git("config", "remote.origin.push", secret+":refs/heads/out")
	d.git("config", "branch.autoSetupRebase", "always")
	d.git("config", "--unset", "remote.origin.fetch")
	push("", true)
	if got := d.git("config", "branch.main.rebase"); got != "true" {
		t.Errorf("branch.main.rebase = %q", got)
	}
	d.git("config", "--remove-section", "branch.main")
	d.git("config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	push("", false)
	push("main", false)
	push("HEAD", true)
	push(clean+":refs/heads/fine", true)
	if got := d.git("ls-remote", "origin"); got != clean+"\trefs/heads/fine\n"+clean+"\trefs/heads/main" {
		t.Errorf("sent %q", got)
	}
	if got := d.git("rev-parse", "--abbrev-ref", "main@{upstream}"); got != "origin/main" {
		t.Errorf("upstream = %q", got)
	}
	for _, ref := range []string{
		"main:refs/heads/out", // The tag, as for git rev-parse.
		"+main", "+main:refs/heads/out", ":", "+:", ":refs/heads/fine", "refs/heads/*:refs/heads/*",
		"main:out", "main:refs/tags/out", "HEAD:nova:refs/heads/out", ":nova:refs/heads/out",
		"main:refs/heads/a:refs/heads/out", "no-such-branch", "HEAD^{tree}:refs/heads/out",
	} {
		d.wantRefused("push of "+ref, d.run.Push(ctx, d.top, "", ref, false))
	}
	d.git("update-ref", "refs/heads/"+clean, secret)
	d.wantRefused("push of a commit whose ID is a branch", d.run.Push(ctx, d.top, "", "main", false))
	d.git("update-ref", "-d", "refs/heads/"+clean)
	d.git("update-ref", "--no-deref", "HEAD", clean)
	d.wantRefused("push without a branch", d.run.Push(ctx, d.top, "", "", false))
	if got := d.git("ls-remote", "origin"); got != clean+"\trefs/heads/fine\n"+clean+"\trefs/heads/main" {
		t.Errorf("then sent %q", got)
	}
}

// Where the remote has the commits, Git LFS could still send the files.
func TestDataDirIsNotPushedByLFS(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	remote := t.TempDir()
	d.git("init", "-q", "--bare", remote)
	d.git("remote", "add", "origin", remote)
	commit := func(text string) {
		d.write("nova/data/secrets/env", text)
		d.git("add", "-f", "nova/data/secrets/env")
		d.git("commit", "-q", "-m", "data")
		d.git("rm", "-q", "--cached", "nova/data/secrets/env")
		d.git("commit", "-q", "-m", "without again")
		d.git("push", "-q", "origin", "main")
		d.git("commit", "-q", "--allow-empty", "-m", "more")
		d.write("nova/data/secrets/env", "KEY="+secretText+"\n")
	}
	commit("KEY=" + secretText + "\n")
	if err := d.run.Push(ctx, d.top, "", "main", false); err != nil {
		t.Errorf("without Git LFS: %v", err)
	}
	commit("version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("a", 64) + "\nsize 11\n")
	d.wantRefused("push", d.run.Push(Asked(ctx), d.top, "", "main", false))
	d.wantRefused("push of all branches", d.run.Push(Asked(ctx), d.top, "", ":", false))
	d.wantRefused("before PushLFS", d.run.RefusePush(ctx, d.top, "origin", "HEAD"))
}

// The data folder is found wherever it is in the history.
func TestDataDirIsNotPushedFromOddHistory(t *testing.T) {
	const file = "nova/data/secrets/env"
	for _, c := range []struct {
		name string
		// make adds commits to main. put puts the file into the index.
		make func(d *dataDirRepo, put func(path string))
		// shown is for a file that only the history that git shows has.
		shown bool
	}{
		{name: "its parent becomes the top level", make: func(d *dataDirRepo, put func(string)) {
			put(file)
			d.commit()
			d.git("update-ref", "HEAD", d.git("commit-tree", "-p", "HEAD", "-m", "moved", "HEAD:nova"))
			d.drop()
			d.commit()
		}},
		{name: "only in a merge", make: func(d *dataDirRepo, put func(string)) {
			side := d.git("commit-tree", "-p", "HEAD", "-m", "side", "HEAD^{tree}")
			put(file)
			d.git("update-ref", "HEAD", d.git("commit-tree", "-p", "HEAD", "-p", side, "-m", "merge", d.git("write-tree")))
			d.drop()
			d.commit()
		}},
		{name: "in a branch merged without it", make: func(d *dataDirRepo, put func(string)) {
			put(file)
			side := d.git("commit-tree", "-p", "HEAD", "-m", "side", d.git("write-tree"))
			d.drop()
			d.git("update-ref", "HEAD", d.git("commit-tree", "-p", "HEAD", "-p", side, "-m", "merge", "HEAD^{tree}"))
		}},
		{name: "renamed", make: func(d *dataDirRepo, put func(string)) {
			put("old/secrets/env")
			d.commit()
			d.git("rm", "-r", "-q", "--cached", "old")
			put(file)
			d.commit()
			d.drop()
			d.commit()
		}},
		{name: "copied", make: func(d *dataDirRepo, put func(string)) {
			put("old/secrets/env")
			d.commit()
			put(file)
			d.commit()
			d.drop()
			d.commit()
		}},
		{name: "hidden by a replacement", make: func(d *dataDirRepo, put func(string)) {
			put(file)
			d.commit()
			d.drop()
			d.commit()
			d.git("replace", "HEAD~1", "HEAD~2")
		}},
		{name: "hidden by a graft", make: func(d *dataDirRepo, put func(string)) {
			put(file)
			d.commit()
			d.drop()
			d.commit()
			d.write(".git/info/grafts", d.git("rev-parse", "HEAD")+"\n")
		}},
		{name: "shown by a replacement", shown: true, make: func(d *dataDirRepo, put func(string)) {
			d.commit()
			put(file)
			other := d.git("commit-tree", "-p", "HEAD~1", "-m", "other", d.git("write-tree"))
			d.drop()
			d.commit()
			d.git("replace", "HEAD~1", other)
		}},
	} {
		for _, lfs := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, lfs %v", c.name, lfs), func(t *testing.T) {
				ctx := context.Background()
				d := newDataDirRepo(t)
				remote := t.TempDir()
				d.git("init", "-q", "--bare", remote)
				d.git("remote", "add", "origin", remote)
				text := "KEY=" + secretText + "\n"
				if lfs {
					text = "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("a", 64) + "\nsize 11\n"
				}
				d.write("text", text)
				blob := d.git("hash-object", "-w", "text")
				c.make(d, func(path string) { d.git("update-index", "--add", "--cacheinfo", "100644,"+blob+","+path) })

				if !c.shown {
					d.wantRefused("push to a remote without it", d.run.RefusePush(ctx, d.top, "origin", "main"))
				}
				// With a graft, git can't push all by itself.
				if _, _, err := NewRunner().Run(ctx, d.top, PriorityInteractive, storedHistory, "push", "-q", "origin", "main"); err != nil {
					t.Fatal(err)
				}
				if err := d.run.RefusePush(ctx, d.top, "origin", "main"); lfs {
					d.wantRefused("push to a remote that has it", err)
				} else if err != nil {
					t.Errorf("push to a remote that has it: %v", err)
				}
			})
		}
	}
}

func (d *dataDirRepo) commit() {
	d.t.Helper()
	d.git("commit", "-q", "--allow-empty", "-m", "next")
}

// drop takes the data folder out of the index.
func (d *dataDirRepo) drop() {
	d.t.Helper()
	d.git("rm", "-r", "-f", "-q", "--cached", "nova/data")
}

// Git LFS itself, which has the files in a folder of the remote.
func TestDataDirIsNotSentToLFS(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("needs git-lfs")
	}
	for name, push := range map[string]func(ctx context.Context, d *dataDirRepo) error{
		"by the user's hook": func(ctx context.Context, d *dataDirRepo) error {
			return d.run.Push(Asked(ctx), d.top, "origin", "main", false)
		},
		"by the user's hook, to a new branch": func(ctx context.Context, d *dataDirRepo) error {
			d.git("checkout", "-q", "-b", "new")
			return d.run.Push(Asked(ctx), d.top, "origin", "new", true)
		},
		"by Nova": func(ctx context.Context, d *dataDirRepo) error {
			if err := d.run.RefusePush(ctx, d.top, "origin", "HEAD"); err != nil {
				return err
			}
			return d.run.PushLFS(ctx, d.top, "HEAD")
		},
	} {
		for _, fetched := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, fetched %v", name, fetched), func(t *testing.T) {
				isolateGitConfig(t)
				ctx := context.Background()
				d := newDataDirRepo(t)
				remote := canonicalPath(t.TempDir())
				d.git("init", "-q", "--bare", remote)
				d.git("remote", "add", "origin", "file://"+remote)
				install := exec.Command("git", "lfs", "install", "--local") // The guard would keep the hook out.
				install.Dir = d.top
				if out, err := install.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				d.write(".gitattributes", "nova/data/** filter=lfs\n")
				d.git("add", "-A")
				d.git("commit", "-q", "-m", "data")
				d.git("rm", "-r", "-q", "--cached", "nova/data")
				d.git("commit", "-q", "-m", "without again")
				d.git("push", "-q", "origin", "main") // Without hooks, so only the commits.
				d.git("commit", "-q", "--allow-empty", "-m", "more")
				if !fetched {
					d.git("update-ref", "-d", "refs/remotes/origin/main")
				}
				stored := func() (files []string) {
					_ = filepath.WalkDir(filepath.Join(remote, "lfs"), func(p string, e os.DirEntry, err error) error {
						if err == nil && e.Type().IsRegular() {
							files = append(files, p)
						}
						return nil
					})
					return files
				}
				if got := stored(); len(got) > 0 {
					t.Fatalf("sent before: %q", got)
				}
				err := push(ctx, d)
				for _, p := range stored() {
					raw, _ := os.ReadFile(p)
					t.Errorf("sent %q", raw)
				}
				d.wantRefused("push", err)
			})
		}
	}
}

func TestDataDirInFolderWithSpace(t *testing.T) {
	ctx := context.Background()
	top := filepath.Join(canonicalPath(t.TempDir()), "repo ")
	d := &dataDirRepo{t: t, top: top, data: filepath.Join(top, "data"), run: NewRunner()}
	d.write("data/env", secretText)
	d.write("new.txt", "new\n")
	d.git("init", "-q")
	d.run.SetDataDir(d.data)
	st, err := d.run.Status(ctx, top)
	if err != nil || !slices.Equal(st.Untracked, []string{"new.txt"}) {
		t.Errorf("status = %+v, %v", st, err)
	}
	if ident, err := d.run.CheckoutIdentity(ctx, top); err != nil || ident.Path != top {
		t.Errorf("folder = %q, %v", ident.Path, err)
	}
	if _, err := d.run.WithoutDataDir(ctx, filepath.Join(top, "gone")); err == nil {
		t.Error("a folder that can't be looked at is taken for one without the data folder")
	}
}

func TestDataDirInSubmodule(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "all")
	outer := &dataDirRepo{t: t, top: canonicalPath(t.TempDir()), run: d.run}
	outer.git("init", "-q")
	outer.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", d.top, "sub")
	outer.git("-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "sub")
	outer.git("config", "diff.submodule", "diff")
	outer.write("sub/nova/data/secrets/env", "KEY=changed "+secretText+"\n")
	d.run.SetDataDir(filepath.Join(outer.top, "sub", "nova", "data"))
	outer.git("config", "submodule.recurse", "true")
	if args, err := d.run.checkoutArgs(ctx, outer.top, "HEAD"); err != nil || !slices.Contains(args, "submodule.recurse=false") {
		t.Errorf("switching = git %q, %v", args, err)
	}
	outer.git("config", "push.recurseSubmodules", "only")
	_, err := d.run.pushSubmodules(Asked(ctx), outer.top)
	d.wantRefused("push of submodules only", err)
	outer.git("config", "--unset", "push.recurseSubmodules")
	if args, err := d.run.pushSubmodules(Asked(ctx), outer.top); err != nil || !slices.Contains(args, "push.recurseSubmodules=check") {
		t.Errorf("push = git %q, %v", args, err)
	}
	diff, err := d.run.DiffUncommitted(ctx, outer.top, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range diff.Files {
		if strings.Contains(f.Patch, secretText) {
			t.Errorf("the diff has the submodule's %s: %s", f.Path, f.Patch)
		}
	}
}

func TestDataDirOfHeadIsNotInSnapshots(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "all")
	snap, err := NewSnapshotManager(d.run, d.data).Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: d.top})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": snap.Checkpoint.StorePath}
	out, err := NewRunner().RunText(ctx, d.top, PriorityInteractive, env, "ls-tree", "-r", "--name-only", snap.Checkpoint.TreeSHA)
	if err != nil || out != "a.txt\nnova/readme.txt" || snap.Checkpoint.Stats.FilesChanged != 0 {
		t.Errorf("snapshot = %q, %+v, %v", out, snap.Checkpoint.Stats, err)
	}
	if got := d.git("ls-files", "nova/data"); got == "" {
		t.Error("the snapshot changed the user's index")
	}
}

// What was checked is what is committed: nobody else stages in between.
func TestDataDirIndexIsLocked(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.write("a.txt", "two\n")
	err := d.run.withIndex(ctx, d.top, func(env map[string]string) error {
		if _, _, err := NewRunner().Run(ctx, d.top, PriorityInteractive, nil, "add", "nova/data/secrets/env"); err == nil {
			t.Error("a file was staged meanwhile")
		}
		_, _, err := d.run.Run(ctx, d.top, PriorityInteractive, env, "add", "a.txt")
		return err
	})
	if got := d.git("diff", "--cached", "--name-only"); err != nil || got != "a.txt" {
		t.Errorf("staged = %q, %v", got, err)
	}
	lock := filepath.Join(d.top, ".git", "index.lock")
	d.write(".git/index.lock", "")
	if _, err := d.run.Commit(ctx, d.top, "locked", nil); err == nil || d.git("log", "-1", "--format=%s") != "first" {
		t.Errorf("commit while another git has the index = %v", err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the other git's lock is gone: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(d.top, ".git", "index.nova-*")); len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestDataDirIsNotPatched(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	d.git("add", "-A")
	d.git("commit", "-q", "-m", "all")
	patch := func(change func()) string {
		change()
		out, _, err := NewRunner().Run(ctx, d.top, PriorityInteractive, nil, "diff", "--cached", "-M", "--binary", "HEAD")
		if err != nil || len(out) == 0 {
			t.Fatalf("no patch: %v", err)
		}
		d.git("reset", "-q", "--hard")
		return string(out)
	}
	for what, p := range map[string]string{
		"into the folder":               patch(func() { d.git("mv", "a.txt", "nova/data/a.txt") }),
		"out of the folder":             patch(func() { d.git("mv", "nova/data/nova.db", "b.txt") }),
		"in place of a folder above it": "diff --git a/nova b/nova\nnew file mode 100644\n--- /dev/null\n+++ b/nova\n@@ -0,0 +1 @@\n+x\n",
	} {
		d.wantRefused("a patch "+what, d.run.RefusePatch(ctx, d.top, p))
	}
	if err := d.run.RefusePatch(ctx, d.top, patch(func() { d.git("mv", "a.txt", "nova/b.txt") })); err != nil {
		t.Errorf("a patch beside the folder: %v", err)
	}
	plain := &dataDirRepo{t: t, top: canonicalPath(t.TempDir()), run: NewRunner()}
	plain.write("nova/data/nova.db", "live\n")
	plain.write("nova/data/secrets/env", "KEY="+secretText+"\n")
	plain.run.SetDataDir(filepath.Join(plain.top, "nova", "data"))
	add := func(p string) string {
		return "diff --git a/" + p + " b/" + p + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + p + "\n@@ -0,0 +1 @@\n+x\n"
	}
	if err := plain.run.RefusePatch(ctx, plain.top, add("b.txt")); err != nil {
		t.Errorf("a patch for a folder without git: %v", err)
	}
	plain.wantRefused("a patch for a folder without git", plain.run.RefusePatch(ctx, plain.top, add("nova/data/more")))
	if got := d.run.OutsideDataDir(ctx, filepath.Join(d.top, "nova"), []string{"a.txt", "nova/data/nova.db", "nova/data", "nova/database"}); !slices.Equal(got, []string{"a.txt", "nova/database"}) {
		t.Errorf("outside = %q", got)
	}
}

// A worktree is a place where clients read files.
func TestDataDirIsNotInNewWorktrees(t *testing.T) {
	ctx := context.Background()
	d := newDataDirRepo(t)
	bin := filepath.Join(t.TempDir(), "rift")
	testscript.Write(t, bin, "#!/bin/sh\necho used >> \"$0.log\"\nexit 1\n")
	m := NewWorktreeManager(d.run, d.data, "")
	m.SetRiftBinary(bin)
	m.SetUseRift(true)
	wt, err := m.Ensure(ctx, EnsureWorktreeParams{RepoPath: d.top, Name: "fine"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "nova", "readme.txt")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "nova", "data")); err == nil {
		t.Error("the worktree has the data folder")
	}
	if _, err := os.Stat(bin + ".log"); err == nil {
		t.Error("Rift was asked to copy the checkout")
	}
	d.git("add", "nova/data/secrets/env", "nova/data/nova.db")
	d.git("commit", "-q", "-m", "secrets")
	d.git("branch", "with")
	d.wantRefused("switching a worktree", d.run.Checkout(ctx, wt.Path, "with", false))
	d.wantRefused("going back in a worktree", d.goBack(wt.Path, protocol.Checkpoint{TreeSHA: "with"}))
	// One from before may be switched away, and its snapshots haven't got them.
	old := filepath.Join(t.TempDir(), "old")
	d.git("branch", "with2")
	d.git("worktree", "add", "-q", old, "with2")
	snap, err := NewSnapshotManager(d.run, d.data).Capture(ctx, CaptureParams{ThreadID: "t", WorktreePath: old})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": snap.Checkpoint.StorePath}
	if out, err := NewRunner().RunText(ctx, old, PriorityInteractive, env, "ls-tree", "-r", "--name-only", snap.Checkpoint.TreeSHA); err != nil || out != "a.txt\nnova/readme.txt" {
		t.Errorf("snapshot of a worktree = %q, %v", out, err)
	}
	// Its status and diff don't tell what it had, nor does a commit take it.
	if err := os.Remove(filepath.Join(old, "nova", "data", "secrets", "env")); err != nil {
		t.Fatal(err)
	}
	if st, err := d.run.Status(ctx, old); err != nil || !st.Clean {
		t.Errorf("status of a worktree = %+v, %v", st, err)
	}
	if diff, err := d.run.DiffUncommitted(ctx, old, ""); err != nil || len(diff.Files) != 0 {
		t.Errorf("diff of a worktree = %q, %v", diffPaths(diff.Files), err)
	}
	// The worktree by another name, as all of macOS's temporary folder has.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(old, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{old, link} {
		if _, err := d.run.Commit(ctx, dir, "secrets", []string{"nova/data/secrets/env"}); !errors.Is(err, ErrDataDir) {
			t.Errorf("commit in a worktree = %v", err)
		}
	}
	d.git("branch", "clean", "HEAD~1")
	if err := d.run.Checkout(ctx, old, "clean", false); err != nil {
		t.Error(err)
	}
	for _, p := range []EnsureWorktreeParams{{RepoPath: d.top, Name: "a"}, {RepoPath: d.top, Name: "b", Branch: "with"}, {RepoPath: wt.Path, Name: "c", BaseBranch: "with"}} {
		_, err := m.Ensure(ctx, p)
		d.wantRefused("a worktree "+p.Name, err)
	}
}

// The repository of a worktree is found also if it isn't in a folder .git.
func TestDataDirInSeparateRepository(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"file", "setting"} {
		d := newDataDirRepo(t)
		gitDir := filepath.Join(canonicalPath(t.TempDir()), "elsewhere")
		other := filepath.Join(canonicalPath(t.TempDir()), "other")
		if how == "file" {
			d.git("init", "-q", "--separate-git-dir", gitDir)
			d.git("worktree", "add", "-q", "-b", "other", other)
		} else {
			d.git("worktree", "add", "-q", "-b", "other", other)
			d.git("worktree", "remove", other)
			if err := os.Rename(filepath.Join(d.top, ".git"), gitDir); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"config", "core.worktree", d.top}, {"worktree", "add", "-q", other, "other"}} {
				if _, err := NewRunner().RunText(ctx, gitDir, PriorityInteractive, map[string]string{"GIT_DIR": gitDir}, args...); err != nil {
					t.Fatal(err)
				}
			}
		}
		if top, rel, err := d.run.dataDirOfRepo(ctx, other); err != nil || top != d.top || rel != "nova/data" {
			t.Errorf("%s: data folder of a worktree's repository = %q in %q, %v", how, rel, top, err)
		}
	}
}
