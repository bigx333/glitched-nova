package hosts

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
)

// A handoff neither takes Nova's data folder along, nor writes to it.
func TestHandoffLeavesDataDirAlone(t *testing.T) {
	ctx := context.Background()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(top, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\n")
	write("nova/readme.txt", "one\n")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"},
		{"add", "a.txt", "nova/readme.txt"}, {"commit", "-q", "-m", "first"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", top}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const secret = "nova/data/env"
	write(secret, "s3cret\n")
	write("nova/new.txt", "new\n")
	for link, to := range map[string]string{"file-link": secret, "folder-link": "nova/data"} {
		if err := os.Symlink(filepath.Join(top, to), filepath.Join(top, link)); err != nil {
			t.Fatal(err)
		}
	}
	run := git.NewRunner()
	run.SetDataDir(filepath.Join(top, "nova", "data"))

	snap := captureDirtySnapshot(ctx, run, nil, filepath.Join(top, "nova"))
	if len(snap.Untracked) != 1 || snap.Untracked[0].RelPath != "nova/new.txt" || snap.Untracked[0].Content != "new\n" {
		t.Errorf("files taken along = %+v, warnings %q", snap.Untracked, snap.Warnings)
	}
	for name, text := range snap.AddedContent {
		if strings.Contains(text, "s3cret") {
			t.Errorf("%s was taken along with the secret", name)
		}
	}

	check := func(what string, ok bool, warnings []string) {
		t.Helper()
		if ok || len(warnings) == 0 {
			t.Errorf("%s was accepted", what)
		}
		if got, err := os.ReadFile(filepath.Join(top, secret)); err != nil || string(got) != "s3cret\n" {
			t.Errorf("after %s the secret is %q, %v", what, got, err)
		}
		if _, err := os.Lstat(filepath.Join(top, "nova", "data", "more")); err == nil {
			t.Errorf("%s made a file in the data folder", what)
		}
	}
	for _, rel := range []string{secret, "nova/data/more", "folder-link/more", "file-link", "nova"} {
		ok, warnings := applyDirtySnapshotLocal(ctx, run, top, &dirtySnapshot{Untracked: []dirtyUntrackedFile{{RelPath: rel, Content: "bad\n"}}})
		check("a file "+rel, ok, warnings)
	}
	ok, warnings := applyDirtySnapshotLocal(ctx, run, top, &dirtySnapshot{
		RawPatch: "diff --git a/nova/data/more b/nova/data/more\nnew file mode 100644\n--- /dev/null\n+++ b/nova/data/more\n@@ -0,0 +1 @@\n+bad\n",
	})
	check("a patch", ok, warnings)
	ok, warnings = applyDirtySnapshotLocal(ctx, run, filepath.Join(top, "nova", "data"), &dirtySnapshot{
		RawPatch: "diff --git a/more b/more\nnew file mode 100644\n--- /dev/null\n+++ b/more\n@@ -0,0 +1 @@\n+bad\n",
	})
	check("a patch for the folder itself", ok, warnings)

	ok, warnings = applyDirtySnapshotLocal(ctx, run, top, &dirtySnapshot{
		RawPatch:  "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n",
		Untracked: []dirtyUntrackedFile{{RelPath: "sub/b.txt", Content: "b\n"}, {RelPath: "nova/new.txt", Content: "newer\n"}},
	})
	if !ok || len(warnings) > 0 {
		t.Errorf("other files: %q", warnings)
	}
	for rel, want := range map[string]string{"a.txt": "two\n", "sub/b.txt": "b\n", "nova/new.txt": "newer\n"} {
		if got, err := os.ReadFile(filepath.Join(top, rel)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", rel, got, err, want)
		}
	}
	if info, err := os.Stat(filepath.Join(top, "sub", "b.txt")); err != nil || info.Mode().Perm()&0o600 != 0o600 {
		t.Errorf("b.txt: %v, %v", info, err)
	}
}
