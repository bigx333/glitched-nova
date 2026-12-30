// Package workspace provides path-jailed filesystem access, a shared headless
// FsWatchHub, bounded LRU file & content search, localhost listening port
// discovery, skills frontmatter discovery, local versioned Drive volumes,
// local Markdown memory files, and an MCP client host (stdio + HTTP/SSE).
package workspace

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// MaxTextReadBytes caps editable UTF-8 text reads (1 MiB).
	MaxTextReadBytes int64 = 1 << 20
	// MaxMediaReadBytes caps binary/media preview reads (8 MiB).
	MaxMediaReadBytes int64 = 8 << 20
)

// ClonesDirName is the folder of the daemon data directory where project.clone
// puts each repository, as {dataDir}/clones/<repo>, unless told otherwise.
const ClonesDirName = "clones"

var (
	ErrPathEscape     = errors.New("workspace fs: path escapes workspace root")
	ErrForbiddenPath  = errors.New("workspace fs: access to forbidden internal path is denied")
	ErrNotRegularFile = errors.New("workspace fs: target is not a regular file")
	ErrConflict       = errors.New("workspace fs: optimistic SHA conflict")
	ErrFileTooLarge   = errors.New("workspace fs: file exceeds maximum read size")
)

// ConflictError wraps ErrConflict with expected vs actual SHA-256 digests.
type ConflictError struct {
	Path        string
	ExpectedSHA string
	ActualSHA   string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("workspace fs: conflict writing %q (expected sha %s, actual %s)", e.Path, e.ExpectedSHA, e.ActualSHA)
}

func (e *ConflictError) Unwrap() error { return ErrConflict }

// FSOption configures a path-jailed FS instance.
type FSOption func(*FS)

// WithDataDir configures the daemon data directory so workspace FS operations
// refuse reads/writes inside the daemon's own state directory.
func WithDataDir(dir string) FSOption {
	return func(f *FS) {
		dir = strings.TrimSpace(dir)
		if dir != "" {
			f.dataDir = canonicalDataDir(dir)
		}
	}
}

// FS executes path-jailed workspace filesystem operations.
type FS struct {
	dataDir string
}

// NewFS constructs a path-jailed FS helper.
func NewFS(opts ...FSOption) *FS {
	f := &FS{}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	return f
}

// ResolvePath validates and resolves relPath inside rootPath using canonical
// EvalSymlinks containment checks. It rejects path escapes, `.git` / `GIT~1`
// metadata segments, UNC network paths, and the daemon data directory.
func (f *FS) ResolvePath(rootPath, relPath string, allowMissingLeaf bool) (string, error) {
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return "", err
	}
	if isUNCOrInvalid(relPath) || f.isInsideDataDir(canonRoot) {
		return "", ErrForbiddenPath
	}

	// Normalize relative path and validate every segment before touching disk.
	cleanedRel := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if strings.HasPrefix(cleanedRel, "/") {
		// Reject absolute relPath unless it cleanly starts with rootPath.
		return "", ErrPathEscape
	}
	if cleanedRel == "" || cleanedRel == "." {
		return canonRoot, nil
	}

	for _, seg := range strings.Split(cleanedRel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", ErrPathEscape
		}
		if isForbiddenSegment(seg) {
			return "", ErrForbiddenPath
		}
	}

	joined := filepath.Join(canonRoot, filepath.FromSlash(cleanedRel))
	if !isContained(canonRoot, joined) {
		return "", ErrPathEscape
	}
	if f.isInsideDataDir(joined) {
		return "", ErrForbiddenPath
	}

	resolved, err := evalSymlinksAllowMissing(joined, allowMissingLeaf)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)

	if !isContained(canonRoot, resolved) {
		return "", ErrPathEscape
	}

	// Re-check resolved relative segments after symlink dereferencing.
	relResolved, err := filepath.Rel(canonRoot, resolved)
	if err != nil || strings.HasPrefix(relResolved, "..") {
		return "", ErrPathEscape
	}
	if relResolved != "." {
		for _, seg := range strings.Split(filepath.ToSlash(relResolved), "/") {
			if isForbiddenSegment(seg) {
				return "", ErrForbiddenPath
			}
		}
	}

	if f.isInsideDataDir(resolved) {
		return "", ErrForbiddenPath
	}
	// A clone opens only as the project itself. From a root above the data
	// directory, one request could span several of them.
	if f.dataDir != "" && isContained(canonRoot, f.dataDir) {
		clones := filepath.Join(f.dataDir, ClonesDirName)
		if isContained(clones, joined) || isContained(clones, resolved) {
			return "", ErrForbiddenPath
		}
	}
	return resolved, nil
}

