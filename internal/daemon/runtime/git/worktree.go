package git

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const archiveMarkerFile = ".nova-worktree-archived.json"

type archiveMetadata struct {
	ArchivedAt time.Time `json:"archivedAt,omitempty"`
	RestoredAt time.Time `json:"restoredAt,omitempty"`
}

// WorktreeManager manages Nova worktrees under `{dataDir}/worktrees/<repo>/<slug>`
// and projectless scratch workspaces under `{dataDir}/scratch/<id>`.
type WorktreeManager struct {
	runner       *Runner
	dataDir      string
	worktreesDir string

	mu            sync.RWMutex
	useRift       bool
	riftBin       string
	riftInstaller *RiftInstaller
	branchPrefix  string // the user's own, or "" for the usual one
	folder        string // the user's own for new worktrees, or "" for worktreesDir
	github        *PullsClient

	foldersMu sync.Mutex // around changing the list of folders
	names     sync.Map   // locks by repository and name, see lockName

	// installCh serializes InstallRift calls; a buffered slot is the held lock.
	installCh chan struct{}
}

// SetGitHub has GitHub asked for repositories that were renamed.
func (m *WorktreeManager) SetGitHub(c *PullsClient) {
	m.mu.Lock()
	m.github = c
	m.mu.Unlock()
}

// SetUseRift toggles whether Ensure creates copy-on-write workspaces via anomalyco/rift
// instead of `git worktree add`. Safe for concurrent calls from live Settings updates.
func (m *WorktreeManager) SetUseRift(enabled bool) {
	m.mu.Lock()
	m.useRift = enabled
	m.mu.Unlock()
}

// usualBranchPrefix begins the branches of worktrees that nobody has named.
const usualBranchPrefix = "glitched-nova/"

// SetBranchPrefix has new worktrees' branches begin with prefix, or as usual
// for "". One that git could make no branch of is left out.
func (m *WorktreeManager) SetBranchPrefix(prefix string) {
	if protocol.CheckBranchPrefix(prefix) != nil {
		prefix = ""
	}
	m.mu.Lock()
	m.branchPrefix = prefix
	m.mu.Unlock()
}

// newBranch names the branch of a new worktree in repo. Where a branch is in
// the way of the user's prefix, as "ada" is of "ada/fix", the usual one is
// taken.
func (m *WorktreeManager) newBranch(ctx context.Context, repo, slug string) string {
	m.mu.RLock()
	prefix := m.branchPrefix
	m.mu.RUnlock()
	if prefix == "" {
		return usualBranchPrefix + slug
	}
	branch := prefix + slug
	for at, r := range branch {
		if r != '/' {
			continue
		}
		if _, err := m.runner.RunText(ctx, repo, PriorityInteractive, nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch[:at]); err == nil {
			return usualBranchPrefix + slug
		}
	}
	return branch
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

// SetRiftInstaller overrides how InstallRift downloads and verifies the rift CLI
// (nil restores the GitHub release defaults).
func (m *WorktreeManager) SetRiftInstaller(in *RiftInstaller) {
	m.mu.Lock()
	m.riftInstaller = in
	m.mu.Unlock()
}

// resolveRift checks an explicit override alone; otherwise PATH and common bin
// directories, then the Nova-managed copy installed by InstallRift.
func (m *WorktreeManager) resolveRift() (string, bool) {
	m.mu.RLock()
	explicit := m.riftBin
	m.mu.RUnlock()
	if explicit != "" {
		return ResolveRiftBinary(explicit)
	}
	if bin, ok := ResolveRiftBinary(""); ok {
		return bin, true
	}
	if managed := m.managedRiftPath(); managed != "" && isExecutableFile(managed) {
		return managed, true
	}
	return "", false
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
		installCh:    make(chan struct{}, 1),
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
	// NoRift bypasses Rift workspace cloning and forces a clean native git
	// worktree checked out at BaseBranch (required for fresh subagents).
	NoRift bool
	// New asks for a worktree that no thread has had, whatever the name.
	New bool
	// Pull has the worktree start at the head of a pull request. PullRemote is
	// the remote that has it, if known.
	Pull       *protocol.PullHead
	PullRemote string
}

func (m *WorktreeManager) hasBranch(ctx context.Context, repo, branch string) bool {
	_, err := m.runner.RunText(ctx, repo, PriorityInteractive, nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// remoteOf names the remote of dir for the GitHub repository repo.
func (r *Runner) remoteOf(ctx context.Context, dir, repo string) (string, error) {
	out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "remote")
	if err != nil {
		return "", err
	}
	for _, name := range strings.Fields(out) {
		if url, err := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", "remote."+name+".url"); err == nil && strings.EqualFold(parseRepoFullName(url), repo) {
			return name, nil
		}
	}
	return "", fmt.Errorf("%s has no remote for %s", dir, repo)
}

// githubRepo returns the repository on github.com that git fetches from remote,
// or "". Only the first address of a remote counts. The user's settings can turn
// it into another one; if that is a mirror elsewhere, the address itself counts.
func (r *Runner) githubRepo(ctx context.Context, dir, remote string) string {
	used, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "remote", "get-url", remote)
	set, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "-z", "--get-all", "remote."+remote+".url")
	set, _, _ = strings.Cut(set, "\x00")
	for _, url := range []string{used, set} {
		if repo, ok := NormalizeGitHubShorthand(url); ok && strings.Contains(url, ":") { // A folder can look like a short name.
			return repo
		}
	}
	return ""
}

