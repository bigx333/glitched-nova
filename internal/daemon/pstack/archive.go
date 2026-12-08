package pstack

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxArchiveFiles         = 2000
	maxArchiveEntries       = 4000
	maxArchiveBytes         = 64 << 20 // 64 MiB uncompressed
	maxDecompressedTarBytes = maxArchiveBytes + (16 << 20)
)

var (
	errPathTraversal = errors.New("pstack: unsafe path in bundle")
	errUnsafeLink    = errors.New("pstack: symlinks, hardlinks, and special files are not allowed in bundle")
	errArchiveLimits = errors.New("pstack: bundle exceeds file or size limits")
	errNoSkills      = errors.New("pstack: bundle contains no valid skills/<name>/SKILL.md")
)

type copyBudget struct {
	files   int
	entries int
	bytes   int64
}

func (b *copyBudget) addEntry() error {
	b.entries++
	if b.entries > maxArchiveEntries {
		return fmt.Errorf("%w: more than %d entries", errArchiveLimits, maxArchiveEntries)
	}
	return nil
}

func (b *copyBudget) addFile() error {
	b.files++
	if b.files > maxArchiveFiles {
		return fmt.Errorf("%w: more than %d files", errArchiveLimits, maxArchiveFiles)
	}
	return nil
}

func (b *copyBudget) remainingBytes() int64 {
	rem := int64(maxArchiveBytes) - b.bytes
	if rem < 0 {
		return 0
	}
	return rem
}

func (b *copyBudget) copyWithLimit(dst io.Writer, src io.Reader) error {
	rem := b.remainingBytes()
	n, err := io.Copy(dst, io.LimitReader(src, rem+1))
	b.bytes += n
	if err != nil {
		return err
	}
	if n > rem || b.bytes > maxArchiveBytes {
		return fmt.Errorf("%w: uncompressed size exceeds %d bytes", errArchiveLimits, maxArchiveBytes)
	}
	return nil
}