// resolveRoot makes the root of a request absolute and follows its links, as the
// data directory is, so that the guard compares like with like.
func resolveRoot(rootPath string) (string, error) {
	rootPath = strings.TrimSpace(rootPath)
	if rootPath == "" {
		return "", errors.New("workspace fs: rootPath is required")
	}
	if isUNCOrInvalid(rootPath) {
		return "", ErrForbiddenPath
	}
	abs, err := fromWorkingDir(rootPath)
	if err != nil {
		return "", fmt.Errorf("workspace fs: resolve root: %w", err)
	}
	canon, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("workspace fs: resolve root: %w", err)
	}
	return canon, nil
}

// fromWorkingDir makes p absolute. Unlike filepath.Abs it keeps each "..",
// which after a link leads to the parent of what it links to.
func fromWorkingDir(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	wd, err := os.Getwd()
	return wd + string(filepath.Separator) + p, err
}

// canonicalDataDir makes the data directory absolute and follows its links,
// also when it is not there yet.
func canonicalDataDir(dir string) string {
	if abs, err := fromWorkingDir(dir); err == nil {
		dir = abs
	}
	if resolved, err := evalSymlinksAllowMissing(dir, true); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

func (f *FS) isInsideDataDir(absPath string) bool {
	return isBlockedDataDir(f.dataDir, absPath)
}

func isBlockedDataDir(dataDir, absPath string) bool {
	if dataDir == "" || !isContained(dataDir, absPath) {
		return false
	}
	rel, err := filepath.Rel(normalizeForCompare(dataDir), normalizeForCompare(absPath))
	if err != nil {
		return true
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	// Allow paths strictly inside a specific scratch workspace: {dataDir}/scratch/<slug>/...
	if len(parts) >= 2 && parts[0] == "scratch" &&
		parts[1] != "" && parts[1] != "." && parts[1] != ".." {
		return false
	}
	// Allow paths strictly inside a specific cloned project: {dataDir}/clones/<repo>/...,
	// a project's own checkout. The folder of clones itself stays blocked, and so
	// does Git metadata, also when it is the root that a request names.
	if len(parts) >= 2 && parts[0] == ClonesDirName &&
		parts[1] != "" && parts[1] != "." && parts[1] != ".." {
		return slices.ContainsFunc(parts[1:], isForbiddenSegment)
	}
	// Allow paths strictly inside a specific managed worktree: {dataDir}/worktrees/<repo>/<slug>/...
	if len(parts) >= 3 && parts[0] == "worktrees" &&
		parts[1] != "" && parts[1] != "." && parts[1] != ".." &&
		parts[2] != "" && parts[2] != "." && parts[2] != ".." {
		return false
	}
	return true
}

func isUNCOrInvalid(p string) bool {
	if strings.ContainsRune(p, 0) {
		return true
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, `\\`) {
		return true
	}
	return false
}

// isForbiddenSegment rejects `.git`, NTFS 8.3 `GIT~1` (case-insensitive,
// ignoring trailing dots/spaces), and Windows alternate data stream colons.
func isForbiddenSegment(seg string) bool {
	if strings.Contains(seg, ":") {
		return true
	}
	trimmed := strings.TrimRight(seg, ". ")
	lower := strings.ToLower(trimmed)
	if lower == ".git" {
		return true
	}
	if strings.HasPrefix(lower, "git~") {
		suffix := lower[4:]
		if len(suffix) > 0 && isAllDigits(suffix) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func normalizeForCompare(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func isContained(root, target string) bool {
	root = normalizeForCompare(root)
	target = normalizeForCompare(target)
	if target == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(target, root)
	}
	return strings.HasPrefix(target, root+string(filepath.Separator))
}

func evalSymlinksAllowMissing(path string, allowMissing bool) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !allowMissing || !os.IsNotExist(err) {
		return "", err
	}
	// Walk upward until we find an existing ancestor, resolve its symlinks, then re-append missing tail.
	var missing []string
	cur := filepath.Clean(path)
	for {
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		if parent == cur {
			return "", err
		}
		missing = append(missing, base)
		if r, e := filepath.EvalSymlinks(parent); e == nil {
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, r)
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Join(parts...), nil
		}
		cur = parent
	}
}

func canonicalEval(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	return filepath.Clean(p)
}

// ListEntries lists files and directories under rootPath/relPath up to depth
// (depth <= 1 lists direct children). Hidden internal paths (.git, GIT~1, dataDir)
// are excluded.
func (f *FS) ListEntries(ctx context.Context, rootPath, relPath string, depth int) ([]protocol.FileEntry, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if depth <= 0 {
		depth = 1
	}
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return nil, err
	}

	startDir, err := f.ResolvePath(canonRoot, relPath, false)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(startDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace fs: %q is not a directory", relPath)
	}

	var entries []protocol.FileEntry
	var walk func(dir string, remDepth int) error
	walk = func(dir string, remDepth int) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, de := range dirEntries {
			name := de.Name()
			if isForbiddenSegment(name) {
				continue
			}
			abs := filepath.Join(dir, name)
			if f.isInsideDataDir(abs) {
				continue
			}
			// Do not follow symlinks escaping root or entering daemon internal data.
			if de.Type()&os.ModeSymlink != 0 {
				if resolved, err := filepath.EvalSymlinks(abs); err != nil || !isContained(canonRoot, resolved) || f.isInsideDataDir(resolved) {
					continue
				}
			}
			fi, err := de.Info()
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(canonRoot, abs)
			if err != nil {
				continue
			}
			entries = append(entries, protocol.FileEntry{
				Name:    name,
				Path:    filepath.ToSlash(rel),
				IsDir:   de.IsDir(),
				Size:    fi.Size(),
				Mode:    fi.Mode().String(),
				ModTime: fi.ModTime().UTC(),
			})
			if de.IsDir() && remDepth > 1 {
				_ = walk(abs, remDepth-1)
			}
		}
		return nil
	}

	if err := walk(startDir, depth); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

// Stat returns metadata for a single path inside rootPath.
func (f *FS) Stat(ctx context.Context, rootPath, relPath string) (protocol.FileEntry, error) {
	if ctx != nil && ctx.Err() != nil {
		return protocol.FileEntry{}, ctx.Err()
	}
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	abs, err := f.ResolvePath(canonRoot, relPath, false)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	rel, _ := filepath.Rel(canonRoot, abs)
	return protocol.FileEntry{
		Name:    fi.Name(),
		Path:    filepath.ToSlash(rel),
		IsDir:   fi.IsDir(),
		Size:    fi.Size(),
		Mode:    fi.Mode().String(),
		ModTime: fi.ModTime().UTC(),
	}, nil
}

// ReadFile safely opens and reads a regular file inside rootPath (using
// O_NOFOLLOW | O_NONBLOCK on Unix so FIFOs never hang), enforcing 1 MiB for
// text and 8 MiB for binary/media previews, and computing SHA-256.
func (f *FS) ReadFile(ctx context.Context, rootPath, relPath string, maxBytes int64) (protocol.FileContent, error) {
	if ctx != nil && ctx.Err() != nil {
		return protocol.FileContent{}, ctx.Err()
	}
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return protocol.FileContent{}, err
	}
	abs, err := f.ResolvePath(canonRoot, relPath, false)
	if err != nil {
		return protocol.FileContent{}, err
	}

	file, info, err := openRegularReadOnly(abs)
	if err != nil {
		return protocol.FileContent{}, err
	}
	defer file.Close()

	// Read up to MaxMediaReadBytes + 1 to detect truncation cleanly without OOM.
	readCap := MaxMediaReadBytes
	if maxBytes > 0 && maxBytes < readCap {
		readCap = maxBytes
	}
	data, err := io.ReadAll(io.LimitReader(file, readCap+1))
	if err != nil {
		return protocol.FileContent{}, fmt.Errorf("workspace fs: read %q: %w", relPath, err)
	}

	truncated := false
	if int64(len(data)) > readCap {
		data = data[:readCap]
		truncated = true
	}

	mimeType := detectMimeType(abs, data)
	isText := isTextContent(mimeType, data)

	textCap := MaxTextReadBytes
	if maxBytes > 0 && maxBytes < textCap {
		textCap = maxBytes
	}
	if isText && int64(len(data)) > textCap {
		data = data[:textCap]
		truncated = true
	}

	sum := sha256.Sum256(data)
	rel, _ := filepath.Rel(canonRoot, abs)

	res := protocol.FileContent{
		Path:      filepath.ToSlash(rel),
		MimeType:  mimeType,
		Size:      info.Size(),
		SHA256:    hex.EncodeToString(sum[:]),
		Truncated: truncated,
	}
	if isText {
		res.Kind = "text"
		res.Content = string(data)
		if len(data) > 0 {
			res.TotalLines = bytes.Count(data, []byte{'\n'}) + 1
			if data[len(data)-1] == '\n' {
				res.TotalLines--
			}
		}
	} else {
		res.Kind = "binary"
		res.Base64 = base64.StdEncoding.EncodeToString(data)
	}
	return res, nil
}