// RemoteOf returns the one of dirs that has a remote for the GitHub repository
// repo, the first if it can, and the name of the remote. A remote can have the
// name from before the repository was renamed, so if none has the one of now,
// GitHub is asked what theirs are called.
func (m *WorktreeManager) RemoteOf(ctx context.Context, repo string, dirs ...string) (dir, remote string, err error) {
	remote, notFound := m.runner.remoteOf(ctx, dirs[0], repo)
	if notFound == nil {
		return dirs[0], remote, nil
	}
	type place struct{ dir, remote, repo string }
	var places []place
	for _, dir := range dirs {
		out, _ := m.runner.RunText(ctx, dir, PriorityInteractive, nil, "remote")
		for _, name := range strings.Fields(out) {
			p := place{dir, name, m.runner.githubRepo(ctx, dir, name)}
			if p.repo == "" {
				continue
			}
			if strings.EqualFold(p.repo, repo) {
				return dir, name, nil
			}
			if !slices.ContainsFunc(places, func(o place) bool { return strings.EqualFold(o.repo, p.repo) }) {
				places = append(places, p)
			}
		}
	}
	m.mu.RLock()
	github := m.github
	m.mu.RUnlock()
	if github == nil {
		return "", "", notFound
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, p := range places {
		now, err := github.currentName(ctx, p.repo)
		if err != nil {
			notFound = fmt.Errorf("%w, and GitHub didn't say what %s is called now: %w", notFound, p.repo, err)
		} else if strings.EqualFold(now, repo) {
			return p.dir, p.remote, nil
		}
	}
	return "", "", notFound
}

// fetchPull gets the head of a pull request. It returns the pull request's own
// branch if a new worktree can have it. Otherwise, with the branch in a fork,
// checked out elsewhere or with other commits here, branch is empty and a new
// one starts at start.
func (m *WorktreeManager) fetchPull(ctx context.Context, repo, from string, pull protocol.PullHead) (branch, start string, err error) {
	if from == "" {
		if _, from, err = m.RemoteOf(ctx, pull.Repo, repo); err != nil {
			return "", "", err
		}
	}
	start = fmt.Sprintf("refs/nova/pull/%s/%d", from, pull.Number)
	fetch := func(ref, to string) error {
		_, err := m.runner.RunText(ctx, repo, PriorityInteractive, nil, "fetch", "--no-tags", "--no-write-fetch-head", from, "+"+ref+":"+to)
		return err
	}
	if err := fetch(fmt.Sprintf("refs/pull/%d/head", pull.Number), start); err != nil {
		return "", "", fmt.Errorf("fetch pull request #%d: %w", pull.Number, err)
	}
	if branch, err = validateGitRef("branch", pull.Branch); err != nil {
		return "", "", err
	}
	local, remote := "refs/heads/"+branch, "refs/remotes/"+from+"/"+branch
	if pull.Fork || fetch(local, remote) != nil {
		return "", start, nil
	}
	want, _ := m.runner.ResolveRev(ctx, repo, start)
	if got, err := m.runner.ResolveRev(ctx, repo, remote); err != nil || got != want {
		return "", start, nil
	}
	if m.hasBranch(ctx, repo, branch) {
		at, err := m.runner.RunText(ctx, repo, PriorityInteractive, nil, "for-each-ref", "--format=%(worktreepath)", local)
		if err == nil && strings.TrimSpace(at) == "" {
			_, err = m.runner.RunText(ctx, repo, PriorityInteractive, nil, "fetch", "--no-tags", "--no-write-fetch-head", ".", remote+":"+local)
		}
		if err != nil || strings.TrimSpace(at) != "" {
			return "", remote, nil
		}
	}
	return branch, remote, nil
}

// Ensure creates a managed git worktree under `<folder>/<repo>/<slug>`, or
// reuses the one that Nova has made, unless params.New is set. Beside anything
// else of that name, a new one is called `<slug>-2`.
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

	if params.New {
		slug = strings.TrimRight(slug, "-") // Where a long title was cut.
	}
	defer m.lockName(ident.CommonGitDir + "\x00" + slug)()
	known, err := m.knownWorktrees(ctx, ident.Path)
	if err != nil {
		return protocol.Worktree{}, err
	}
	start := ""
	if params.Pull != nil {
		// Pull requests of one branch can have different titles.
		defer m.lockName(ident.CommonGitDir + "\x00pull\x00" + params.Pull.Branch)()
		if params.Branch, start, err = m.fetchPull(ctx, ident.Path, params.PullRemote, *params.Pull); err != nil {
			return protocol.Worktree{}, err
		}
	}
	name, existing, err := m.findPlace(ident, known, repoSlug, slug)
	if err == nil && params.New && (existing != "" || name != slug || (params.Branch == "" && m.hasBranch(ctx, ident.Path, m.newBranch(ctx, ident.Path, slug)))) {
		// The lock is on the name, so the new one must be nobody else's. It is
		// short enough for sanitizePathToken to leave it whole.
		name, existing, err = m.findPlace(ident, known, repoSlug, slug[:min(len(slug), 70)]+"-"+uuid.NewString()[:8])
	}
	if err != nil {
		return protocol.Worktree{}, err
	}
	slug = name
	branch, err := validateGitRefOrDefault("branch", params.Branch, m.newBranch(ctx, ident.Path, slug))
	if err != nil {
		return protocol.Worktree{}, err
	}
	defaultBase := ident.DefaultBranch
	if defaultBase == "" {
		defaultBase = "HEAD"
	}
	baseBranch, err := validateGitRefOrDefault("baseBranch", params.BaseBranch, defaultBase)
	if err != nil {
		return protocol.Worktree{}, err
	}

	// Reuse the one that Nova has made. It stays where it is, also when new
	// ones go elsewhere now.
	if existing != "" {
		if existingIdent, idErr := m.runner.CheckoutIdentity(ctx, existing); idErr != nil {
			return protocol.Worktree{}, idErr
		} else {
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
				ArchivedAt: m.readArchiveTime(ctx, existingIdent.Path),
				CreatedAt:  now,
				UpdatedAt:  now,
			}, nil
		}
	}

	// Killing git halfway would leave a folder with half of the files, which the
	// next thread of this name would take for a worktree. So this goes on when
	// whoever asked for it has gone.
	ctx = context.WithoutCancel(ctx)

	parent, err := m.makeRepoFolder(repoSlug)
	if err != nil {
		return protocol.Worktree{}, err
	}
	targetPath, err := validateGitArg("worktree path", filepath.Join(parent, slug))
	if err != nil {
		return protocol.Worktree{}, err
	}
	if slices.Contains(known, targetPath) {
		// Somebody has thrown its folder away. Only this one is forgotten:
		// others may be on a disk that isn't connected.
		_, _, _ = m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "remove", "--force", "--", targetPath)
	}

	// Rift copies the checkout with all that is in it.
	_, private, err := m.runner.dataDirOfRepo(ctx, ident.Path)
	if err != nil {
		return protocol.Worktree{}, err
	}
	if m.UseRift() && !params.NoRift && params.Pull == nil && private == "" {
		wt, err := m.ensureRift(ctx, ident, params, parent, repoSlug, slug, branch, baseBranch)
		if err == nil {
			if err = markMade(ident.CommonGitDir, wt.Path); err != nil {
				_ = m.deleteRiftWorkspace(ctx, ident.Path, wt.Path, true)
				wt = protocol.Worktree{}
			}
		}
		return wt, err
	}

	// If branch already exists locally, attach to it; otherwise create `-b <branch> <baseBranch>`.
	_, branchExistsErr := m.runner.RunText(ctx, ident.Path, PriorityInteractive, nil, "rev-parse", "--verify", "refs/heads/"+branch)
	start = cmp.Or(start, baseBranch)
	if branchExistsErr == nil {
		start = "refs/heads/" + branch
	}
	if private != "" {
		if err := m.runner.refuseWorktree(ctx, ident.Path, start); err != nil {
			return protocol.Worktree{}, err
		}
	}
	if branchExistsErr == nil {
		if _, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "add", "--", targetPath, branch); err != nil {
			return protocol.Worktree{}, err
		}
	} else {
		if _, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "add", "-b", branch, "--", targetPath, start); err != nil {
			return protocol.Worktree{}, err
		}
	}

	wtIdent, err := m.runner.CheckoutIdentity(ctx, targetPath)
	if err == nil {
		err = markMade(ident.CommonGitDir, targetPath)
		_ = os.Remove(m.deletionPath(targetPath)) // of an earlier one here
	}
	if err != nil {
		_, _, _ = m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "worktree", "remove", "--force", "--", targetPath)
		if branchExistsErr != nil {
			_, _, _ = m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "branch", "-D", "--", branch)
		}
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
			ArchivedAt: m.readArchiveTime(ctx, wt.path),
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
// Archive metadata lives in Nova's data directory rather than inside the user's
// checkout, where it would otherwise appear as an untracked file and could be
// committed accidentally.
func (m *WorktreeManager) Archive(ctx context.Context, worktreePath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	canonWT := canonicalPath(worktreePath)
	info, err := os.Stat(canonWT)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("git worktree: path not found: %s", worktreePath)
	}
	meta := archiveMetadata{ArchivedAt: time.Now().UTC()}
	if err := m.writeArchiveMetadata(canonWT, meta); err != nil {
		return err
	}
	return nil
}

