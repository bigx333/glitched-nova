package git

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

func initTestRepo(t *testing.T, r *Runner) string {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	mustRun := func(args ...string) {
		t.Helper()
		if _, _, err := r.Run(ctx, dir, PriorityInteractive, nil, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	mustRun("init", "-b", "main")
	mustRun("config", "user.name", "Nova Test")
	mustRun("config", "user.email", "test@nova.local")
	mustRun("remote", "add", "origin", "git@github.com:acme/widget.git")

	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Widget\nline 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Commit(ctx, dir, "initial commit", nil); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	return dir
}

func listAllFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir %s: %v", root, err)
	}
	sort.Strings(out)
	return out
}

func TestRepoIdentityStatusBranchesCommitLogAndDiff(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)

	ident, err := r.CheckoutIdentity(ctx, repoDir)
	if err != nil {
		t.Fatalf("CheckoutIdentity: %v", err)
	}
	if ident.Branch != "main" || ident.RepoFullName != "acme/widget" || ident.IsWorktree || ident.Dirty {
		t.Fatalf("unexpected CheckoutIdentity: %+v", ident)
	}
	if !strings.HasPrefix(ident.RepoIdentity, "root:") {
		t.Fatalf("expected root-commit repo identity, got %q", ident.RepoIdentity)
	}

	if err := r.Checkout(ctx, repoDir, "feature/demo", true); err != nil {
		t.Fatalf("Checkout -b: %v", err)
	}
	branches, err := r.Branches(ctx, repoDir)
	if err != nil {
		t.Fatalf("Branches: %v", err)
	}
	if branches.Current != "feature/demo" || len(branches.Branches) != 2 {
		t.Fatalf("unexpected Branches: %+v", branches)
	}

	// Modify README and add untracked file.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Widget\nline 2\nline 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "notes.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := r.Status(ctx, repoDir)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Clean || len(st.Modified) != 1 || len(st.Untracked) != 1 {
		t.Fatalf("unexpected Status: %+v", st)
	}

	diffRes, err := r.DiffUncommitted(ctx, repoDir, "")
	if err != nil {
		t.Fatalf("DiffUncommitted: %v", err)
	}
	if len(diffRes.Files) != 2 {
		t.Fatalf("expected 2 files (README.md + untracked notes.txt), got %+v", diffRes)
	}
	if diffRes.Files[0].Path != "README.md" || diffRes.Files[0].Additions != 1 {
		t.Fatalf("unexpected tracked diff in DiffUncommitted: %+v", diffRes.Files[0])
	}
	if diffRes.Files[1].Path != "notes.txt" || diffRes.Files[1].Status != "added" || diffRes.Files[1].Additions != 1 || !strings.Contains(diffRes.Files[1].Patch, "@@ -0,0 +1,1 @@\n+hello") {
		t.Fatalf("unexpected untracked diff in DiffUncommitted: %+v", diffRes.Files[1])
	}
	if diffRes.DiffStat.FilesChanged != 2 || diffRes.DiffStat.Additions != 2 {
		t.Fatalf("unexpected DiffStat in DiffUncommitted: %+v", diffRes.DiffStat)
	}

	sha, err := r.Commit(ctx, repoDir, "feat: update readme", nil)
	if err != nil || sha == "" {
		t.Fatalf("Commit: sha=%q err=%v", sha, err)
	}
	commits, err := r.Log(ctx, repoDir, 10)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(commits) != 2 || commits[0].Subject != "feat: update readme" {
		t.Fatalf("unexpected Log: %+v", commits)
	}
}

