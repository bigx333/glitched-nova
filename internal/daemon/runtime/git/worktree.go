package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const archiveMarkerFile = ".nova-worktree-archived.json"

type archiveMetadata struct {
	ArchivedAt time.Time `json:"archivedAt"`
}

// WorktreeManager manages Nova worktrees under `{dataDir}/worktrees/<repo>/<slug>`
// and projectless scratch workspaces under `{dataDir}/scratch/<id>`.
type WorktreeManager struct {
	runner       *Runner
	dataDir      string
	worktreesDir string

	mu      sync.RWMutex
	useRift bool
	riftBin string
}

// SetUseRift toggles whether Ensure creates copy-on-write workspaces via anomalyco/rift
// instead of `git worktree add`. Safe for concurrent calls from live Settings updates.
func (m *WorktreeManager) SetUseRift(enabled bool) {
	m.mu.Lock()
	m.useRift = enabled
	m.mu.Unlock()
}

// UseRift reports whether Rift copy-on-write worktrees are currently enabled.
func (m *WorktreeManager) UseRift() bool {
	m.mu.RLock()
	enabled := m.useRift
	m.mu.RUnlock()
	return enabled
}

// SetRiftBinary overrides the rift CLI executable path (empty string restores auto-discovery).
func (m *WorktreeManager) SetRiftBinary(path string) {
	m.mu.Lock()
	m.riftBin = strings.TrimSpace(path)
	m.mu.Unlock()
}

// RiftAvailable reports whether a usable rift CLI binary can be resolved.
func (m *WorktreeManager) RiftAvailable() bool {
	_, ok := m.resolveRift()
	return ok
}

func (m *WorktreeManager) resolveRift() (string, bool) {
	m.mu.RLock()
	explicit := m.riftBin
	m.mu.RUnlock()
	return ResolveRiftBinary(explicit)
}

// NewWorktreeManager creates a WorktreeManager rooted under dataDir.
// If worktreesDirOverride is non-empty, managed worktrees are placed there instead
// of `{dataDir}/worktrees`.
func NewWorktreeManager(runner *Runner, dataDir, worktreesDirOverride string) *WorktreeManager {
	if runner == nil {
		runner = NewRunner()
	}
	wtDir := strings.TrimSpace(worktreesDirOverride)
	if wtDir == "" {
		wtDir = strings.TrimSpace(os.Getenv("NOVA_WORKTREES_DIR"))
	}
	if wtDir == "" {
		wtDir = filepath.Join(dataDir, "worktrees")
	}
	return &WorktreeManager{
		runner:       runner,
		dataDir:      dataDir,
		worktreesDir: wtDir,
	}
}

// EnsureWorktreeParams describes a managed worktree to create or reuse.
type EnsureWorktreeParams struct {
	RepoPath   string
	ProjectID  string
	ThreadID   string
	Name       string
	Branch     string
	BaseBranch string
}