// Restore clears the archived state on a managed worktree without touching
// any legacy marker file inside the user's checkout.
func (m *WorktreeManager) Restore(ctx context.Context, worktreePath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	canonWT := canonicalPath(worktreePath)
	return m.writeArchiveMetadata(canonWT, archiveMetadata{RestoredAt: time.Now().UTC()})
}

// Delete removes a git worktree via `git worktree remove`, if Nova made it, and
// optionally deletes its local branch. If work would go that opts doesn't allow
// for, it does nothing and returns protocol.NewWorkLossNeedsConfirm.
func (m *WorktreeManager) Delete(ctx context.Context, repoPath, worktreePath string, opts DeleteOptions) error {
	force, deleteBranch := opts.Force, opts.DeleteBranch
	ident, err := m.runner.CheckoutIdentity(ctx, repoPath)
	if err != nil {
		return err
	}
	worktreePath, err = validateGitPath("worktree path", worktreePath)
	if err != nil {
		return err
	}
	canonWT, err := validateGitPath("worktree path", canonicalPath(worktreePath))
	if err != nil {
		return err
	}
	if canonWT == ident.Path {
		return errors.New("git worktree: refusing to delete primary repository checkout")
	}
	halfGone := false
	if isThere(canonWT) {
		made := wasMadeHere(canonWT)
		if halfGone = m.isHalfDeleted(canonWT); !made && !halfGone {
			return fmt.Errorf("git worktree: %s wasn't made by Nova, so it stays", canonWT)
		}
	} else if !force {
		for _, dir := range m.allWorktreeDirs() {
			if strings.HasPrefix(canonWT, dir+string(filepath.Separator)) && m.isAway(dir) {
				return awayError(dir)
			}
		}
	}

	forGood := opts.Force // a Rift copy that Rift can't move to its trash
	look := func(ctx context.Context) error {
		if opts.Force || opts.Unused {
			return nil
		}
		loss, err := m.WorkLoss(ctx, ident.Path, canonWT)
		if err != nil {
			return err
		}
		if loss.ID != "" && !slices.Contains(opts.Agreed, loss.ID) {
			return protocol.NewWorkLossNeedsConfirm(loss)
		}
		// Git still refuses if files have changed since the look, unless it has to be forced.
		forGood = loss.Trash == ""
		force = loss.ChangedCount > 0 || loss.Submodules || loss.Unchecked != ""
		return nil
	}

	if hasRiftMarker(canonWT) {
		if err := m.runner.folders.alone(ctx, canonWT, func(ctx context.Context) error {
			if err := look(ctx); err != nil { // Only here: nothing refuses what comes after it.
				return err
			}
			return m.deleteRiftWorkspace(ctx, ident.Path, canonWT, forGood)
		}); err != nil {
			return err
		}
		_ = os.Remove(m.archiveMetadataPath(canonWT))
		_ = os.Remove(m.deletionPath(canonWT))
		return nil
	}

	if err := look(ctx); err != nil {
		return err
	}

	var branchToDelete string
	if deleteBranch && !halfGone { // Git would look in the folders above for a repository.
		if wtIdent, idErr := m.runner.CheckoutIdentity(ctx, canonWT); idErr == nil {
			branchToDelete = wtIdent.Branch
		}
	}

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", canonWT)

	remove := func() error {
		return m.runner.folders.alone(ctx, canonWT, func(ctx context.Context) error {
			first := m.noteDeletion
			if halfGone {
				first = os.RemoveAll // Git may still have its entry, or else isGone is true.
			}
			if err := first(canonWT); err != nil {
				return err
			}
			_, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, args...)
			if wasMadeHere(canonWT) { // It can be deleted as before.
				_ = os.Remove(m.deletionPath(canonWT))
			}
			return err
		})
	}
	if err := remove(); err != nil && !m.isGone(ctx, ident.Path, canonWT) {
		if force || !m.legacyMarkerOnlyObstruction(ctx, canonWT) {
			return err
		}
		// Older Nova versions owned this exact metadata file. Atomically move
		// only that file aside and retry without --force, so git still protects
		// submodules and every real user change. The move preserves even a
		// maliciously replaced file until the retry succeeds.
		meta, raw, ok := readLegacyArchiveFile(canonWT)
		if !ok || meta.ArchivedAt.IsZero() {
			return err
		}
		markerPath := filepath.Join(canonWT, archiveMarkerFile)
		backupPath := filepath.Join(filepath.Dir(canonWT), ".nova-legacy-marker-"+uuid.NewString())
		if renameErr := os.Rename(markerPath, backupPath); renameErr != nil {
			return err
		}
		if retryErr := remove(); retryErr != nil {
			if _, statErr := os.Lstat(markerPath); os.IsNotExist(statErr) {
				_ = os.Rename(backupPath, markerPath)
			}
			return retryErr
		}
		if backupRaw, _, readOK := readRegularFileNoFollow(backupPath, maxArchiveMetadataBytes); readOK && bytes.Equal(backupRaw, raw) {
			_ = os.Remove(backupPath)
		}
	}
	_ = os.Remove(m.archiveMetadataPath(canonWT))
	_ = os.Remove(m.deletionPath(canonWT))

	if deleteBranch && branchToDelete != "" {
		validBranch, berr := validateGitRef("branch", branchToDelete)
		if berr != nil {
			return berr
		}
		flag := "-d" // It stays if commits would go: the user was told that they stay.
		if opts.Force {
			flag = "-D"
		}
		_, _, _ = m.runner.Run(ctx, ident.Path, PriorityInteractive, nil, "branch", flag, "--", validBranch)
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
	filterLower := strings.ToLower(protocol.WithoutLogin(strings.TrimSpace(repoFilter)))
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

func (m *WorktreeManager) archiveMetadataPath(worktreePath string) string {
	sum := sha256.Sum256([]byte(canonicalPath(worktreePath)))
	return filepath.Join(m.dataDir, "worktree-archives", hex.EncodeToString(sum[:])+".json")
}

func parseArchiveMetadata(raw []byte) (archiveMetadata, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return archiveMetadata{}, false
	}
	for key := range fields {
		if key != "archivedAt" && key != "restoredAt" {
			return archiveMetadata{}, false
		}
	}
	var meta archiveMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return archiveMetadata{}, false
	}
	if meta.ArchivedAt.IsZero() && meta.RestoredAt.IsZero() {
		return archiveMetadata{}, false
	}
	return meta, true
}