// validateArchivePath checks that a tar entry path is strictly relative, has no
// path traversal or Windows drive prefix, and resolves inside dstDir.
func validateArchivePath(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("%w: empty or NUL path", errPathTraversal)
	}
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) || filepath.IsAbs(name) {
		return "", fmt.Errorf("%w: absolute path %q", errPathTraversal, name)
	}
	if hasWindowsDrivePrefix(name) {
		return "", fmt.Errorf("%w: drive prefix in %q", errPathTraversal, name)
	}
	// Reject backslashes that could mask traversal on mixed platforms.
	normalized := strings.ReplaceAll(name, `\`, "/")
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: traversal segment in %q", errPathTraversal, name)
		}
		if hasWindowsDrivePrefix(seg) {
			return "", fmt.Errorf("%w: drive prefix in %q", errPathTraversal, name)
		}
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." {
		return ".", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: %q", errPathTraversal, name)
	}
	return cleaned, nil
}

func hasWindowsDrivePrefix(s string) bool {
	if len(s) < 2 || s[1] != ':' {
		return false
	}
	c := s[0]
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func safeJoin(root, cleanSlashPath string) (string, error) {
	target := filepath.Join(root, filepath.FromSlash(cleanSlashPath))
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errPathTraversal, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q escapes destination", errPathTraversal, cleanSlashPath)
	}
	return target, nil
}

func extractTarGzFile(archivePath, dstDir string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	hasher := sha256.New()
	if err := extractTarGz(io.TeeReader(f, hasher), dstDir); err != nil {
		return "", err
	}
	// Drain any trailing bytes after the gzip stream so the SHA-256 matches the
	// full archive file on disk.
	if _, err := io.Copy(hasher, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func extractTarGz(r io.Reader, dstDir string) error {
	gzr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("pstack: open gzip archive: %w", err)
	}
	defer gzr.Close()

	limited := &io.LimitedReader{R: gzr, N: maxDecompressedTarBytes + 1}
	tr := tar.NewReader(limited)
	var budget copyBudget

	for {
		hdr, err := tr.Next()
		if limited.N <= 0 {
			return fmt.Errorf("%w: decompressed tar stream exceeds %d bytes", errArchiveLimits, maxDecompressedTarBytes)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("pstack: read tar archive: %w", err)
		}

		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeRegA:
		case tar.TypeXGlobalHeader:
			if err := budget.addEntry(); err != nil {
				return err
			}
			continue
		case tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return fmt.Errorf("%w: %q (type %q)", errUnsafeLink, hdr.Name, hdr.Typeflag)
		default:
			return fmt.Errorf("%w: unsupported tar entry %q (type %q)", errUnsafeLink, hdr.Name, hdr.Typeflag)
		}

		cleanPath, err := validateArchivePath(hdr.Name)
		if err != nil {
			return err
		}
		if cleanPath == "." {
			continue
		}
		target, err := safeJoin(dstDir, cleanPath)
		if err != nil {
			return err
		}
		if err := budget.addEntry(); err != nil {
			return err
		}

		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}

		if err := budget.addFile(); err != nil {
			return err
		}
		if hdr.Size < 0 || hdr.Size > budget.remainingBytes() {
			return fmt.Errorf("%w: entry %q exceeds %d bytes", errArchiveLimits, cleanPath, maxArchiveBytes)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}

		mode := os.FileMode(hdr.Mode) & 0o777
		mode = 0o600 | (mode & 0o111)
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		copyErr := budget.copyWithLimit(out, tr)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}

	return nil
}

func copyLocalDirSafe(srcDir, dstDir string) error {
	var budget copyBudget
	return copyDirRecursive(srcDir, dstDir, &budget)
}

func copyDirRecursive(srcDir, dstDir string, budget *copyBudget) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		srcPath := filepath.Join(srcDir, name)
		info, err := os.Lstat(srcPath)
		if err != nil {
			return err
		}
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink %q", errUnsafeLink, srcPath)
		}
		if !mode.IsDir() && !mode.IsRegular() {
			return fmt.Errorf("%w: special file %q", errUnsafeLink, srcPath)
		}
		if err := budget.addEntry(); err != nil {
			return err
		}

		dstPath := filepath.Join(dstDir, name)
		if mode.IsDir() {
			if err := os.MkdirAll(dstPath, 0o755); err != nil {
				return err
			}
			if err := copyDirRecursive(srcPath, dstPath, budget); err != nil {
				return err
			}
			continue
		}

		if err := budget.addFile(); err != nil {
			return err
		}
		if info.Size() > budget.remainingBytes() {
			return fmt.Errorf("%w: file %q exceeds %d bytes", errArchiveLimits, name, maxArchiveBytes)
		}
		in, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		outMode := 0o600 | (mode.Perm() & 0o111)
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, outMode)
		if err != nil {
			_ = in.Close()
			return err
		}
		copyErr := budget.copyWithLimit(out, in)
		closeErr := errors.Join(in.Close(), out.Close())
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// normalizeStagedPack strips a single common top-level wrapper directory when
// skills/ lives one level down, and validates that at least one skill exists.
// It returns the effective staged pack directory (which may be a newly promoted
// sibling directory) and the discovered skill count.
func normalizeStagedPack(stageDir string) (string, int, error) {
	if !isDir(filepath.Join(stageDir, "skills")) {
		entries, err := os.ReadDir(stageDir)
		if err != nil {
			return stageDir, 0, err
		}
		var subdirs []string
		for _, e := range entries {
			if e.Name() == "__MACOSX" {
				continue
			}
			if e.IsDir() {
				subdirs = append(subdirs, e.Name())
			} else {
				// Non-directory sibling at root means there is no single wrapper.
				subdirs = nil
				break
			}
		}
		if len(subdirs) == 1 {
			inner := filepath.Join(stageDir, subdirs[0])
			if isDir(filepath.Join(inner, "skills")) {
				parent := filepath.Dir(stageDir)
				promoted, err := os.MkdirTemp(parent, ".stage-*")
				if err != nil {
					return stageDir, 0, err
				}
				// Remove the empty placeholder so inner can be renamed onto it.
				if err := os.Remove(promoted); err != nil {
					return stageDir, 0, err
				}
				if err := os.Rename(inner, promoted); err != nil {
					return stageDir, 0, err
				}
				_ = os.RemoveAll(stageDir)
				stageDir = promoted
			}
		}
	}

	skillsDir := filepath.Join(stageDir, "skills")
	if !isDir(skillsDir) {
		return stageDir, 0, errNoSkills
	}
	count := countValidSkills(skillsDir)
	if count == 0 {
		return stageDir, 0, errNoSkills
	}
	return stageDir, count, nil
}

func countValidSkills(skillsDir string) int {
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() {
			continue
		}
		info, err := os.Lstat(filepath.Join(skillsDir, name, "SKILL.md"))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		count++
	}
	return count
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func verifySHA256(actualHex, expected string) error {
	want := strings.TrimSpace(expected)
	if want == "" {
		return nil
	}
	if len(want) >= 7 && strings.EqualFold(want[:7], "sha256:") {
		want = strings.TrimSpace(want[7:])
	}
	if !strings.EqualFold(actualHex, want) {
		return fmt.Errorf("pstack: sha256 mismatch: got %s, want %s", actualHex, want)
	}
	return nil
}
