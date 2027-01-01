package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const riftMarkerFile = ".rift"

// ErrRiftNotFound is returned when Rift worktrees are enabled or a Rift workspace
// operation requires the `rift` CLI, but the binary cannot be located.
var ErrRiftNotFound = errors.New("rift worktrees enabled, but rift CLI was not found (install with: npm install -g rift-snapshot)")

// ResolveRiftBinary locates the anomalyco/rift CLI binary.
//
// When explicit is non-empty, only that override is checked (allowing deterministic
// testing and explicit host configuration without falling back to PATH).
// Otherwise, exec.LookPath("rift") is tried first, followed by common user bin
// directories (~/.cargo/bin, ~/.bun/bin, /opt/homebrew/bin, /usr/local/bin, ~/.local/bin).
func ResolveRiftBinary(explicit string) (string, bool) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		if strings.ContainsRune(trimmed, filepath.Separator) || strings.Contains(trimmed, "/") {
			if isExecutableFile(trimmed) {
				return trimmed, true
			}
			return "", false
		}
		if p, err := exec.LookPath(trimmed); err == nil && p != "" {
			return p, true
		}
		return "", false
	}

	if p, err := exec.LookPath("rift"); err == nil && p != "" {
		return p, true
	}

	candidates := []string{
		"/opt/homebrew/bin/rift",
		"/usr/local/bin/rift",
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		candidates = append([]string{
			filepath.Join(home, ".cargo", "bin", "rift"),
			filepath.Join(home, ".bun", "bin", "rift"),
		}, append(candidates, filepath.Join(home, ".local", "bin", "rift"))...)
	}
	for _, cand := range candidates {
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func hasRiftMarker(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, riftMarkerFile))
	return err == nil
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func runRift(ctx context.Context, bin, dir string, args ...string) ([]byte, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = SafeEnv(nonInteractiveGitEnv(os.Environ(), nil))

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("rift %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("rift %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

func (m *WorktreeManager) ensureRift(
	ctx context.Context,
	ident protocol.CheckoutInfo,
	params EnsureWorktreeParams,
	parentDir, repoSlug, slug, branch, baseBranch string,
) (protocol.Worktree, error) {
	branch, err := validateGitRef("branch", branch)
	if err != nil {
		return protocol.Worktree{}, err
	}
	bin, ok := m.resolveRift()
	if !ok {
		return protocol.Worktree{}, ErrRiftNotFound
	}

	// Ensure the project root is registered with Rift (idempotent; restores .rift marker if missing).
	if _, _, err := runRift(ctx, bin, ident.Path, "init", "--here"); err != nil {
		return protocol.Worktree{}, err
	}

	stdout, _, err := runRift(ctx, bin, ident.Path, "create", "--name", slug, "--into", parentDir)
	if err != nil {
		return protocol.Worktree{}, err
	}

	createdRaw := lastNonEmptyLine(string(stdout))
	if createdRaw == "" {
		return protocol.Worktree{}, errors.New("rift create: returned empty workspace path")
	}
	createdPath := canonicalPath(resolveRelative(ident.Path, createdRaw))
	info, statErr := os.Stat(createdPath)
	if statErr != nil || !info.IsDir() {
		return protocol.Worktree{}, fmt.Errorf("rift create: workspace directory not found: %s", createdPath)
	}

	// Rift copies git repos in detached HEAD state while preserving index and working-tree changes.
	// Attach or create the requested branch at current HEAD without discarding working-tree state.
	_, branchExistsErr := m.runner.RunText(ctx, createdPath, PriorityInteractive, nil, "rev-parse", "--verify", "refs/heads/"+branch)
	checkoutFlag := "-b"
	if branchExistsErr == nil {
		checkoutFlag = "-B"
	}
	if _, _, err := m.runner.Run(ctx, createdPath, PriorityInteractive, nil, "checkout", checkoutFlag, branch); err != nil {
		return protocol.Worktree{}, err
	}

	wtIdent, err := m.runner.CheckoutIdentity(ctx, createdPath)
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
		ArchivedAt: m.readArchiveTime(ctx, wtIdent.Path),
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

func (m *WorktreeManager) listRiftWorktrees(ctx context.Context, ident protocol.CheckoutInfo, seen map[string]bool) []protocol.Worktree {
	bin, ok := m.resolveRift()
	if !ok {
		return nil
	}
	out, _, err := runRift(ctx, bin, ident.Path, "list")
	if err != nil {
		return nil
	}

	now := time.Now().UTC()
	var extra []protocol.Worktree
	for _, line := range strings.Split(string(out), "\n") {
		raw := strings.TrimSpace(line)
		if raw == "" {
			continue
		}
		p := canonicalPath(resolveRelative(ident.Path, raw))
		if seen[p] {
			continue
		}
		info, statErr := os.Stat(p)
		if statErr != nil || !info.IsDir() {
			continue
		}
		wtIdent, idErr := m.runner.CheckoutIdentity(ctx, p)
		if idErr != nil {
			continue
		}
		if seen[wtIdent.Path] {
			continue
		}
		seen[p] = true
		seen[wtIdent.Path] = true

		porcelain, _, _ := m.runner.Run(ctx, wtIdent.Path, PriorityBackground, nil, "status", "--porcelain=v1", "-z")
		modTime := info.ModTime().UTC()
		if modTime.IsZero() {
			modTime = now
		}
		extra = append(extra, protocol.Worktree{
			ID:         "wt_" + sanitizePathToken(filepath.Base(wtIdent.Path)),
			Name:       filepath.Base(wtIdent.Path),
			Path:       wtIdent.Path,
			RepoPath:   ident.Path,
			Branch:     wtIdent.Branch,
			HeadSHA:    wtIdent.HeadSHA,
			Dirty:      len(porcelain) > 0,
			DiskBytes:  dirDiskBytes(wtIdent.Path),
			ArchivedAt: m.readArchiveTime(ctx, wtIdent.Path),
			CreatedAt:  modTime,
			UpdatedAt:  modTime,
		})
	}
	return extra
}

func (m *WorktreeManager) deleteRiftWorkspace(ctx context.Context, repoPath, canonWT string, force bool) error {
	canonWT, err := validateGitArg("worktree path", canonWT)
	if err != nil {
		return err
	}
	bin, ok := m.resolveRift()
	if !ok {
		if !force {
			return ErrRiftNotFound
		}
		// If this ends half way, the rest can still be told from anybody else's folder.
		if err := m.noteDeletion(canonWT); err != nil {
			return err
		}
		if err := endCheckout(canonWT); err != nil {
			if wasMadeHere(canonWT) { // It can be deleted as before.
				_ = os.Remove(m.deletionPath(canonWT))
			}
			return err
		}
		return os.RemoveAll(canonWT)
	}
	if _, _, err := runRift(ctx, bin, repoPath, "remove", canonWT); err != nil {
		return err
	}
	_ = os.Remove(m.archiveMetadataPath(canonWT))
	return nil
}