func TestDiffUncommittedNonGitUnbornAndUntracked(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()

	// 1. Non-git temp dir (e.g. scratch workspace) returns empty GitDiffResult cleanly with nil error.
	nonGitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonGitDir, "draft.txt"), []byte("scratch note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nonGitRes, err := r.DiffUncommitted(ctx, nonGitDir, "")
	if err != nil {
		t.Fatalf("DiffUncommitted on non-git dir returned error: %v", err)
	}
	if nonGitRes.Scope != protocol.DiffScopeUncommitted || len(nonGitRes.Files) != 0 || nonGitRes.DiffStat.FilesChanged != 0 {
		t.Fatalf("expected empty uncommitted diff on non-git dir, got %+v", nonGitRes)
	}

	// 2. Unborn git init repo with staged + untracked (text + binary) + ignored files.
	unbornDir := t.TempDir()
	if _, _, err := r.Run(ctx, unbornDir, PriorityInteractive, nil, "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unbornDir, ".gitignore"), []byte("ignored.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unbornDir, "staged.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Run(ctx, unbornDir, PriorityInteractive, nil, "add", "staged.go", ".gitignore"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unbornDir, "untracked.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unbornDir, "blob.bin"), []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unbornDir, "ignored.log"), []byte("skip me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	unbornRes, err := r.DiffUncommitted(ctx, unbornDir, "")
	if err != nil {
		t.Fatalf("DiffUncommitted on unborn repo: %v", err)
	}
	if unbornRes.FromSHA != EmptyTreeSHA {
		t.Fatalf("expected EmptyTreeSHA on unborn repo, got %q", unbornRes.FromSHA)
	}
	byPath := make(map[string]protocol.DiffFile, len(unbornRes.Files))
	for _, f := range unbornRes.Files {
		byPath[f.Path] = f
	}
	if _, leaked := byPath["ignored.log"]; leaked {
		t.Fatalf("ignored.log should not appear in DiffUncommitted")
	}
	stagedFile, ok := byPath["staged.go"]
	if !ok || stagedFile.Status != "added" || stagedFile.Additions != 2 {
		t.Fatalf("unexpected staged.go entry: %+v", stagedFile)
	}
	untrackedFile, ok := byPath["untracked.txt"]
	if !ok || untrackedFile.Status != "added" || untrackedFile.Binary || untrackedFile.Additions != 2 ||
		!strings.Contains(untrackedFile.Patch, "@@ -0,0 +1,2 @@\n+alpha\n+beta\n") {
		t.Fatalf("unexpected untracked.txt entry: %+v", untrackedFile)
	}
	binFile, ok := byPath["blob.bin"]
	if !ok || binFile.Status != "added" || !binFile.Binary || binFile.Additions != 0 {
		t.Fatalf("unexpected blob.bin entry: %+v", binFile)
	}
	if unbornRes.DiffStat.FilesChanged != len(unbornRes.Files) {
		t.Fatalf("DiffStat.FilesChanged=%d != len(Files)=%d", unbornRes.DiffStat.FilesChanged, len(unbornRes.Files))
	}

	// Path filter works for untracked files too.
	filteredRes, err := r.DiffUncommitted(ctx, unbornDir, "untracked.txt")
	if err != nil {
		t.Fatalf("DiffUncommitted filtered: %v", err)
	}
	if len(filteredRes.Files) != 1 || filteredRes.Files[0].Path != "untracked.txt" {
		t.Fatalf("unexpected filtered DiffUncommitted: %+v", filteredRes)
	}

	// 3. Committed repo with modified tracked file + untracked file.
	committedDir := initTestRepo(t, r)
	if err := os.WriteFile(filepath.Join(committedDir, "README.md"), []byte("# Widget\nline 2 updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(committedDir, "fresh.md"), []byte("new doc\nsecond line"), 0o644); err != nil {
		t.Fatal(err)
	}
	committedRes, err := r.DiffUncommitted(ctx, committedDir, "")
	if err != nil {
		t.Fatalf("DiffUncommitted on committed repo: %v", err)
	}
	if len(committedRes.Files) != 2 {
		t.Fatalf("expected 2 files on committed repo, got %+v", committedRes)
	}
	cByPath := make(map[string]protocol.DiffFile, len(committedRes.Files))
	for _, f := range committedRes.Files {
		cByPath[f.Path] = f
	}
	if cByPath["README.md"].Status != "modified" || cByPath["README.md"].Additions != 1 || cByPath["README.md"].Deletions != 1 {
		t.Fatalf("unexpected README.md diff: %+v", cByPath["README.md"])
	}
	fresh := cByPath["fresh.md"]
	if fresh.Status != "added" || fresh.Additions != 2 || !strings.Contains(fresh.Patch, "@@ -0,0 +1,2 @@\n+new doc\n+second line\n\\ No newline at end of file\n") {
		t.Fatalf("unexpected fresh.md diff: %+v", fresh)
	}
	if committedRes.DiffStat.FilesChanged != 2 || committedRes.DiffStat.Additions != 3 || committedRes.DiffStat.Deletions != 1 {
		t.Fatalf("unexpected DiffStat on committed repo: %+v", committedRes.DiffStat)
	}
}

func TestIsolatedShadowSnapshotsDoNotPolluteGitObjects(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	dataDir := t.TempDir()

	sm := NewSnapshotManager(r, dataDir,
		WithUntrackedCaps(1024, 100, 4096),
		WithDiffCaps(MaxDiffTotalBytes, MaxDiffFileBytes),
	)

	// 1. Clean working tree -> resolveCleanHead fast path!
	cleanSnap, err := sm.Capture(ctx, CaptureParams{
		ThreadID:     "thread-1",
		RunID:        "run-1",
		TurnIndex:    0,
		WorktreePath: repoDir,
	})
	if err != nil {
		t.Fatalf("clean Capture: %v", err)
	}
	if !cleanSnap.CleanFastPath {
		t.Fatalf("expected CleanFastPath=true on clean repo")
	}
	if cleanSnap.Checkpoint.StorePath != "" {
		t.Fatalf("expected empty StorePath on clean fast path, got %q", cleanSnap.Checkpoint.StorePath)
	}

	// Snapshot `.git/objects` file inventory AND `.git/index` bytes BEFORE dirty capture.
	gitObjectsDir := filepath.Join(repoDir, ".git", "objects")
	gitIndexPath := filepath.Join(repoDir, ".git", "index")
	objectsBefore := listAllFiles(t, gitObjectsDir)
	indexBefore, err := os.ReadFile(gitIndexPath)
	if err != nil {
		t.Fatalf("read .git/index before: %v", err)
	}

	// 2. Make working tree dirty: modify tracked file, add small untracked file, add oversized untracked file (>1024B).
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Widget\nline 2 modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "new.txt"), []byte("untracked content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "huge.bin"), bytes.Repeat([]byte("X"), 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	snap1, err := sm.Capture(ctx, CaptureParams{
		SnapshotID:   "snap-1",
		ThreadID:     "thread-1",
		RunID:        "run-1",
		TurnIndex:    1,
		WorktreePath: repoDir,
	})
	if err != nil {
		t.Fatalf("dirty Capture #1: %v", err)
	}
	if snap1.CleanFastPath {
		t.Fatalf("expected CleanFastPath=false on dirty repo")
	}
	if snap1.SkippedUntracked != 1 {
		t.Fatalf("expected 1 skipped oversized untracked file, got %d", snap1.SkippedUntracked)
	}
	if snap1.Checkpoint.StorePath == "" {
		t.Fatalf("expected private StorePath to be populated")
	}

	// Verify `.git/objects` and `.git/index` are COMPLETELY untouched!
	objectsAfter := listAllFiles(t, gitObjectsDir)
	if strings.Join(objectsBefore, ",") != strings.Join(objectsAfter, ",") {
		t.Fatalf("user .git/objects was polluted!\nbefore: %v\nafter:  %v", objectsBefore, objectsAfter)
	}
	indexAfter, err := os.ReadFile(gitIndexPath)
	if err != nil {
		t.Fatalf("read .git/index after: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("user .git/index was mutated by shadow snapshot!")
	}

	// Private object dir must contain the shadow objects, and temp index must be cleaned up.
	shadowObjs := listAllFiles(t, snap1.Checkpoint.StorePath)
	if len(shadowObjs) == 0 {
		t.Fatalf("expected shadow objects inside %s", snap1.Checkpoint.StorePath)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(snap1.Checkpoint.StorePath), "index")); !os.IsNotExist(err) {
		t.Fatalf("expected temp index to be deleted after capture")
	}

	// 3. Second edit & snapshot, then diff between snap1 and snap2 across BOTH shadow stores!
	if err := os.WriteFile(filepath.Join(repoDir, "new.txt"), []byte("untracked content\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap2, err := sm.Capture(ctx, CaptureParams{
		SnapshotID:   "snap-2",
		ThreadID:     "thread-1",
		RunID:        "run-2",
		TurnIndex:    2,
		WorktreePath: repoDir,
	})
	if err != nil {
		t.Fatalf("dirty Capture #2: %v", err)
	}

	// Verify `.git/objects` STILL untouched after second snapshot!
	objectsAfter2 := listAllFiles(t, gitObjectsDir)
	if strings.Join(objectsBefore, ",") != strings.Join(objectsAfter2, ",") {
		t.Fatalf("user .git/objects polluted after second snapshot!")
	}

	bundle, err := sm.DiffTrees(ctx, repoDir,
		[]string{snap1.Checkpoint.StorePath, snap2.Checkpoint.StorePath},
		snap1.Checkpoint.TreeSHA, snap2.Checkpoint.TreeSHA, "",
	)
	if err != nil {
		t.Fatalf("DiffTrees(snap1 -> snap2): %v", err)
	}
	if len(bundle.Manifest) != 1 || bundle.Manifest[0].Path != "new.txt" || bundle.Manifest[0].Additions != 1 {
		t.Fatalf("unexpected manifest snap1->snap2: %+v", bundle.Manifest)
	}
	if len(bundle.Diff.Files) != 1 || !strings.Contains(bundle.Diff.Files[0].Patch, "+second line") {
		t.Fatalf("unexpected diff snap1->snap2: %+v", bundle.Diff)
	}
	if bundle.Digest == "" {
		t.Fatalf("expected non-empty diff digest")
	}

	// Verify GC removes snapshot directories cleanly.
	if err := sm.GCSnapshot("thread-1", "snap-1"); err != nil {
		t.Fatalf("GCSnapshot: %v", err)
	}
	if _, err := os.Stat(snap1.Checkpoint.StorePath); !os.IsNotExist(err) {
		t.Fatalf("expected snap-1 store to be deleted")
	}
	removed, err := sm.GCBefore(time.Now().Add(time.Minute))
	if err != nil || removed != 1 {
		t.Fatalf("GCBefore: removed=%d err=%v", removed, err)
	}
}

