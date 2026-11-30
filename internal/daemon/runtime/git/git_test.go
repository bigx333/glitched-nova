package git

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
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
	list, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	foundArchived := false
	for _, item := range list {
		if item.Path == wt.Path && item.ArchivedAt != nil {
			foundArchived = true
		}
	}
	if !foundArchived {
		t.Fatalf("expected archived worktree in List, got %+v", list)
	}
	if err := wm.Restore(ctx, wt.Path); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// FindCheckouts discovers repoDir and worktrees under parent dirs.
	checkouts, err := wm.FindCheckouts(ctx, []string{filepath.Dir(repoDir)}, "widget", 3)
	if err != nil {
		t.Fatalf("FindCheckouts: %v", err)
	}
	if len(checkouts) == 0 || checkouts[0].RepoFullName != "acme/widget" {
		t.Fatalf("expected FindCheckouts to find acme/widget, got %+v", checkouts)
	}

	// Delete worktree + branch
	if err := wm.Delete(ctx, repoDir, wt.Path, true, true); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree path %s to be deleted", wt.Path)
	}
}

func TestPullsClientErrorsAndFakeGH(t *testing.T) {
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
	if err := os.WriteFile(unauthScript, []byte("#!/bin/sh\necho 'You are not logged into any GitHub hosts. Run gh auth login' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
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
	if err := os.WriteFile(fakeGH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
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
	if err := client.Merge(ctx, protocol.PRMergeParams{RepoPath: repoDir, Number: 12, Method: "squash", DeleteBranch: true}); err != nil {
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
