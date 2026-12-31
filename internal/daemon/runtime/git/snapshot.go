package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	// MaxUntrackedFileBytes skips individual untracked files larger than 8 MiB.
	MaxUntrackedFileBytes int64 = 8 << 20
	// MaxUntrackedFiles caps the number of untracked files hashed into a snapshot.
	MaxUntrackedFiles = 10_000
	// MaxUntrackedTotalBytes caps total untracked bytes hashed into a snapshot (256 MiB).
	MaxUntrackedTotalBytes int64 = 256 << 20

	// MaxDiffTotalBytes caps aggregate unified patch size across all files (3 MiB).
	MaxDiffTotalBytes = 3 << 20
	// MaxDiffFileBytes caps unified patch size for a single file (2 MiB).
	MaxDiffFileBytes = 2 << 20

	// DefaultSnapshotTimeout caps snapshot capture duration.
	DefaultSnapshotTimeout = 120 * time.Second
)

// SnapshotManager captures isolated turn snapshots into private
// `{dataDir}/snapshots/<threadID>/<id>/objects` stores using GIT_OBJECT_DIRECTORY
// and GIT_ALTERNATE_OBJECT_DIRECTORIES so the user's `.git/objects` and `.git/index`
// are never mutated.
type SnapshotManager struct {
	runner  *Runner
	dataDir string

	maxUntrackedFileBytes  int64
	maxUntrackedFiles      int
	maxUntrackedTotalBytes int64
	maxDiffTotalBytes      int
	maxDiffFileBytes       int
	maxRollbackBytes       int64
	timeout                time.Duration
}

// SnapshotOption configures a SnapshotManager.
type SnapshotOption func(*SnapshotManager)

// WithUntrackedCaps overrides the untracked file caps (useful in tests).
func WithUntrackedCaps(maxFileBytes int64, maxFiles int, maxTotalBytes int64) SnapshotOption {
	return func(m *SnapshotManager) {
		if maxFileBytes > 0 {
			m.maxUntrackedFileBytes = maxFileBytes
		}
		if maxFiles > 0 {
			m.maxUntrackedFiles = maxFiles
		}
		if maxTotalBytes > 0 {
			m.maxUntrackedTotalBytes = maxTotalBytes
		}
	}
}

// WithDiffCaps overrides the unified diff byte caps (useful in tests).
func WithDiffCaps(maxTotalBytes, maxFileBytes int) SnapshotOption {
	return func(m *SnapshotManager) {
		if maxTotalBytes > 0 {
			m.maxDiffTotalBytes = maxTotalBytes
		}
		if maxFileBytes > 0 {
			m.maxDiffFileBytes = maxFileBytes
		}
	}
}

// WithSnapshotTimeout overrides the default 120s snapshot timeout.
func WithSnapshotTimeout(d time.Duration) SnapshotOption {
	return func(m *SnapshotManager) {
		if d > 0 {
			m.timeout = d
		}
	}
}

