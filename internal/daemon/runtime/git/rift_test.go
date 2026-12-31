package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

type fakeRiftFixture struct {
	binPath  string
	logPath  string
	listPath string
}

func newFakeRift(t *testing.T) fakeRiftFixture {
	t.Helper()
	dir := t.TempDir()
	binPath := filepath.Join(dir, "rift")
	logPath := filepath.Join(dir, "rift.log")
	listPath := filepath.Join(dir, "rift.list")

	script := fmt.Sprintf(`#!/bin/sh
set -eu
LOG=%q
LIST=%q
printf '%%s | %%s\n' "$PWD" "$*" >> "$LOG"

cmd="${1:-}"
shift || true

case "$cmd" in
  init)
    echo "root-id-1" > "$PWD/.rift"
    echo "[hook] init ok" >&2
    ;;
  create)
    name=""
    into=""
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --name) name="$2"; shift 2 ;;
        --into) into="$2"; shift 2 ;;
        *) shift ;;
      esac
    done
    if [ -z "$name" ] || [ -z "$into" ]; then
      echo "missing --name or --into" >&2
      exit 2
    fi
    dest="$into/$name"
    mkdir -p "$dest"
    cp -R "$PWD/." "$dest/"
    rm -f "$dest/.rift"
    git -C "$dest" checkout --detach HEAD >/dev/null 2>&1
    printf 'ws-%%s\n' "$name" > "$dest/.rift"
    printf '%%s\n' "$dest" >> "$LIST"
    echo "[hook] post-create stderr output" >&2
    printf '%%s\n' "$dest"
    ;;
  list)
    if [ -f "$LIST" ]; then
      cat "$LIST"
    fi
    ;;
  remove)
    target="${1:-}"
    if [ -z "$target" ]; then
      echo "missing target" >&2
      exit 2
    fi
    rm -rf "$target"
    if [ -f "$LIST" ]; then
      grep -Fvx "$target" "$LIST" > "$LIST.tmp" || true
      mv "$LIST.tmp" "$LIST"
    fi
    echo "[hook] removed $target" >&2
    ;;
  *)
    echo "unknown rift subcommand: $cmd" >&2
    exit 2
    ;;
esac
`, logPath, listPath)

	testscript.Write(t, binPath, script)
	return fakeRiftFixture{
		binPath:  binPath,
		logPath:  logPath,
		listPath: listPath,
	}
}

func (f fakeRiftFixture) readLog(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(f.logPath)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read rift log: %v", err)
	}
	return string(raw)
}

