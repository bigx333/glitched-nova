package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A diff names files from the top of the repository, and says where the folder
// asked for is in it, also if that has another name.
func TestDiffSaysWhereItsFolderIs(t *testing.T) {
	t.Parallel()
	r, ctx, top := NewRunner(), context.Background(), t.TempDir()
	if _, _, err := r.Run(ctx, top, PriorityInteractive, nil, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(top, "web", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(top, link); err != nil {
		t.Fatal(err)
	}
	trees := NewSnapshotManager(r, t.TempDir())
	for dir, want := range map[string]string{top: "", sub: "web/app", link: "", filepath.Join(link, "web"): "web"} {
		res, err := r.DiffUncommitted(ctx, dir, "")
		if err != nil || res.Top != canonicalPath(top) || res.Folder != want || len(res.Files) != 1 || res.Files[0].Path != "web/app/a.go" {
			t.Errorf("%s is %q, not %q: %+v, %v", dir, res.Folder, want, res.Files, err)
		}
		if b, err := trees.DiffTrees(ctx, dir, nil, "", "", ""); err != nil || b.Diff.Top != canonicalPath(top) || b.Diff.Folder != want {
			t.Errorf("between trees, %s is %q, not %q: %v", dir, b.Diff.Folder, want, err)
		}
	}
}