// CreateFile writes a new file, and fails with store.ErrAlreadyExists if there is one.
func (f *FS) CreateFile(ctx context.Context, rootPath, relPath, content string) (protocol.FSWriteResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return protocol.FSWriteResult{}, ctx.Err()
	}
	abs, err := f.ResolvePath(rootPath, relPath, true)
	if err != nil {
		return protocol.FSWriteResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return protocol.FSWriteResult{}, err
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return protocol.FSWriteResult{}, fmt.Errorf("%w: %s", store.ErrAlreadyExists, relPath)
	}
	if err != nil {
		return protocol.FSWriteResult{}, err
	}
	_, err = file.WriteString(content)
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(abs)
		return protocol.FSWriteResult{}, err
	}
	sum := sha256.Sum256([]byte(content))
	return protocol.FSWriteResult{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}, nil
}

// Open opens the regular file relPath for reading. No link leads out of
// rootPath, or to a file of the daemon.
func (f *FS) Open(rootPath, relPath string) (*os.File, os.FileInfo, error) {
	abs, err := f.ResolvePath(rootPath, relPath, false)
	if err != nil {
		return nil, nil, err
	}
	return openRegularReadOnly(abs)
}

// writing has the files that are being written, for every FS.
var writing pathLocks

// pathLocks is a lock for each path that is in use.
type pathLocks struct {
	mu   sync.Mutex
	held map[string]*pathLock
}