func TestRiftWorktreeEnsureListDeleteAndWorkingTreePreservation(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	canonRepo := canonicalPath(repoDir)

	// Create an existing local branch so we can test both -b (new) and -B (existing).
	if _, _, err := r.Run(ctx, repoDir, PriorityInteractive, nil, "branch", "existing-feat"); err != nil {
		t.Fatalf("create existing-feat branch: %v", err)
	}

	// Dirty the source repo with modified tracked, staged, and untracked files.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Widget\nline 2\ndirty line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "staged.txt"), []byte("staged content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Run(ctx, repoDir, PriorityInteractive, nil, "add", "staged.txt"); err != nil {
		t.Fatalf("git add staged.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "untracked.txt"), []byte("untracked content\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fixture := newFakeRift(t)
	dataDir := t.TempDir()
	wm := NewWorktreeManager(r, dataDir, "")
	wm.SetUseRift(true)
	wm.SetRiftBinary(fixture.binPath)

	if !wm.UseRift() {
		t.Fatal("expected UseRift() == true")
	}
	if !wm.RiftAvailable() {
		t.Fatal("expected RiftAvailable() == true with fake binary")
	}

	// a1. Ensure with a new branch runs `rift init --here` and `rift create --name ... --into ...`,
	// attaches branch via `git checkout -b`, and preserves all working-tree/index changes.
	wt1, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-1",
		Name:       "rift-slot-1",
		Branch:     "feat/rift-new",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure (rift new branch): %v", err)
	}
	if wt1.Branch != "feat/rift-new" {
		t.Fatalf("expected branch feat/rift-new, got %q", wt1.Branch)
	}
	if wt1.RepoPath != canonRepo {
		t.Fatalf("expected RepoPath %q, got %q", canonRepo, wt1.RepoPath)
	}
	if wt1.HeadSHA == "" || !wt1.Dirty {
		t.Fatalf("expected non-empty HeadSHA and Dirty=true, got %+v", wt1)
	}
	if !hasRiftMarker(wt1.Path) {
		t.Fatalf("expected .rift marker in %s", wt1.Path)
	}

	// Verify working-tree state was preserved across detached HEAD -> branch checkout.
	gotReadme, err := os.ReadFile(filepath.Join(wt1.Path, "README.md"))
	if err != nil || !strings.Contains(string(gotReadme), "dirty line") {
		t.Fatalf("expected modified README.md preserved, got %q err=%v", string(gotReadme), err)
	}
	gotStaged, err := os.ReadFile(filepath.Join(wt1.Path, "staged.txt"))
	if err != nil || string(gotStaged) != "staged content\n" {
		t.Fatalf("expected staged.txt preserved, got %q err=%v", string(gotStaged), err)
	}
	gotUntracked, err := os.ReadFile(filepath.Join(wt1.Path, "untracked.txt"))
	if err != nil || string(gotUntracked) != "untracked content\n" {
		t.Fatalf("expected untracked.txt preserved, got %q err=%v", string(gotUntracked), err)
	}

	// Verify rift invocations recorded init --here and create --name --into.
	logText := fixture.readLog(t)
	if !strings.Contains(logText, "init --here") {
		t.Fatalf("expected rift init --here in log:\n%s", logText)
	}
	expectedInto := filepath.Join(canonicalPath(dataDir), "worktrees", filepath.Base(canonRepo))
	if !strings.Contains(logText, "create --name rift-slot-1 --into "+expectedInto) {
		t.Fatalf("expected rift create args in log:\n%s", logText)
	}

	// Calling Ensure again for the same slug reuses existing workspace without calling rift create again.
	reused, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-1",
		Name:       "rift-slot-1",
		Branch:     "feat/rift-new",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure reuse: %v", err)
	}
	if reused.Path != wt1.Path {
		t.Fatalf("expected reused path %q, got %q", wt1.Path, reused.Path)
	}
	if strings.Count(fixture.readLog(t), "create --name rift-slot-1") != 1 {
		t.Fatalf("expected rift create to run only once for reused slot:\n%s", fixture.readLog(t))
	}

	// a2. Ensure with an already-existing branch attaches via `git checkout -B` preserving dirty state.
	wt2, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-2",
		Name:       "rift-slot-2",
		Branch:     "existing-feat",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure (rift existing branch): %v", err)
	}
	if wt2.Branch != "existing-feat" || !wt2.Dirty {
		t.Fatalf("expected existing-feat branch with Dirty=true, got %+v", wt2)
	}

	// Create a standard git worktree alongside Rift workspaces to test merged List without duplicates.
	wm.SetUseRift(false)
	stdWT, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-std",
		Name:       "std-slot",
		Branch:     "feat/std-wt",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure standard git worktree: %v", err)
	}

	// Inject a duplicate path and a nonexistent path into the fake rift list output to verify dedup/skip.
	f, err := os.OpenFile(fixture.listPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(f, "%s\n%s\n%s\n", wt1.Path, stdWT.Path, filepath.Join(dataDir, "ghost-workspace"))
	_ = f.Close()

	// Archive wt1 so List picks up ArchivedAt on Rift workspaces too.
	if err := wm.Archive(ctx, wt1.Path); err != nil {
		t.Fatalf("Archive rift workspace: %v", err)
	}

	// b. List merges git worktrees + rift list (even with UseRift=false because repo has .rift marker!) without duplicates.
	listed, err := wm.List(ctx, repoDir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byPath := make(map[string]protocol.Worktree, len(listed))
	for _, w := range listed {
		if _, dup := byPath[w.Path]; dup {
			t.Fatalf("duplicate path returned by List: %s", w.Path)
		}
		byPath[w.Path] = w
	}
	for _, wantPath := range []string{canonRepo, stdWT.Path, wt1.Path, wt2.Path} {
		if _, ok := byPath[wantPath]; !ok {
			t.Fatalf("expected List to contain %s; got %+v", wantPath, byPath)
		}
	}
	if byPath[wt1.Path].ArchivedAt == nil {
		t.Fatalf("expected ArchivedAt set on archived Rift workspace %s", wt1.Path)
	}
	if byPath[wt1.Path].Branch != "feat/rift-new" || !byPath[wt1.Path].Dirty {
		t.Fatalf("unexpected Rift workspace metadata in List: %+v", byPath[wt1.Path])
	}

	// c. Delete detects .rift marker and calls `rift remove <path>` EVEN WHEN UseRift is turned OFF!
	if wm.UseRift() {
		t.Fatal("expected UseRift() == false before Delete test")
	}
	losses := protocol.WorkLossesToConfirm(wm.Delete(ctx, repoDir, wt1.Path, DeleteOptions{}))
	if len(losses) != 1 || !losses[0].Rift || losses[0].ChangedCount == 0 || losses[0].Trash != filepath.Join(filepath.Dir(wt1.Path), ".trash") {
		t.Fatalf("a dirty Rift workspace must not go unasked, got %+v", losses)
	}
	if _, statErr := os.Stat(wt1.Path); statErr != nil || strings.Contains(fixture.readLog(t), "remove "+wt1.Path) {
		t.Fatalf("the refused Delete touched the workspace: %v", statErr)
	}
	if err := wm.Delete(ctx, repoDir, wt1.Path, DeleteOptions{LoseWork: []string{losses[0].ID}}); err != nil {
		t.Fatalf("Delete rift workspace with UseRift=false: %v", err)
	}
	if _, statErr := os.Stat(wt1.Path); !os.IsNotExist(statErr) {
		t.Fatalf("expected rift workspace %s to be removed, statErr=%v", wt1.Path, statErr)
	}
	if !strings.Contains(fixture.readLog(t), "remove "+wt1.Path) {
		t.Fatalf("expected `rift remove %s` in log:\n%s", wt1.Path, fixture.readLog(t))
	}

	// Recreating the same Rift slot must not inherit the deleted workspace's archive state.
	recreated, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-1",
		ThreadID:   "thread-1",
		Name:       "rift-slot-1",
		Branch:     "feat/rift-new",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure recreated rift workspace: %v", err)
	}
	if recreated.ArchivedAt != nil {
		t.Fatalf("recreated rift workspace inherited archive state: %+v", recreated.ArchivedAt)
	}

	// Standard git worktree still deletes via git worktree remove (not rift remove).
	if err := wm.Delete(ctx, repoDir, stdWT.Path, DeleteOptions{Force: true, DeleteBranch: true}); err != nil {
		t.Fatalf("Delete standard worktree: %v", err)
	}
	if strings.Contains(fixture.readLog(t), "remove "+stdWT.Path) {
		t.Fatalf("standard git worktree should NOT invoke rift remove:\n%s", fixture.readLog(t))
	}
}