func TestWorktreeLifecycleAndFindCheckouts(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	dataDir := t.TempDir()

	wm := NewWorktreeManager(r, dataDir, "")

	// Scratch dir
	scratchDir, err := wm.EnsureScratch("thread-scratch")
	if err != nil {
		t.Fatalf("EnsureScratch: %v", err)
	}
	if info, err := os.Stat(scratchDir); err != nil || !info.IsDir() {
		t.Fatalf("expected scratch dir %s to exist", scratchDir)
	}

	// Ensure managed worktree
	wt, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-42",
		Name:       "feat-login",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if wt.Branch != "glitched-nova/feat-login" || !strings.Contains(wt.Path, "feat-login") {
		t.Fatalf("unexpected worktree: %+v", wt)
	}

	// Re-calling Ensure reuses existing worktree cleanly.
	wtAgain, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:  repoDir,
		ProjectID: "proj-1",
		ThreadID:  "thread-42",
		Name:      "feat-login",
	})
	if err != nil || wtAgain.Path != wt.Path {
		t.Fatalf("Ensure reuse failed: wt=%+v err=%v", wtAgain, err)
	}

	// Archive & Restore
	if err := wm.Archive(ctx, wt.Path); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, archiveMarkerFile)); !os.IsNotExist(err) {
		t.Fatalf("archive metadata must not be written inside the worktree: %v", err)
	}
	list, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	foundArchived := false
	for _, item := range list {
		if item.Path == wt.Path && item.ArchivedAt != nil {
			foundArchived = true
			if item.Dirty {
				t.Fatalf("archive marker must not make an otherwise clean worktree dirty: %+v", item)
			}
		}
	}
	if !foundArchived {
		t.Fatalf("expected archived worktree in List, got %+v", list)
	}
	archivedStatus, err := r.Status(ctx, wt.Path)
	if err != nil {
		t.Fatalf("Status archived worktree: %v", err)
	}
	if !archivedStatus.Clean || len(archivedStatus.Untracked) != 0 {
		t.Fatalf("archiving must not affect git status: %+v", archivedStatus)
	}
	archivedDiff, err := r.DiffUncommitted(ctx, wt.Path, "")
	if err != nil {
		t.Fatalf("DiffUncommitted archived worktree: %v", err)
	}
	if len(archivedDiff.Files) != 0 {
		t.Fatalf("archive marker must not appear in uncommitted diff: %+v", archivedDiff.Files)
	}
	if err := wm.Restore(ctx, wt.Path); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// Older Nova versions stored archive metadata as an untracked file inside
	// the worktree. It remains readable for compatibility, but Nova never
	// deletes or hides that user-visible file.
	_ = os.Remove(wm.archiveMetadataPath(wt.Path))
	legacyRaw := []byte(`{"archivedAt":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`)
	if err := os.WriteFile(filepath.Join(wt.Path, archiveMarkerFile), legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyList, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List legacy archive: %v", err)
	}
	legacyArchived := false
	for _, item := range legacyList {
		if item.Path == wt.Path && item.ArchivedAt != nil && item.Dirty {
			legacyArchived = true
		}
	}
	if !legacyArchived {
		t.Fatalf("expected dirty archived worktree from legacy marker, got %+v", legacyList)
	}
	legacyStatus, err := r.Status(ctx, wt.Path)
	if err != nil || len(legacyStatus.Untracked) != 1 || legacyStatus.Untracked[0] != archiveMarkerFile {
		t.Fatalf("expected legacy marker to stay visible in status: %+v err=%v", legacyStatus, err)
	}
	legacyDiff, err := r.DiffUncommitted(ctx, wt.Path, "")
	if err != nil || len(legacyDiff.Files) != 1 || legacyDiff.Files[0].Path != archiveMarkerFile {
		t.Fatalf("expected legacy marker to stay visible in diff: %+v err=%v", legacyDiff.Files, err)
	}
	if err := wm.Restore(ctx, wt.Path); err != nil {
		t.Fatalf("Restore legacy archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
		t.Fatalf("Restore must not delete legacy marker content: %v", err)
	}
	restoredList, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List restored legacy archive: %v", err)
	}
	for _, item := range restoredList {
		if item.Path == wt.Path && item.ArchivedAt != nil {
			t.Fatalf("expected external restore state to supersede legacy marker: %+v", item)
		}
	}
	if err := os.Remove(filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(wm.archiveMetadataPath(wt.Path))

	// A marker-shaped JSON file with additional user fields is user content:
	// it stays visible, is not interpreted as archive state, and is not deleted.
	userJSON := []byte(`{"archivedAt":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","notes":"keep me"}`)
	if err := os.WriteFile(filepath.Join(wt.Path, archiveMarkerFile), userJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	userList, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List user JSON marker-name file: %v", err)
	}
	for _, item := range userList {
		if item.Path == wt.Path && (!item.Dirty || item.ArchivedAt != nil) {
			t.Fatalf("user JSON marker-name file was treated as archive metadata: %+v", item)
		}
	}
	if err := os.Remove(filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
		t.Fatal(err)
	}

	// A hostile marker-path symlink must not be followed into an endless or
	// blocking read while looking for legacy metadata.
	if runtime.GOOS != "windows" {
		if err := os.Symlink("/dev/zero", filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
			t.Fatal(err)
		}
		type listResult struct {
			items []protocol.Worktree
			err   error
		}
		done := make(chan listResult, 1)
		go func() {
			items, err := wm.List(ctx, repoDir)
			done <- listResult{items: items, err: err}
		}()
		select {
		case result := <-done:
			if result.err != nil {
				t.Fatalf("List marker symlink: %v", result.err)
			}
			for _, item := range result.items {
				if item.Path == wt.Path && item.ArchivedAt != nil {
					t.Fatalf("marker symlink must not produce archive state: %+v", item)
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatal("List followed marker symlink into a blocking or endless read")
		}
		if err := os.Remove(filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
			t.Fatal(err)
		}
	}

	// If legacy metadata was accidentally committed, Archive must not delete
	// the tracked file and leave an uncommitted deletion behind.
	if err := os.WriteFile(filepath.Join(wt.Path, archiveMarkerFile), legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Run(ctx, wt.Path, PriorityInteractive, nil, "add", "--", archiveMarkerFile); err != nil {
		t.Fatalf("git add tracked legacy marker: %v", err)
	}
	if _, _, err := r.Run(ctx, wt.Path, PriorityInteractive, nil, "commit", "-m", "track legacy marker"); err != nil {
		t.Fatalf("git commit tracked legacy marker: %v", err)
	}
	if err := wm.Archive(ctx, wt.Path); err != nil {
		t.Fatalf("Archive with tracked legacy marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, archiveMarkerFile)); err != nil {
		t.Fatalf("Archive must not delete a tracked legacy marker: %v", err)
	}
	if err := wm.Restore(ctx, wt.Path); err != nil {
		t.Fatalf("Restore with tracked legacy marker: %v", err)
	}
	trackedList, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List tracked legacy marker: %v", err)
	}
	for _, item := range trackedList {
		if item.Path == wt.Path && item.ArchivedAt != nil {
			t.Fatalf("tracked legacy marker must be user content after restore: %+v", item)
		}
	}
	if _, _, err := r.Run(ctx, wt.Path, PriorityInteractive, nil, "rm", "-q", "--", archiveMarkerFile); err != nil {
		t.Fatalf("git rm tracked legacy marker: %v", err)
	}
	if _, _, err := r.Run(ctx, wt.Path, PriorityInteractive, nil, "commit", "-m", "remove legacy marker"); err != nil {
		t.Fatalf("git commit legacy marker removal: %v", err)
	}

	// FindCheckouts discovers repoDir and worktrees under parent dirs.
	checkouts, err := wm.FindCheckouts(ctx, []string{filepath.Dir(repoDir)}, "widget", 3)
	if err != nil {
		t.Fatalf("FindCheckouts: %v", err)
	}
	if len(checkouts) == 0 || checkouts[0].RepoFullName != "acme/widget" {
		t.Fatalf("expected FindCheckouts to find acme/widget, got %+v", checkouts)
	}

	// A failed non-forced delete must not discard archive metadata for the
	// worktree that remains on disk.
	if err := wm.Archive(ctx, wt.Path); err != nil {
		t.Fatalf("Archive before failed delete: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "user-work.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wm.Delete(ctx, repoDir, wt.Path, DeleteOptions{DeleteBranch: true}); err == nil {
		t.Fatal("expected non-forced delete of dirty worktree to fail")
	}
	if archivedAt := wm.readArchiveTime(ctx, wt.Path); archivedAt == nil {
		t.Fatal("failed delete must preserve archive metadata")
	}
	if err := os.Remove(filepath.Join(wt.Path, "user-work.txt")); err != nil {
		t.Fatal(err)
	}

	// A valid legacy archive marker is Nova-owned metadata and must not by
	// itself make a non-forced delete impossible.
	if err := os.WriteFile(filepath.Join(wt.Path, archiveMarkerFile), legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	// The commits made here aren't pushed, so it asks about those alone.
	loss, err := wm.WorkLoss(ctx, repoDir, wt.Path)
	if err != nil || loss.ChangedCount != 0 || loss.CommitCount != 2 {
		t.Fatalf("WorkLoss: %+v, %v", loss, err)
	}
	if err := wm.Delete(ctx, repoDir, wt.Path, DeleteOptions{DeleteBranch: true, Agreed: []string{loss.ID}}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree path %s to be deleted", wt.Path)
	}
}

func TestPullsClientErrorsAndFakeGH(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)

	// 1. Missing gh binary returns ErrGHNotFound.
	missingClient := NewPullsClient(r, WithGHBinary("/nonexistent/gh-binary-xyz"))
	if err := missingClient.CheckAuth(ctx, repoDir); !errors.Is(err, ErrGHNotFound) {
		t.Fatalf("expected ErrGHNotFound, got %v", err)
	}

	// 2. Unauthenticated gh returns ErrGHNotAuthenticated.
	unauthScript := filepath.Join(t.TempDir(), "gh-unauth")
	testscript.Write(t, unauthScript, "#!/bin/sh\necho 'You are not logged into any GitHub hosts. Run gh auth login' >&2\nexit 1\n")
	unauthClient := NewPullsClient(r, WithGHBinary(unauthScript))
	if _, err := unauthClient.List(ctx, protocol.PRListParams{RepoPath: repoDir}); !errors.Is(err, ErrGHNotAuthenticated) {
		t.Fatalf("expected ErrGHNotAuthenticated, got %v", err)
	}

	// 3. Fake authenticated gh CLI exercises List, Detail, Diff, Checks, Comments, Create, Review, Merge, Close, Reopen, SetDraft.
	fakeGH := filepath.Join(t.TempDir(), "gh-fake")
	script := `#!/bin/sh
case "$1 $2" in
  "auth status") exit 0 ;;
  "pr list")
    echo '[{"number":12,"title":"Add runtime","body":"desc","state":"OPEN","isDraft":false,"url":"https://github.com/acme/widget/pull/12","author":{"login":"octo"},"headRefName":"feat/rt","baseRefName":"main","headRefOid":"abc123","mergeable":"MERGEABLE","reviewDecision":"APPROVED","labels":[{"name":"go"}],"reviewRequests":[{"login":"bob"}],"additions":10,"deletions":2,"changedFiles":1,"statusCheckRollup":[],"reviews":[],"createdAt":"2026-11-29T00:00:00Z","updatedAt":"2026-11-29T00:00:00Z"}]'
    ;;
  "pr view")
    if echo "$*" | grep -q "comments"; then
      echo '{"comments":[{"id":"c1","author":{"login":"bob"},"body":"LGTM","createdAt":"2026-11-29T00:00:00Z"}]}'
    else
      echo '{"number":12,"title":"Add runtime","body":"desc","state":"OPEN","isDraft":false,"url":"https://github.com/acme/widget/pull/12","author":{"login":"octo"},"headRefName":"feat/rt","baseRefName":"main","headRefOid":"abc123","mergeable":"MERGEABLE","reviewDecision":"APPROVED","labels":[],"reviewRequests":[],"additions":10,"deletions":2,"changedFiles":1,"statusCheckRollup":[],"reviews":[],"createdAt":"2026-11-29T00:00:00Z","updatedAt":"2026-11-29T00:00:00Z"}'
    fi
    ;;
  "pr diff")
    printf 'diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n'
    ;;
  "pr checks")
    echo '[{"name":"test","state":"SUCCESS","bucket":"pass","link":"https://ci.example/1"}]'
    ;;
  "pr create")
    echo "https://github.com/acme/widget/pull/12"
    ;;
  "pr comment"|"pr review"|"pr merge"|"pr close"|"pr reopen"|"pr ready")
    exit 0
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 2
    ;;
esac
`
	testscript.Write(t, fakeGH, script)
	client := NewPullsClient(r, WithGHBinary(fakeGH))

	pulls, err := client.List(ctx, protocol.PRListParams{RepoPath: repoDir, State: protocol.PullStateOpen})
	if err != nil || len(pulls) != 1 || pulls[0].ID != "acme/widget#12" {
		t.Fatalf("List: pulls=%+v err=%v", pulls, err)
	}
	detail, err := client.Detail(ctx, repoDir, 12)
	if err != nil || detail.Number != 12 {
		t.Fatalf("Detail: %+v err=%v", detail, err)
	}
	diff, err := client.Diff(ctx, repoDir, 12)
	if err != nil || len(diff) != 1 || diff[0].Path != "a.go" {
		t.Fatalf("Diff: %+v err=%v", diff, err)
	}
	checks, err := client.Checks(ctx, repoDir, 12)
	if err != nil || len(checks) != 1 || checks[0].Conclusion != "success" {
		t.Fatalf("Checks: %+v err=%v", checks, err)
	}
	comments, err := client.Comments(ctx, repoDir, 12)
	if err != nil || len(comments) != 1 || comments[0].Body != "LGTM" {
		t.Fatalf("Comments: %+v err=%v", comments, err)
	}
	created, err := client.Create(ctx, protocol.PRCreateParams{RepoPath: repoDir, Title: "Add runtime"})
	if err != nil || created.Number != 12 {
		t.Fatalf("Create: %+v err=%v", created, err)
	}
	if err := client.Comment(ctx, protocol.PRCommentParams{RepoPath: repoDir, Number: 12, Body: "Nice"}); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if err := client.Review(ctx, protocol.PRReviewParams{RepoPath: repoDir, Number: 12, Event: "APPROVE", Body: "ship it"}); err != nil {
		t.Fatalf("Review: %v", err)
	}
	if err := client.Merge(ctx, protocol.PRMergeParams{RepoPath: repoDir, Number: 12, Method: "squash", DeleteBranch: true, HeadSHA: "abc123"}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if err := client.Close(ctx, repoDir, 12); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := client.Reopen(ctx, repoDir, 12); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if err := client.SetDraft(ctx, repoDir, 12, true); err != nil {
		t.Fatalf("SetDraft(true): %v", err)
	}
	if err := client.SetDraft(ctx, repoDir, 12, false); err != nil {
		t.Fatalf("SetDraft(false): %v", err)
	}
}

func TestNormalizeGitHubShorthandAndCloneURL(t *testing.T) {
	t.Parallel()
	shorthandCases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"acme/widget", "acme/widget", true},
		{"  acme/widget.git  ", "acme/widget", true},
		{"https://github.com/acme/widget", "acme/widget", true},
		{"https://github.com/acme/widget.git", "acme/widget", true},
		{"https://github.com/acme/widget/", "acme/widget", true},
		{"http://github.com/acme/widget.git", "acme/widget", true},
		{"git@github.com:acme/widget.git", "acme/widget", true},
		{"git@github.com:acme/widget", "acme/widget", true},
		{"ssh://git@github.com/acme/widget.git", "acme/widget", true},
		{"https://gitlab.com/acme/widget", "", false},
		{"https://github.com/acme/widget/pulls", "", false},
		{"/Users/test/repo", "", false},
		{"./local/repo", "", false},
		{"~/Projects/repo", "", false},
		{"hello world", "", false},
		{"-bad/repo", "", false},
		{"", "", false},
	}
	for _, tc := range shorthandCases {
		got, ok := NormalizeGitHubShorthand(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeGitHubShorthand(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	cloneCases := []struct {
		in   string
		want string
	}{
		{"  acme/widget  ", "https://github.com/acme/widget.git"},
		{"acme/widget.git", "https://github.com/acme/widget.git"},
		{"https://github.com/acme/widget", "https://github.com/acme/widget"},
		{"https://github.com/acme/widget.git", "https://github.com/acme/widget.git"},
		{"http://git.internal/acme/widget.git", "http://git.internal/acme/widget.git"},
		{"ssh://git@github.com/acme/widget.git", "ssh://git@github.com/acme/widget.git"},
		{"git@github.com:acme/widget.git", "git@github.com:acme/widget.git"},
		{"file:///tmp/bare.git", "file:///tmp/bare.git"},
		{"/tmp/local-repo", "/tmp/local-repo"},
		{"./local-repo", "./local-repo"},
		{"../local-repo", "../local-repo"},
		{"~/Projects/repo", "~/Projects/repo"},
		{"   ", ""},
	}
	for _, tc := range cloneCases {
		if got := NormalizeCloneURL(tc.in); got != tc.want {
			t.Errorf("NormalizeCloneURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSearchGitHubRepos(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()

	// 1. Missing gh binary returns friendly result and nil error.
	missingClient := NewPullsClient(r, WithGHBinary("/nonexistent/gh-missing-xyz"))
	missingRes, err := missingClient.SearchGitHubRepos(ctx, "", 0)
	if err != nil {
		t.Fatalf("missing gh returned error: %v", err)
	}
	if missingRes.GHAvailable || missingRes.GHAuthenticated || !strings.Contains(missingRes.Error, "not installed") {
		t.Fatalf("unexpected missing gh result: %+v", missingRes)
	}

	// 2. Unauthenticated gh returns friendly result and nil error.
	unauthScript := filepath.Join(t.TempDir(), "gh-unauth")
	testscript.Write(t, unauthScript, "#!/bin/sh\necho 'To get started with GitHub CLI, please run:  gh auth login' >&2\nexit 1\n")
	unauthClient := NewPullsClient(r, WithGHBinary(unauthScript))
	unauthRes, err := unauthClient.SearchGitHubRepos(ctx, "widget", 10)
	if err != nil {
		t.Fatalf("unauth gh returned error: %v", err)
	}
	if !unauthRes.GHAvailable || unauthRes.GHAuthenticated || !strings.Contains(unauthRes.Error, "gh auth login") {
		t.Fatalf("unexpected unauth gh result: %+v", unauthRes)
	}

	// 3. Empty query hits `gh api user/repos` + `gh api user` and caches for 30s (subsequent call does not re-run script).
	counterFile := filepath.Join(t.TempDir(), "api-count")
	apiScript := filepath.Join(t.TempDir(), "gh-api")
	apiBody := `#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo "octocat"
  exit 0
fi
echo "x" >> "` + counterFile + `"
if [ "$1" = "api" ]; then
  echo "$2" | grep -q "per_page=50" || { echo "expected clamped per_page=50, got $2" >&2; exit 2; }
  echo '[{"full_name":"acme/alpha","name":"alpha","owner":{"login":"acme"},"description":"Alpha repo","html_url":"https://github.com/acme/alpha","clone_url":"","ssh_url":"","default_branch":"main","language":"Go","private":true,"archived":false,"fork":false,"stargazers_count":15,"pushed_at":"2026-12-01T10:00:00Z","updated_at":"2026-11-30T10:00:00Z"}]'
  exit 0
fi
echo "unexpected: $*" >&2
exit 2
`
	testscript.Write(t, apiScript, apiBody)
	apiClient := NewPullsClient(r, WithGHBinary(apiScript))
	res1, err := apiClient.SearchGitHubRepos(ctx, "", 200) // clamped to 50
	if err != nil {
		t.Fatalf("SearchGitHubRepos empty query: %v", err)
	}
	if !res1.GHAvailable || !res1.GHAuthenticated || res1.Account != "octocat" || len(res1.Repos) != 1 {
		t.Fatalf("unexpected api result: %+v", res1)
	}
	repo := res1.Repos[0]
	if repo.FullName != "acme/alpha" || repo.Owner != "acme" || repo.CloneURL != "https://github.com/acme/alpha.git" || repo.SSHURL != "git@github.com:acme/alpha.git" || repo.Stars != 15 || !repo.Private {
		t.Fatalf("unexpected normalized api repo: %+v", repo)
	}
	// Second call hits 30s cache without invoking script again.
	res2, err := apiClient.SearchGitHubRepos(ctx, "", 200)
	if err != nil || len(res2.Repos) != 1 || res2.Account != "octocat" {
		t.Fatalf("cached SearchGitHubRepos failed: res=%+v err=%v", res2, err)
	}
	countRaw, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(countRaw)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 gh api invocation due to 30s cache, got %d", len(lines))
	}

	// 4. Fallback to `gh repo list` when `gh api` fails with non-auth error.
	fallbackScript := filepath.Join(t.TempDir(), "gh-fallback")
	fallbackBody := `#!/bin/sh
if [ "$1" = "api" ]; then
  echo "HTTP 500: temporary api error" >&2
  exit 1
fi
if [ "$1" = "repo" ] && [ "$2" = "list" ]; then
  echo '[{"nameWithOwner":"org/fallback","name":"fallback","owner":{"login":"org"},"description":"Fallback repo","url":"https://github.com/org/fallback","sshUrl":"","defaultBranchRef":{"name":"develop"},"primaryLanguage":{"name":"Rust"},"isPrivate":false,"isArchived":false,"isFork":true,"stargazerCount":7,"pushedAt":"2026-12-01T08:00:00Z"}]'
  exit 0
fi
echo "unexpected: $*" >&2
exit 2
`
	testscript.Write(t, fallbackScript, fallbackBody)
	fallbackClient := NewPullsClient(r, WithGHBinary(fallbackScript))
	fbRes, err := fallbackClient.SearchGitHubRepos(ctx, "", 10)
	if err != nil {
		t.Fatalf("SearchGitHubRepos fallback: %v", err)
	}
	if len(fbRes.Repos) != 1 || fbRes.Repos[0].FullName != "org/fallback" || fbRes.Repos[0].DefaultBranch != "develop" || fbRes.Repos[0].Language != "Rust" || !fbRes.Repos[0].Fork || fbRes.Repos[0].CloneURL != "https://github.com/org/fallback.git" {
		t.Fatalf("unexpected fallback result: %+v", fbRes)
	}

	// 5. Non-empty query: `gh search repos` (including hyphenated query) + exact `owner/repo` and GitHub URL lookup with dedupe.
	searchScript := filepath.Join(t.TempDir(), "gh-search")
	searchBody := `#!/bin/sh
if [ "$1" = "repo" ] && [ "$2" = "view" ]; then
  if [ "$3" = "acme/cool-tool" ]; then
    echo '{"nameWithOwner":"acme/cool-tool","name":"cool-tool","owner":{"login":"acme"},"description":"Exact match","url":"https://github.com/acme/cool-tool","sshUrl":"git@github.com:acme/cool-tool.git","defaultBranchRef":{"name":"main"},"primaryLanguage":{"name":"Go"},"isPrivate":false,"isArchived":false,"isFork":false,"stargazerCount":99,"pushedAt":"2026-12-02T00:00:00Z"}'
    exit 0
  fi
  echo "GraphQL: Could not resolve to a Repository" >&2
  exit 1
fi
if [ "$1" = "search" ] && [ "$2" = "repos" ]; then
  # Verify "--" precedes query argument so hyphenated queries are safe.
  echo "$*" | grep -q " -- " || { echo "missing -- separator: $*" >&2; exit 2; }
  echo '[{"fullName":"other/cool-tool-2","name":"cool-tool-2","owner":{"login":"other"},"description":"Search match","url":"https://github.com/other/cool-tool-2","defaultBranch":"main","language":"TypeScript","isPrivate":false,"isArchived":false,"isFork":false,"stargazersCount":3,"updatedAt":"2026-12-01T00:00:00Z"},{"fullName":"ACME/cool-tool","name":"cool-tool","owner":{"login":"ACME"},"description":"Duplicate case","url":"https://github.com/ACME/cool-tool","defaultBranch":"main","language":"Go","isPrivate":false,"isArchived":false,"isFork":false,"stargazersCount":99,"updatedAt":"2026-12-01T00:00:00Z"}]'
  exit 0
fi
echo "unexpected: $*" >&2
exit 2
`
	testscript.Write(t, searchScript, searchBody)
	searchClient := NewPullsClient(r, WithGHBinary(searchScript))

	// Exact owner/repo shorthand puts exact match at index 0 and deduplicates case-insensitively.
	exactRes, err := searchClient.SearchGitHubRepos(ctx, "acme/cool-tool", 10)
	if err != nil {
		t.Fatalf("SearchGitHubRepos exact shorthand: %v", err)
	}
	if len(exactRes.Repos) != 2 {
		t.Fatalf("expected 2 deduplicated repos, got %+v", exactRes.Repos)
	}
	if exactRes.Repos[0].FullName != "acme/cool-tool" || exactRes.Repos[0].Description != "Exact match" {
		t.Fatalf("expected exact match at index 0, got %+v", exactRes.Repos[0])
	}
	if exactRes.Repos[1].FullName != "other/cool-tool-2" || exactRes.Repos[1].CloneURL != "https://github.com/other/cool-tool-2.git" || exactRes.Repos[1].SSHURL != "git@github.com:other/cool-tool-2.git" {
		t.Fatalf("unexpected second search repo: %+v", exactRes.Repos[1])
	}

	// Exact GitHub URL lookup also places exact match at index 0.
	urlRes, err := searchClient.SearchGitHubRepos(ctx, "https://github.com/acme/cool-tool.git", 10)
	if err != nil {
		t.Fatalf("SearchGitHubRepos GitHub URL: %v", err)
	}
	if len(urlRes.Repos) != 2 || urlRes.Repos[0].FullName != "acme/cool-tool" {
		t.Fatalf("expected URL exact match at index 0, got %+v", urlRes.Repos)
	}

	// Hyphenated non-shorthand query goes straight to `gh search repos -- -my-query`.
	hyphenRes, err := searchClient.SearchGitHubRepos(ctx, "-cool-tool", 10)
	if err != nil || len(hyphenRes.Repos) != 2 {
		t.Fatalf("SearchGitHubRepos hyphenated query: res=%+v err=%v", hyphenRes, err)
	}
}

func TestGitArgumentInjectionRejected(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	dataDir := t.TempDir()

	headSHA, err := r.ResolveRev(ctx, repoDir, "HEAD")
	if err != nil || headSHA == "" {
		t.Fatalf("ResolveRev(HEAD): sha=%q err=%v", headSHA, err)
	}
	if _, err := r.ResolveRev(ctx, repoDir, "HEAD~0"); err != nil {
		t.Fatalf("ResolveRev(HEAD~0): %v", err)
	}
	if _, err := r.ResolveRev(ctx, repoDir, headSHA[:7]); err != nil {
		t.Fatalf("ResolveRev(short SHA): %v", err)
	}
	if _, err := r.MergeBase(ctx, repoDir, "main", "HEAD"); err != nil {
		t.Fatalf("MergeBase(main, HEAD): %v", err)
	}

	sm := NewSnapshotManager(r, dataDir)
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	outputOpt := "--output=" + marker

	for _, tc := range []struct {
		name       string
		fromSHA    string
		toSHA      string
		pathFilter string
	}{
		{"leading-dash-from", outputOpt, headSHA, ""},
		{"leading-dash-to", headSHA, outputOpt, ""},
		{"newline-to", headSHA, "HEAD\n", ""},
		{"nul-pathfilter", headSHA, headSHA, "a\x00b"},
	} {
		if _, err := sm.DiffTrees(ctx, repoDir, nil, tc.fromSHA, tc.toSHA, tc.pathFilter); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("DiffTrees(%s): expected ErrInvalidGitArg, got %v", tc.name, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("DiffTrees invoked git with injected --output flag; marker exists: %v", err)
	}

	if _, err := sm.DiffTrees(ctx, repoDir, nil, headSHA, "HEAD@{0 minutes ago}", ""); err != nil {
		t.Fatalf("DiffTrees valid reflog rev: %v", err)
	}
	if _, err := r.ResolveRev(ctx, repoDir, "HEAD@{0 minutes ago}"); err != nil {
		t.Fatalf("ResolveRev valid reflog rev: %v", err)
	}
	if _, err := r.MergeBase(ctx, repoDir, "HEAD@{0 minutes ago}", "HEAD"); err != nil {
		t.Fatalf("MergeBase valid reflog rev: %v", err)
	}

	for _, bad := range []string{"-b", "--orphan", "bad branch", "main\n", "main\x00"} {
		if err := r.Checkout(ctx, repoDir, bad, false); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("Checkout(%q, false): expected ErrInvalidGitArg, got %v", bad, err)
		}
		if err := r.Checkout(ctx, repoDir, bad, true); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("Checkout(%q, true): expected ErrInvalidGitArg, got %v", bad, err)
		}
	}
	for _, bad := range []string{"-b", "--orphan", "main\n", "main\x00"} {
		if _, err := r.ResolveRev(ctx, repoDir, bad); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("ResolveRev(%q): expected ErrInvalidGitArg, got %v", bad, err)
		}
		if _, err := r.MergeBase(ctx, repoDir, bad, "HEAD"); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("MergeBase(%q, HEAD): expected ErrInvalidGitArg, got %v", bad, err)
		}
		if _, err := r.MergeBase(ctx, repoDir, "HEAD", bad); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("MergeBase(HEAD, %q): expected ErrInvalidGitArg, got %v", bad, err)
		}
	}

	if err := r.Checkout(ctx, repoDir, "valid-branch", true); err != nil {
		t.Fatalf("Checkout valid create: %v", err)
	}
	if err := r.Checkout(ctx, repoDir, "main", false); err != nil {
		t.Fatalf("Checkout valid switch: %v", err)
	}

	for _, tc := range []struct {
		remote string
		branch string
	}{
		{"--upload-pack=touch " + marker, "main"},
		{"--exec=id", ""},
		{"origin", "--delete"},
		{"origin", "main\n"},
		{"\n", "main"},
	} {
		if err := r.Push(ctx, repoDir, tc.remote, tc.branch, false); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("Push(%q, %q): expected ErrInvalidGitArg, got %v", tc.remote, tc.branch, err)
		}
	}

	wm := NewWorktreeManager(r, dataDir, "")
	for _, params := range []EnsureWorktreeParams{
		{RepoPath: repoDir, Name: "bad-branch", Branch: "--detach", BaseBranch: "main"},
		{RepoPath: repoDir, Name: "bad-base", Branch: "feat/ok", BaseBranch: "--orphan"},
		{RepoPath: repoDir, Name: "ws-branch", Branch: "feat bad", BaseBranch: "main"},
		{RepoPath: repoDir, Name: "nl-branch", Branch: "feat/ok\n", BaseBranch: "main"},
	} {
		if _, err := wm.Ensure(ctx, params); !errors.Is(err, ErrInvalidGitArg) {
			t.Errorf("WorktreeManager.Ensure(%+v): expected ErrInvalidGitArg, got %v", params, err)
		}
	}
	if err := wm.Delete(ctx, repoDir, "--force", DeleteOptions{}); !errors.Is(err, ErrInvalidGitArg) {
		t.Errorf("WorktreeManager.Delete(--force): expected ErrInvalidGitArg, got %v", err)
	}

	wt, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		Name:       "safe-wt",
		Branch:     "feat/safe-wt",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("WorktreeManager.Ensure valid: %v", err)
	}
	if err := wm.Delete(ctx, repoDir, wt.Path, DeleteOptions{DeleteBranch: true}); err != nil {
		t.Fatalf("WorktreeManager.Delete valid: %v", err)
	}
}

func TestPullsClientNoGitHubRepo(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	repoDir := initTestRepo(t, r)
	for name, stderr := range map[string]string{
		"no remotes":                "no git remotes found",
		"not a repo":                "failed to run git: fatal: not a git repository (or any of the parent directories): .git",
		"a .git that leads nowhere": "failed to run git: fatal: gitfile does not point to a valid repository: /p/.git",
	} {
		script := filepath.Join(t.TempDir(), "gh")
		testscript.Write(t, script, "#!/bin/sh\necho '"+stderr+"' >&2\nexit 1\n")
		_, err := NewPullsClient(r, WithGHBinary(script)).List(context.Background(), protocol.PRListParams{RepoPath: repoDir})
		if !errors.Is(err, ErrGHNoGitHubRepo) {
			t.Errorf("%s: got %v, want ErrGHNoGitHubRepo", name, err)
		}
	}

	// A folder that is gone is told without a command.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(repoDir, "gone"), file, filepath.Join(file, "below")} {
		_, err := NewPullsClient(r).List(context.Background(), protocol.PRListParams{RepoPath: path})
		if !errors.Is(err, ErrRepoFolderMissing) || err.Error() != protocol.RepoFolderMissing {
			t.Errorf("%s: got %v", path, err)
		}
	}

	// Other gh failures, such as the network, stay GHError.
	script := filepath.Join(t.TempDir(), "gh")
	testscript.Write(t, script, "#!/bin/sh\necho 'error connecting to api.github.com' >&2\nexit 1\n")
	_, err := NewPullsClient(r, WithGHBinary(script)).List(context.Background(), protocol.PRListParams{RepoPath: repoDir})
	var ghErr *GHError
	if !errors.As(err, &ghErr) || errors.Is(err, ErrGHNoGitHubRepo) {
		t.Errorf("network failure: got %v, want a plain GHError", err)
	}
}

func TestWorktreeIsCompleteWhenTheCallerLeaves(t *testing.T) {
	isolateGitConfig(t)
	root := canonicalPath(t.TempDir())
	r := &trapRepo{t: t, root: root, dir: filepath.Join(root, "repo")}
	r.write("repo/a.txt", "one\n", 0o644)
	r.git(r.dir, "init")
	r.git(r.dir, "add", ".")
	r.git(r.dir, "commit", "-m", "one")
	// The caller hangs up while git makes the worktree.
	ctx, cancel := context.WithCancel(t.Context())
	r.write("git", "#!/bin/sh\ncase \"$*\" in *'worktree add'*) touch '"+root+"/started'; sleep 0.3 ;; esac\nexec git \"$@\"\n", 0o755)
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wts := NewWorktreeManager(NewRunner(WithGitBinary(filepath.Join(root, "git"))), filepath.Join(root, "data"), "")
	wt, err := wts.Ensure(ctx, EnsureWorktreeParams{RepoPath: r.dir, ThreadID: "t", Name: "w", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("the caller did not leave")
	}
	if raw, _ := os.ReadFile(filepath.Join(wt.Path, "a.txt")); string(raw) != "one\n" {
		t.Errorf("the worktree is half made: %q", raw)
	}
}

func TestIsNotRepo(t *testing.T) {
	for stderr, want := range map[string]bool{
		"fatal: not a git repository (or any of the parent directories): .git": true,
		"fatal: not a git repository: /gone":                                   true,
		"fatal: gitfile does not point to a valid repository: /p/.git":         true, // Since 2.56.
		"fatal: error reading /p/.git":                                         false,
	} {
		if got := IsNotRepo(&GitError{ExitCode: 128, Stderr: stderr}); got != want {
			t.Errorf("%q: %v, want %v", stderr, got, want)
		}
	}
}