// NewSnapshotManager creates a SnapshotManager rooted under dataDir.
func NewSnapshotManager(runner *Runner, dataDir string, opts ...SnapshotOption) *SnapshotManager {
	if runner == nil {
		runner = NewRunner()
	}
	m := &SnapshotManager{
		runner:                 runner,
		dataDir:                dataDir,
		maxUntrackedFileBytes:  MaxUntrackedFileBytes,
		maxUntrackedFiles:      MaxUntrackedFiles,
		maxUntrackedTotalBytes: MaxUntrackedTotalBytes,
		maxDiffTotalBytes:      MaxDiffTotalBytes,
		maxDiffFileBytes:       MaxDiffFileBytes,
		maxRollbackBytes:       MaxRollbackCopyBytes,
		timeout:                DefaultSnapshotTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// CaptureParams identifies the thread, run, turn, and worktree to snapshot.
type CaptureParams struct {
	SnapshotID   string
	ThreadID     string
	RunID        string
	TurnIndex    int
	WorktreePath string
	Priority     Priority
}

// SnapshotResult describes a captured turn snapshot.
type SnapshotResult struct {
	Checkpoint       protocol.Checkpoint
	CleanFastPath    bool
	SkippedUntracked int
}

// ManifestEntry describes one changed path in a tree-to-tree manifest.
type ManifestEntry struct {
	Path      string `json:"path"`
	OldPath   string `json:"oldPath,omitempty"`
	Status    string `json:"status"` // "added" | "modified" | "deleted" | "renamed" | "copied"
	OldMode   string `json:"oldMode,omitempty"`
	NewMode   string `json:"newMode,omitempty"`
	OldOID    string `json:"oldOid,omitempty"`
	NewOID    string `json:"newOid,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// TreeDiffBundle combines manifest, unified patches, diff stats, and a
// deterministic SHA-256 digest for change deduplication.
type TreeDiffBundle struct {
	Diff     protocol.GitDiffResult
	Manifest []ManifestEntry
	Digest   string
}

// Capture creates an isolated shadow snapshot of WorktreePath without mutating
// the repository's `.git/objects` or `.git/index`.
func (m *SnapshotManager) Capture(ctx context.Context, params CaptureParams) (SnapshotResult, error) {
	if strings.TrimSpace(params.WorktreePath) == "" {
		return SnapshotResult{}, errors.New("git snapshot: worktreePath is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snapCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	prio := params.Priority
	if prio != PriorityInteractive {
		prio = PriorityBackground
	}

	ident, err := m.runner.CheckoutIdentity(snapCtx, params.WorktreePath)
	if err != nil {
		return SnapshotResult{}, err
	}

	snapID := sanitizePathToken(params.SnapshotID)
	if snapID == "" {
		snapID = "snap_" + uuid.NewString()
	}
	threadTok := sanitizePathToken(params.ThreadID)
	if threadTok == "" {
		threadTok = "default"
	}

	// Fast path: if working tree is clean and HEAD exists, resolve HEAD^{tree} directly.
	if headSHA, treeSHA, ok := m.resolveCleanHead(snapCtx, ident.Path, prio); ok {
		cp := protocol.Checkpoint{
			ID:        snapID,
			ThreadID:  params.ThreadID,
			RunID:     params.RunID,
			TurnIndex: params.TurnIndex,
			TreeSHA:   treeSHA,
			BaseSHA:   headSHA,
			Stats:     &protocol.DiffStat{},
			CreatedAt: time.Now().UTC(),
		}
		return SnapshotResult{
			Checkpoint:    cp,
			CleanFastPath: true,
		}, nil
	}

	baseSHA := ident.HeadSHA
	if baseSHA == "" {
		baseSHA = EmptyTreeSHA
	}

	// Allocate private shadow object store & temp index under {dataDir}/snapshots/<thread>/<id>/.
	snapRoot := filepath.Join(m.dataDir, "snapshots", threadTok, snapID)
	objectsDir := filepath.Join(snapRoot, "objects")
	if err := os.MkdirAll(objectsDir, 0o700); err != nil {
		return SnapshotResult{}, fmt.Errorf("git snapshot: mkdir objects: %w", err)
	}
	tempIndex := filepath.Join(snapRoot, "index")
	_ = os.Remove(tempIndex)
	defer os.Remove(tempIndex)

	realObjectsDir := filepath.Join(ident.CommonGitDir, "objects")
	env := map[string]string{
		"GIT_OBJECT_DIRECTORY":             objectsDir,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": realObjectsDir,
		"GIT_INDEX_FILE":                   tempIndex,
	}

	_, rel, err := m.runner.dataDirOfRepo(snapCtx, ident.Path)
	if err != nil {
		_ = os.RemoveAll(snapRoot)
		return SnapshotResult{}, err
	}
	outside := withoutDataDir(rel)

	// Seed temp index from HEAD (or empty tree on unborn repo).
	if ident.HeadSHA != "" {
		if _, _, err := m.runner.Run(snapCtx, ident.Path, prio, env, "read-tree", ident.HeadSHA); err != nil {
			_ = os.RemoveAll(snapRoot)
			return SnapshotResult{}, fmt.Errorf("git snapshot: read-tree HEAD: %w", err)
		}
	}

	if rel != "" && ident.HeadSHA != "" { // HEAD may have the data folder.
		if _, _, err := m.runner.Run(snapCtx, ident.Path, prio, env, "rm", "-r", "-q", "-f", "--cached", "--ignore-unmatch", "--", onlyDataDir(rel)); err != nil {
			_ = os.RemoveAll(snapRoot)
			return SnapshotResult{}, fmt.Errorf("git snapshot: leave out the data folder: %w", err)
		}
	}

	// Stage tracked modifications and deletions into the isolated temp index.
	if ident.HeadSHA != "" {
		if _, _, err := m.runner.Run(snapCtx, ident.Path, prio, env, append([]string{"add", "-u"}, outside...)...); err != nil {
			_ = os.RemoveAll(snapRoot)
			return SnapshotResult{}, fmt.Errorf("git snapshot: add -u: %w", err)
		}
	}

	// Enumerate untracked non-ignored files and enforce caps before hashing into shadow objects.
	untrackedOut, _, err := m.runner.Run(snapCtx, ident.Path, prio, env, append([]string{
		"-c", "core.quotepath=false",
		"ls-files", "--others", "--exclude-standard", "-z",
	}, outside...)...)
	if err != nil {
		_ = os.RemoveAll(snapRoot)
		return SnapshotResult{}, fmt.Errorf("git snapshot: ls-files others: %w", err)
	}

	var toAdd bytes.Buffer
	var totalUntrackedBytes int64
	addedFiles := 0
	skippedUntracked := 0

	for _, rawRel := range bytes.Split(untrackedOut, []byte{0}) {
		if len(rawRel) == 0 {
			continue
		}
		rel := string(rawRel)
		abs := filepath.Join(ident.Path, filepath.FromSlash(rel))
		info, statErr := os.Lstat(abs)
		if statErr != nil {
			skippedUntracked++
			continue
		}
		mode := info.Mode()
		// Skip special files (FIFOs, sockets, devices) and directories.
		if !mode.IsRegular() && mode&os.ModeSymlink == 0 {
			skippedUntracked++
			continue
		}
		sz := info.Size()
		if sz > m.maxUntrackedFileBytes || addedFiles >= m.maxUntrackedFiles || totalUntrackedBytes+sz > m.maxUntrackedTotalBytes {
			skippedUntracked++
			continue
		}
		addedFiles++
		totalUntrackedBytes += sz
		toAdd.WriteString(rel)
		toAdd.WriteByte(0)
	}

	if addedFiles > 0 {
		if _, _, err := m.runner.RunWithStdin(snapCtx, ident.Path, prio, env, &toAdd,
			"update-index", "--add", "-z", "--stdin",
		); err != nil {
			_ = os.RemoveAll(snapRoot)
			return SnapshotResult{}, fmt.Errorf("git snapshot: update-index untracked: %w", err)
		}
	}

	treeSHA, err := m.runner.RunText(snapCtx, ident.Path, prio, env, "write-tree")
	if err != nil {
		_ = os.RemoveAll(snapRoot)
		return SnapshotResult{}, fmt.Errorf("git snapshot: write-tree: %w", err)
	}

	if m.runner.DataDir() != "" {
		if err := os.WriteFile(filepath.Join(snapRoot, withoutDataDirFile), nil, 0o600); err != nil {
			_ = os.RemoveAll(snapRoot)
			return SnapshotResult{}, fmt.Errorf("git snapshot: %w", err)
		}
	}

	// Compute diff stats against baseSHA using our isolated object dir + real alternates.
	numArgs := append(DeterministicDiffTreePrefix(), "-r", "--numstat", "-z", baseSHA, treeSHA)
	numArgs = append(numArgs, outside...)
	numOut, _, statErr := m.runner.Run(snapCtx, ident.Path, prio, map[string]string{
		"GIT_OBJECT_DIRECTORY":             objectsDir,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": realObjectsDir,
	}, numArgs...)
	var diffStat protocol.DiffStat
	if statErr == nil {
		diffStat = parseNumstatZ(numOut)
	}

	cp := protocol.Checkpoint{
		ID:        snapID,
		ThreadID:  params.ThreadID,
		RunID:     params.RunID,
		TurnIndex: params.TurnIndex,
		TreeSHA:   treeSHA,
		BaseSHA:   baseSHA,
		StorePath: objectsDir,
		Stats:     &diffStat,
		CreatedAt: time.Now().UTC(),
	}

	return SnapshotResult{
		Checkpoint:       cp,
		CleanFastPath:    false,
		SkippedUntracked: skippedUntracked,
	}, nil
}

// resolveCleanHead checks whether dir has a clean working tree with a valid HEAD.
// If clean, returns (headSHA, headTreeSHA, true) with zero file hashing.
func (m *SnapshotManager) resolveCleanHead(ctx context.Context, repoPath string, prio Priority) (headSHA, treeSHA string, ok bool) {
	place, rel, err := m.runner.dataDirOfRepo(ctx, repoPath)
	if err != nil {
		return "", "", false
	}
	statusOut, _, err := m.runner.Run(ctx, repoPath, prio, nil, append([]string{"status", "--porcelain=v1", "-z"}, withoutDataDir(rel)...)...)
	if err != nil || len(statusOut) != 0 {
		return "", "", false
	}
	headSHA, err = m.runner.RunText(ctx, repoPath, prio, nil, "rev-parse", "--verify", "HEAD")
	if err != nil || headSHA == "" {
		return "", "", false
	}
	treeSHA, err = m.runner.RunText(ctx, repoPath, prio, nil, "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil || treeSHA == "" {
		return "", "", false
	}
	if rel != "" { // A snapshot hasn't got the data folder, also if HEAD has.
		if has, err := m.runner.dataDirInTree(ctx, nil, place, rel, treeSHA); err != nil || len(has) > 0 {
			return "", "", false
		}
	}
	return headSHA, treeSHA, true
}

// DiffTrees generates both a file manifest and deterministic unified patches
// between any two tree or commit SHAs (including trees living in isolated
// shadow object directories listed in objectDirs).
func (m *SnapshotManager) DiffTrees(ctx context.Context, worktreePath string, objectDirs []string, fromSHA, toSHA, pathFilter string) (TreeDiffBundle, error) {
	fromSHA, err := validateGitArgOrDefault("fromSHA", fromSHA, EmptyTreeSHA)
	if err != nil {
		return TreeDiffBundle{}, err
	}
	toSHA, err = validateGitArgOrDefault("toSHA", toSHA, EmptyTreeSHA)
	if err != nil {
		return TreeDiffBundle{}, err
	}
	if strings.ContainsRune(pathFilter, 0) {
		return TreeDiffBundle{}, fmt.Errorf("%w: pathFilter contains NUL byte", ErrInvalidGitArg)
	}
	ident, err := m.runner.CheckoutIdentity(ctx, worktreePath)
	if err != nil {
		return TreeDiffBundle{}, err
	}

	env := buildAlternateObjectEnv(ident.CommonGitDir, objectDirs)
	_, rel, err := m.runner.dataDirOfRepo(ctx, ident.Path)
	if err != nil {
		return TreeDiffBundle{}, err
	}
	only := []string{"--"}
	if strings.TrimSpace(pathFilter) != "" {
		only = withoutDataDir(rel, pathFilter)
	} else if rel != "" {
		only = withoutDataDir(rel)
	}

	// 1. Raw manifest (modes, OIDs, status).
	rawArgs := append(DeterministicDiffTreePrefix(), "-r", "--raw", "-z", fromSHA, toSHA)
	rawArgs = append(rawArgs, only...)
	rawOut, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, env, rawArgs...)
	if err != nil {
		return TreeDiffBundle{}, err
	}
	manifest := parseRawDiffTreeZ(rawOut)

	// 2. Numstat to populate per-entry additions/deletions/binary flags.
	numArgs := append(DeterministicDiffTreePrefix(), "-r", "--numstat", "-z", fromSHA, toSHA)
	numArgs = append(numArgs, only...)
	if numOut, _, numErr := m.runner.Run(ctx, ident.Path, PriorityInteractive, env, numArgs...); numErr == nil {
		applyNumstatToManifest(manifest, numOut)
	}

	// 3. Deterministic unified patches bounded by MaxDiffTotalBytes & MaxDiffFileBytes.
	diffArgs := append(DeterministicDiffPrefix(), "--unified=3", fromSHA, toSHA)
	diffArgs = append(diffArgs, only...)
	patchOut, _, err := m.runner.Run(ctx, ident.Path, PriorityInteractive, env, diffArgs...)
	if err != nil {
		return TreeDiffBundle{}, err
	}

	files, stat := parseUnifiedDiff(string(patchOut), m.maxDiffTotalBytes, m.maxDiffFileBytes)

	sum := sha256.Sum256(patchOut)
	return TreeDiffBundle{
		Diff: protocol.GitDiffResult{
			Top:      filepath.ToSlash(ident.Path),
			Folder:   folderIn(ident.Path, worktreePath),
			Scope:    protocol.DiffScopeTurn,
			FromSHA:  fromSHA,
			ToSHA:    toSHA,
			Files:    files,
			DiffStat: stat,
		},
		Manifest: manifest,
		Digest:   hex.EncodeToString(sum[:]),
	}, nil
}

// GCSnapshot deletes a single private shadow snapshot directory.
func (m *SnapshotManager) GCSnapshot(threadID, snapshotID string) error {
	threadTok := sanitizePathToken(threadID)
	snapTok := sanitizePathToken(snapshotID)
	if threadTok == "" || snapTok == "" {
		return errors.New("git snapshot: threadID and snapshotID are required")
	}
	target := filepath.Join(m.dataDir, "snapshots", threadTok, snapTok)
	return os.RemoveAll(target)
}

// GCThread deletes all private shadow snapshots belonging to threadID.
func (m *SnapshotManager) GCThread(threadID string) error {
	threadTok := sanitizePathToken(threadID)
	if threadTok == "" {
		return errors.New("git snapshot: threadID is required")
	}
	target := filepath.Join(m.dataDir, "snapshots", threadTok)
	return os.RemoveAll(target)
}

// GCBefore removes all private shadow snapshot directories whose modtime is
// strictly older than cutoff, returning how many snapshot directories were removed.
func (m *SnapshotManager) GCBefore(cutoff time.Time) (int, error) {
	base := filepath.Join(m.dataDir, "snapshots")
	threadDirs, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, td := range threadDirs {
		if !td.IsDir() {
			continue
		}
		threadPath := filepath.Join(base, td.Name())
		snaps, err := os.ReadDir(threadPath)
		if err != nil {
			continue
		}
		for _, sd := range snaps {
			if !sd.IsDir() {
				continue
			}
			snapPath := filepath.Join(threadPath, sd.Name())
			info, err := sd.Info()
			if err != nil {
				continue
			}
			if info.ModTime().Before(cutoff) {
				if err := os.RemoveAll(snapPath); err == nil {
					removed++
				}
			}
		}
		// Prune empty thread snapshot directory.
		if remaining, err := os.ReadDir(threadPath); err == nil && len(remaining) == 0 {
			_ = os.Remove(threadPath)
		}
	}
	return removed, nil
}

func buildAlternateObjectEnv(commonGitDir string, extraDirs []string) map[string]string {
	seen := make(map[string]bool)
	var alts []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if seen[clean] {
			return
		}
		seen[clean] = true
		alts = append(alts, clean)
	}
	for _, d := range extraDirs {
		addDir(d)
	}
	// Real repo objects are already read by git as default GIT_OBJECT_DIRECTORY,
	// so extra shadow stores are attached via GIT_ALTERNATE_OBJECT_DIRECTORIES.
	if len(alts) == 0 {
		return nil
	}
	// Also append real objects if caller passed a shadow dir as primary elsewhere.
	addDir(filepath.Join(commonGitDir, "objects"))
	return map[string]string{
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": strings.Join(alts, string(os.PathListSeparator)),
	}
}

func parseRawDiffTreeZ(raw []byte) []ManifestEntry {
	parts := bytes.Split(raw, []byte{0})
	var out []ManifestEntry
	for i := 0; i < len(parts); i++ {
		meta := string(parts[i])
		if !strings.HasPrefix(meta, ":") {
			continue
		}
		// Format: :<oldMode> <newMode> <oldOid> <newOid> <status>
		fields := strings.Fields(strings.TrimPrefix(meta, ":"))
		if len(fields) < 5 {
			continue
		}
		statusCode := fields[4]
		entry := ManifestEntry{
			OldMode: fields[0],
			NewMode: fields[1],
			OldOID:  fields[2],
			NewOID:  fields[3],
		}
		switch {
		case strings.HasPrefix(statusCode, "A"):
			entry.Status = "added"
			if i+1 < len(parts) {
				i++
				entry.Path = string(parts[i])
			}
		case strings.HasPrefix(statusCode, "D"):
			entry.Status = "deleted"
			if i+1 < len(parts) {
				i++
				entry.Path = string(parts[i])
			}
		case strings.HasPrefix(statusCode, "R"):
			entry.Status = "renamed"
			if i+2 < len(parts) {
				entry.OldPath = string(parts[i+1])
				entry.Path = string(parts[i+2])
				i += 2
			}
		case strings.HasPrefix(statusCode, "C"):
			entry.Status = "copied"
			if i+2 < len(parts) {
				entry.OldPath = string(parts[i+1])
				entry.Path = string(parts[i+2])
				i += 2
			}
		default:
			entry.Status = "modified"
			if i+1 < len(parts) {
				i++
				entry.Path = string(parts[i])
			}
		}
		if entry.Path != "" {
			out = append(out, entry)
		}
	}
	return out
}

func applyNumstatToManifest(manifest []ManifestEntry, raw []byte) {
	byPath := make(map[string]int, len(manifest))
	for i := range manifest {
		byPath[manifest[i].Path] = i
	}
	records := bytes.Split(raw, []byte{0})
	for i := 0; i < len(records); i++ {
		rec := string(records[i])
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		p := parts[2]
		if p == "" && i+2 < len(records) {
			// Rename record: old\0new\0
			p = string(records[i+2])
			i += 2
		}
		idx, ok := byPath[p]
		if !ok {
			continue
		}
		if parts[0] == "-" || parts[1] == "-" {
			manifest[idx].Binary = true
			continue
		}
		if a, err := strconv.Atoi(parts[0]); err == nil {
			manifest[idx].Additions = a
		}
		if d, err := strconv.Atoi(parts[1]); err == nil {
			manifest[idx].Deletions = d
		}
	}
}

func sanitizePathToken(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if len(res) > 80 {
		res = res[:80]
	}
	return res
}