func TestRiftWorktreeMissingBinaryError(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	dataDir := t.TempDir()

	missingBin := filepath.Join(t.TempDir(), "does-not-exist", "rift")
	if p, ok := ResolveRiftBinary(missingBin); ok || p != "" {
		t.Fatalf("expected ResolveRiftBinary(%q) -> false, got %q, %v", missingBin, p, ok)
	}

	wm := NewWorktreeManager(r, dataDir, "")
	wm.SetUseRift(true)
	wm.SetRiftBinary(missingBin)

	if wm.RiftAvailable() {
		t.Fatal("expected RiftAvailable() == false for missing binary")
	}

	_, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		Name:       "missing-bin-wt",
		Branch:     "feat/missing-bin",
		BaseBranch: "main",
	})
	if !errors.Is(err, ErrRiftNotFound) {
		t.Fatalf("expected ErrRiftNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "npm install -g rift-snapshot") {
		t.Fatalf("expected actionable install hint in error, got %q", err.Error())
	}

	// Deleting a .rift workspace when rift is missing: force=false errors, force=true falls back cleanly.
	orphan := filepath.Join(dataDir, "orphan-rift-ws")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, riftMarkerFile), []byte("ws-orphan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyMetadata := []byte(`{"archivedAt":"2026-01-02T03:04:05Z"}`)
	if err := os.WriteFile(filepath.Join(orphan, archiveMarkerFile), legacyMetadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(orphan, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := markMade(filepath.Join(repoDir, ".git"), orphan); err != nil {
		t.Fatal(err)
	}
	// This one can't be read either, so the user is asked, and told that it goes for good.
	err = wm.Delete(ctx, repoDir, orphan, DeleteOptions{})
	if l := protocol.WorkLossesToConfirm(err); len(l) != 1 || l[0].Unchecked == "" || !strings.Contains(err.Error(), "Rift isn't installed") {
		t.Fatalf("expected non-forced Delete without rift to ask, got %v", err)
	}
	if got, readErr := os.ReadFile(filepath.Join(orphan, archiveMarkerFile)); readErr != nil || !bytes.Equal(got, legacyMetadata) {
		t.Fatalf("failed rift delete must preserve marker content, got %q err=%v", string(got), readErr)
	}
	if err := wm.Delete(ctx, repoDir, orphan, DeleteOptions{Force: true}); err != nil {
		t.Fatalf("expected forced Delete fallback to succeed without rift, got %v", err)
	}
	if _, statErr := os.Stat(orphan); !os.IsNotExist(statErr) {
		t.Fatalf("expected orphan workspace removed on forced Delete, statErr=%v", statErr)
	}
}

func TestRiftDisabledPreservesDefaultGitWorktreeBehavior(t *testing.T) {
	t.Parallel()
	r := NewRunner()
	ctx := context.Background()
	repoDir := initTestRepo(t, r)
	dataDir := t.TempDir()

	fixture := newFakeRift(t)
	wm := NewWorktreeManager(r, dataDir, "")
	wm.SetRiftBinary(fixture.binPath)
	// Default UseRift must be false.
	if wm.UseRift() {
		t.Fatal("expected default UseRift() == false")
	}

	wt, err := wm.Ensure(ctx, EnsureWorktreeParams{
		RepoPath:   repoDir,
		ProjectID:  "proj-std",
		ThreadID:   "thread-std",
		Name:       "default-wt",
		Branch:     "feat/default-wt",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("Ensure default git worktree: %v", err)
	}
	if wt.Branch != "feat/default-wt" {
		t.Fatalf("expected branch feat/default-wt, got %q", wt.Branch)
	}
	if hasRiftMarker(wt.Path) {
		t.Fatalf("did not expect .rift marker when UseRift=false")
	}
	if log := fixture.readLog(t); log != "" {
		t.Fatalf("expected zero rift CLI calls when UseRift=false, got:\n%s", log)
	}

	if err := wm.Delete(ctx, repoDir, wt.Path, DeleteOptions{Force: true, DeleteBranch: true}); err != nil {
		t.Fatalf("Delete default git worktree: %v", err)
	}
	if log := fixture.readLog(t); log != "" {
		t.Fatalf("expected zero rift CLI calls on standard Delete, got:\n%s", log)
	}
}

func TestWorktreeManagerRiftConfigConcurrentAccess(t *testing.T) {
	t.Parallel()
	fixture := newFakeRift(t)
	wm := NewWorktreeManager(NewRunner(), t.TempDir(), "")

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				wm.SetUseRift((i+j)%2 == 0)
				_ = wm.UseRift()
				if j%2 == 0 {
					wm.SetRiftBinary(fixture.binPath)
				} else {
					wm.SetRiftBinary("/nonexistent/rift")
				}
				_ = wm.RiftAvailable()
			}
		}(i)
	}
	wg.Wait()
}