// Ensure creates or reuses a managed git worktree under `{worktreesDir}/<repo>/<slug>`.
func (m *WorktreeManager) Ensure(ctx context.Context, params EnsureWorktreeParams) (protocol.Worktree, error) {
	if strings.TrimSpace(params.RepoPath) == "" {
		return protocol.Worktree{}, errors.New("git worktree: repoPath is required")
	}
	ident, err := m.runner.CheckoutIdentity(ctx, params.RepoPath)
	if err != nil {
		return protocol.Worktree{}, err
	}

	repoSlug := sanitizePathToken(filepath.Base(ident.Path))
	if repoSlug == "" {
		repoSlug = "repo"
	}
	slug := sanitizePathToken(params.Name)
	if slug == "" {
		slug = sanitizePathToken(params.ThreadID)
	}
	if slug == "" {
		slug = "wt-" + uuid.NewString()[:8]
	}

	targetPath := filepath.Join(m.worktreesDir, repoSlug, slug)
	branch := strings.TrimSpace(params.Branch)
	if branch == "" {
		branch = "glitched-nova/" + slug
	}
	baseBranch := strings.TrimSpace(params.BaseBranch)
	if baseBranch == "" {
		baseBranch = ident.DefaultBranch
		if baseBranch == "" {
			baseBranch = "HEAD"
		}
	}

	// Reuse if already exists as a valid git worktree.
	if info, statErr := os.Stat(targetPath); statErr == nil && info.IsDir() {
		if existingIdent, idErr := m.runner.CheckoutIdentity(ctx, targetPath); idErr == nil {
			now := time.Now().UTC()
			return protocol.Worktree{
				ID:         "wt_" + repoSlug + "_" + slug,
				ProjectID:  params.ProjectID,
				ThreadID:   params.ThreadID,
				Name:       slug,
				Path:       existingIdent.Path,
				RepoPath:   ident.Path,
				Branch:     existingIdent.Branch,
				BaseBranch: baseBranch,
				HeadSHA:    existingIdent.HeadSHA,
				Dirty:      existingIdent.Dirty,
				ArchivedAt: readArchiveTime(existingIdent.Path),
				CreatedAt:  now,
				UpdatedAt:  now,
			}, nil
		}
	}

	if m.UseRift() {
		return m.ensureRift(ctx, ident, params, repoSlug, slug, branch, baseBranch)
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return protocol.Worktree{}, fmt.Errorf("git worktree: mkdir parent: %w", err)
	}

	// If branch already exists locally, attach to it; otherwise create `-b <branch> <baseBranch>`.
	_, branchExistsErr := m.runner.RunText(ctx, ident.Path, PriorityInteractive, nil, "rev-parse", "--verify", "refs/heads/"+branch)
	if branchExistsErr == nil {
		if _, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "add", targetPath, branch); err != nil {
			return protocol.Worktree{}, err
		}
	} else {
		if _, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "add", "-b", branch, targetPath, baseBranch); err != nil {
			return protocol.Worktree{}, err
		}
	}

	wtIdent, err := m.runner.CheckoutIdentity(ctx, targetPath)
	if err != nil {
		return protocol.Worktree{}, err
	}
	now := time.Now().UTC()
	return protocol.Worktree{
		ID:         "wt_" + repoSlug + "_" + slug,
		ProjectID:  params.ProjectID,
		ThreadID:   params.ThreadID,
		Name:       slug,
		Path:       wtIdent.Path,
		RepoPath:   ident.Path,
		Branch:     wtIdent.Branch,
		BaseBranch: baseBranch,
		HeadSHA:    wtIdent.HeadSHA,
		Dirty:      wtIdent.Dirty,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

// EnsureScratch creates or reuses a projectless scratch directory under `{dataDir}/scratch/<id>`.
func (m *WorktreeManager) EnsureScratch(id string) (string, error) {
	slug := sanitizePathToken(id)
	if slug == "" {
		slug = "scratch-" + uuid.NewString()[:8]
	}
	dir := filepath.Join(m.dataDir, "scratch", slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("git worktree: mkdir scratch: %w", err)
	}
	return canonicalPath(dir), nil
}

// List enumerates all git worktrees registered for repoPath (excluding bare main entries),
// reporting branch, HEAD SHA, dirty state, approximate disk usage, and archive status.
func (m *WorktreeManager) List(ctx context.Context, repoPath string) ([]protocol.Worktree, error) {
	ident, err := m.runner.CheckoutIdentity(ctx, repoPath)
	if err != nil {
		return nil, err
	}
	out, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	type rawWT struct {
		path   string
		head   string
		branch string
		bare   bool
	}
	var parsed []rawWT
	var cur *rawWT
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			if cur != nil {
				parsed = append(parsed, *cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			if cur != nil {
				parsed = append(parsed, *cur)
			}
			cur = &rawWT{path: canonicalPath(strings.TrimPrefix(line, "worktree "))}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "bare":
			cur.bare = true
		}
	}
	if cur != nil {
		parsed = append(parsed, *cur)
	}

	now := time.Now().UTC()
	result := make([]protocol.Worktree, 0, len(parsed))
	seen := make(map[string]bool, len(parsed))
	for _, wt := range parsed {
		if wt.bare {
			continue
		}
		seen[wt.path] = true
		porcelain, _, _ := m.runner.Run(ctx, wt.path, PriorityBackground, nil, "status", "--porcelain=v1", "-z")
		info, _ := os.Stat(wt.path)
		modTime := now
		if info != nil {
			modTime = info.ModTime().UTC()
		}
		result = append(result, protocol.Worktree{
			ID:         "wt_" + sanitizePathToken(filepath.Base(wt.path)),
			Name:       filepath.Base(wt.path),
			Path:       wt.path,
			RepoPath:   ident.Path,
			Branch:     wt.branch,
			HeadSHA:    wt.head,
			Dirty:      len(porcelain) > 0,
			DiskBytes:  dirDiskBytes(wt.path),
			ArchivedAt: readArchiveTime(wt.path),
			CreatedAt:  modTime,
			UpdatedAt:  modTime,
		})
	}
	if m.UseRift() || hasRiftMarker(ident.Path) {
		result = append(result, m.listRiftWorktrees(ctx, ident, seen)...)
	}
	return result, nil
}

// Archive marks a managed worktree as archived without discarding files on disk.
func (m *WorktreeManager) Archive(ctx context.Context, worktreePath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	info, err := os.Stat(worktreePath)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("git worktree: path not found: %s", worktreePath)
	}
	meta := archiveMetadata{ArchivedAt: time.Now().UTC()}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(worktreePath, archiveMarkerFile), raw, 0o600)
}