type pathLock struct {
	turn  chan struct{} // has room for one
	users int
}

// lock waits until no one else has path, or ctx ends, and returns what gives it back.
func (l *pathLocks) lock(ctx context.Context, path string) (unlock func(), err error) {
	path = strings.ToLower(path) // which can be the same file
	l.mu.Lock()
	if l.held == nil {
		l.held = make(map[string]*pathLock)
	}
	p := l.held[path]
	if p == nil {
		p = &pathLock{turn: make(chan struct{}, 1)}
		l.held[path] = p
	}
	p.users++
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if p.users--; p.users == 0 {
			delete(l.held, path)
		}
	}
	select {
	case p.turn <- struct{}{}:
		unlock = func() { <-p.turn; leave() }
	case <-ctx.Done():
		unlock = leave
	}
	if ctx.Err() != nil { // also if both came at once
		unlock()
		return nil, ctx.Err()
	}
	return unlock, nil
}

// WriteFile writes UTF-8 content to rootPath/relPath atomically, optionally
// enforcing an optimistic concurrency SHA-256 check (`expectedSHA` / `baseSha`).
func (f *FS) WriteFile(ctx context.Context, rootPath, relPath, content, expectedSHA string) (protocol.FSWriteResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return protocol.FSWriteResult{}, ctx.Err()
	}
	abs, err := f.ResolvePath(rootPath, relPath, true)
	if err != nil {
		return protocol.FSWriteResult{}, err
	}

	// Of two writes that began from the same version, the second must see the
	// first, so nothing comes between the check and the rename.
	unlock, err := writing.lock(cmp.Or(ctx, context.Background()), abs)
	if err != nil {
		return protocol.FSWriteResult{}, err
	}
	defer unlock()

	// Optimistic concurrency check against existing file SHA-256.
	if expectedSHA != "" {
		existingFile, _, openErr := openRegularReadOnly(abs)
		if openErr != nil {
			if os.IsNotExist(openErr) {
				return protocol.FSWriteResult{}, &ConflictError{
					Path:        relPath,
					ExpectedSHA: expectedSHA,
					ActualSHA:   "",
				}
			}
			return protocol.FSWriteResult{}, openErr
		}
		existingBytes, readErr := io.ReadAll(existingFile)
		_ = existingFile.Close()
		if readErr != nil {
			return protocol.FSWriteResult{}, readErr
		}
		curSum := sha256.Sum256(existingBytes)
		actual := hex.EncodeToString(curSum[:])
		if !strings.EqualFold(actual, expectedSHA) {
			return protocol.FSWriteResult{}, &ConflictError{
				Path:        relPath,
				ExpectedSHA: expectedSHA,
				ActualSHA:   actual,
			}
		}
	} else {
		// If file already exists, refuse overwriting a non-regular file (e.g., FIFO or symlink).
		if fi, statErr := os.Lstat(abs); statErr == nil && !fi.Mode().IsRegular() {
			return protocol.FSWriteResult{}, ErrNotRegularFile
		}
	}

	parentDir := filepath.Dir(abs)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return protocol.FSWriteResult{}, err
	}

	// Atomic temp file write in same directory + rename. CreateTemp starts
	// 0600; preserve the existing file's ownership and permission bits across
	// replacement so editing an executable or shared file neither silently
	// changes its mode nor reassigns those permissions to a different group.
	var existingMode os.FileMode
	var existingUID, existingGID int
	hasExistingMode := false
	hasExistingOwnership := false
	if info, statErr := os.Stat(abs); statErr == nil && info.Mode().IsRegular() {
		existingMode = info.Mode().Perm()
		hasExistingMode = true
		if uid, gid, ok := ownershipOf(info); ok {
			existingUID = uid
			existingGID = gid
			hasExistingOwnership = true
		}
	}
	tmp, err := newReplacement(abs)
	if err != nil {
		return protocol.FSWriteResult{}, err
	}
	if hasExistingOwnership {
		needsChown := true
		if tmpInfo, statErr := tmp.Stat(); statErr == nil {
			if uid, gid, ok := ownershipOf(tmpInfo); ok {
				needsChown = uid != existingUID || gid != existingGID
			}
		}
		if needsChown {
			if err := tmp.Chown(existingUID, existingGID); err != nil {
				_ = tmp.Close()
				_ = os.Remove(tmp.Name())
				return protocol.FSWriteResult{}, fmt.Errorf("workspace fs: preserve ownership of %q: %w", relPath, err)
			}
		}
	}
	if hasExistingMode {
		if err := tmp.Chmod(existingMode); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			return protocol.FSWriteResult{}, err
		}
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	data := []byte(content)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return protocol.FSWriteResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return protocol.FSWriteResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return protocol.FSWriteResult{}, err
	}
	if err := os.Rename(tmpPath, abs); err != nil {
		return protocol.FSWriteResult{}, err
	}
	cleanupTmp = false

	sum := sha256.Sum256(data)
	return protocol.FSWriteResult{
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(data)),
	}, nil
}