func archivedAtFromMetadata(meta archiveMetadata) *time.Time {
	if meta.ArchivedAt.IsZero() {
		return nil
	}
	if !meta.RestoredAt.IsZero() && !meta.ArchivedAt.After(meta.RestoredAt) {
		return nil
	}
	t := meta.ArchivedAt
	return &t
}

func (m *WorktreeManager) writeArchiveMetadata(worktreePath string, meta archiveMetadata) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	metaPath := m.archiveMetadataPath(worktreePath)
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(metaPath, raw, 0o600)
}

const maxArchiveMetadataBytes = 4 << 10

func readRegularFileNoFollow(path string, maxBytes int64) ([]byte, os.FileInfo, bool) {
	f, info, err := openRegularFileNoFollow(path)
	if err != nil || info.Size() > maxBytes {
		if f != nil {
			_ = f.Close()
		}
		return nil, nil, false
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	_ = f.Close()
	if readErr != nil || int64(len(raw)) > maxBytes {
		return nil, nil, false
	}
	return raw, info, true
}

func readLegacyArchiveFile(worktreePath string) (archiveMetadata, []byte, bool) {
	path := filepath.Join(worktreePath, archiveMarkerFile)
	raw, _, ok := readRegularFileNoFollow(path, maxArchiveMetadataBytes)
	if !ok {
		return archiveMetadata{}, nil, false
	}
	meta, ok := parseArchiveMetadata(raw)
	return meta, raw, ok
}

func readLegacyArchiveMetadata(worktreePath string) (archiveMetadata, bool) {
	meta, _, ok := readLegacyArchiveFile(worktreePath)
	return meta, ok
}

func (m *WorktreeManager) isKnownToGit(ctx context.Context, worktreePath, relPath string) bool {
	if _, _, err := m.runner.Run(ctx, worktreePath, PriorityBackground, nil, "ls-files", "--error-unmatch", "--", relPath); err == nil {
		return true
	}
	_, _, err := m.runner.Run(ctx, worktreePath, PriorityBackground, nil, "cat-file", "-e", "HEAD:"+relPath)
	return err == nil
}

func (m *WorktreeManager) legacyMarkerOnlyObstruction(ctx context.Context, worktreePath string) bool {
	meta, ok := readLegacyArchiveMetadata(worktreePath)
	if !ok || meta.ArchivedAt.IsZero() || m.isKnownToGit(ctx, worktreePath, archiveMarkerFile) {
		return false
	}
	porcelain, _, err := m.runner.Run(ctx, worktreePath, PriorityBackground, nil, "status", "--porcelain=v1", "-z")
	return err == nil && bytes.Equal(porcelain, []byte("?? "+archiveMarkerFile+"\x00"))
}

func (m *WorktreeManager) readArchiveTime(ctx context.Context, worktreePath string) *time.Time {
	canonWT := canonicalPath(worktreePath)
	raw, err := os.ReadFile(m.archiveMetadataPath(canonWT))
	if err == nil {
		meta, ok := parseArchiveMetadata(raw)
		if !ok {
			return nil
		}
		return archivedAtFromMetadata(meta)
	}
	if !os.IsNotExist(err) {
		return nil
	}
	// Nova used to keep archive metadata as an untracked file inside the
	// worktree. Read that state for compatibility, but never delete or hide
	// the file; files known to git are user content.
	if meta, ok := readLegacyArchiveMetadata(canonWT); ok && !m.isKnownToGit(ctx, canonWT, archiveMarkerFile) {
		return archivedAtFromMetadata(meta)
	}
	return nil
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