// Restore clears the archived marker on a managed worktree.
func (m *WorktreeManager) Restore(ctx context.Context, worktreePath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	err := os.Remove(filepath.Join(worktreePath, archiveMarkerFile))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Delete removes a git worktree via `git worktree remove` (with `--force` if set),
// prunes stale worktree metadata, and optionally deletes its local branch.
func (m *WorktreeManager) Delete(ctx context.Context, repoPath, worktreePath string, force, deleteBranch bool) error {
	ident, err := m.runner.CheckoutIdentity(ctx, repoPath)
	if err != nil {
		return err
	}
	canonWT := canonicalPath(worktreePath)
	if canonWT == ident.Path {
		return errors.New("git worktree: refusing to delete primary repository checkout")
	}

	if hasRiftMarker(canonWT) {
		return m.deleteRiftWorkspace(ctx, ident.Path, canonWT, force)
	}

	var branchToDelete string
	if deleteBranch {
		if wtIdent, idErr := m.runner.CheckoutIdentity(ctx, canonWT); idErr == nil {
			branchToDelete = wtIdent.Branch
		}
	}

	// Remove archive marker so clean worktrees don't appear untracked-dirty.
	_ = os.Remove(filepath.Join(canonWT, archiveMarkerFile))

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, canonWT)

	if _, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, args...); err != nil {
		return err
	}
	_, _, _ = m.runner.Run(ctx, ident.Path, PriorityBackground, nil, "worktree", "prune")

	if deleteBranch && branchToDelete != "" {
		flag := "-d"
		if force {
			flag = "-D"
		}
		_, _, _ = m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "branch", flag, branchToDelete)
	}
	return nil
}

// FindCheckouts walks searchRoots up to maxDepth looking for local git checkouts
// and worktrees, optionally filtered by repoFilter (case-insensitive substring
// match on RepoFullName, RemoteURL, or path basename).
func (m *WorktreeManager) FindCheckouts(ctx context.Context, searchRoots []string, repoFilter string, maxDepth int) ([]protocol.CheckoutInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxDepth <= 0 {
		maxDepth = 4
	}
	filterLower := strings.ToLower(strings.TrimSpace(repoFilter))
	skipDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".cache":       true,
		"dist":         true,
		"build":        true,
		"target":       true,
		".next":        true,
		"__pycache__":  true,
		".venv":        true,
		"Library":      true,
	}

	seen := make(map[string]bool)
	var found []protocol.CheckoutInfo

	for _, root := range searchRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		canonRoot := canonicalPath(root)
		rootDepth := pathDepth(canonRoot)

		_ = filepath.WalkDir(canonRoot, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if p != canonRoot {
				name := d.Name()
				if skipDirs[name] || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				if pathDepth(p)-rootDepth > maxDepth {
					return filepath.SkipDir
				}
			}

			// Detect git repository or worktree via `.git` dir or `.git` file.
			if _, statErr := os.Stat(filepath.Join(p, ".git")); statErr == nil {
				ident, idErr := m.runner.CheckoutIdentity(ctx, p)
				if idErr == nil && !seen[ident.Path] {
					seen[ident.Path] = true
					if filterLower == "" ||
						strings.Contains(strings.ToLower(ident.RepoFullName), filterLower) ||
						strings.Contains(strings.ToLower(ident.RemoteURL), filterLower) ||
						strings.Contains(strings.ToLower(filepath.Base(ident.Path)), filterLower) {
						found = append(found, ident)
					}
				}
				// Don't descend inside a discovered git repo looking for nested checkouts.
				return filepath.SkipDir
			}
			return nil
		})
	}

	sort.Slice(found, func(i, j int) bool {
		return found[i].Path < found[j].Path
	})
	return found, ctx.Err()
}

func readArchiveTime(worktreePath string) *time.Time {
	raw, err := os.ReadFile(filepath.Join(worktreePath, archiveMarkerFile))
	if err != nil {
		return nil
	}
	var meta archiveMetadata
	if err := json.Unmarshal(raw, &meta); err != nil || meta.ArchivedAt.IsZero() {
		return nil
	}
	t := meta.ArchivedAt
	return &t
}

func dirDiskBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func pathDepth(p string) int {
	cleaned := filepath.Clean(p)
	if cleaned == "/" || cleaned == "." {
		return 0
	}
	return strings.Count(cleaned, string(filepath.Separator))
}