// resolveEntry is ResolvePath for deleting or moving relPath: a link at its end
// is the entry itself, not what it leads to.
func (f *FS) resolveEntry(canonRoot, relPath string) (string, error) {
	resolved, err := f.ResolvePath(canonRoot, relPath, false)
	if err != nil || resolved == canonRoot {
		return resolved, err
	}
	rel := path.Clean(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	parent, err := f.ResolvePath(canonRoot, path.Dir(rel), false)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, path.Base(rel)), nil
}

// DeleteFile removes a file or directory inside rootPath (refusing to delete root itself).
func (f *FS) DeleteFile(ctx context.Context, rootPath, relPath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return err
	}
	abs, err := f.resolveEntry(canonRoot, relPath)
	if err != nil {
		return err
	}
	if abs == canonRoot {
		return ErrForbiddenPath
	}
	return os.RemoveAll(abs)
}

// Mkdir creates a directory (and missing parents) inside rootPath.
func (f *FS) Mkdir(ctx context.Context, rootPath, relPath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	abs, err := f.ResolvePath(rootPath, relPath, true)
	if err != nil {
		return err
	}
	return os.MkdirAll(abs, 0o755)
}

// Rename moves a file or directory inside rootPath.
func (f *FS) Rename(ctx context.Context, rootPath, fromPath, toPath string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	canonRoot, err := resolveRoot(rootPath)
	if err != nil {
		return err
	}
	src, err := f.resolveEntry(canonRoot, fromPath)
	if err != nil {
		return err
	}
	dst, err := f.ResolvePath(canonRoot, toPath, true)
	if err != nil {
		return err
	}
	if src == canonRoot || dst == canonRoot {
		return ErrForbiddenPath
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func detectMimeType(path string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	// Cursor rule files use .mdc, which several system MIME databases map to
	// KDE raw camera images. Nova treats the format as text regardless of the
	// host's MIME database.
	if ext == ".mdc" {
		return "text/plain"
	}
	if ext != "" {
		if m := mime.TypeByExtension(ext); m != "" {
			if semi := strings.IndexByte(m, ';'); semi >= 0 {
				m = strings.TrimSpace(m[:semi])
			}
			return m
		}
	}
	if len(data) == 0 {
		return "text/plain"
	}
	detected := http.DetectContentType(data)
	if semi := strings.IndexByte(detected, ';'); semi >= 0 {
		detected = strings.TrimSpace(detected[:semi])
	}
	return detected
}

func isTextContent(mimeType string, data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	if strings.HasPrefix(mimeType, "image/") ||
		strings.HasPrefix(mimeType, "audio/") ||
		strings.HasPrefix(mimeType, "video/") ||
		mimeType == "application/pdf" ||
		mimeType == "application/zip" ||
		mimeType == "application/gzip" {
		return false
	}
	return utf8.Valid(data)
}
