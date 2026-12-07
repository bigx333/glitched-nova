package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	overlayMaxSkills = 256
	overlayMaxFiles  = 1000
	overlayMaxDepth  = 24
	overlayMaxBytes  = 8 << 20
)

var errOverlayChanged = errors.New("skills: skill directory changed during overlay copy")

type overlayTreeEntry struct {
	rel  string
	exec bool
	size int
	sum  string
}

// walkOverlayTree hashes all regular files and directories inside dir while
// rejecting nested symlinks, non-regular files, hard links, and TOCTOU moves.
func walkOverlayTree(dir string, folder os.FileInfo, visit func(rel string, exec bool, data []byte) error) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("skills: open %s: %w", dir, err)
	}
	defer root.Close()

	at, err := root.Stat(".")
	if err != nil || !os.SameFile(at, folder) {
		return "", errOverlayChanged
	}
	w := &overlayWalker{root: root, visit: visit}
	if err := w.dir(".", 0); err != nil {
		return "", err
	}
	return overlayTreeHash(w.files), nil
}

func copyOverlayTree(dir string, folder os.FileInfo, to, expectedHash string) error {
	got, err := walkOverlayTree(dir, folder, func(rel string, exec bool, data []byte) error {
		dst := filepath.Join(to, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		mode := fs.FileMode(0o444)
		if exec {
			mode = 0o555
		}
		return os.WriteFile(dst, data, mode)
	})
	if err != nil {
		return err
	}
	if got != expectedHash {
		return errOverlayChanged
	}
	return nil
}

func overlayTreeHash(files []overlayTreeEntry) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b overlayTreeEntry) int { return strings.Compare(a.rel, b.rel) })
	h := sha256.New()
	for _, f := range sorted {
		mode := "644"
		if f.exec {
			mode = "755"
		}
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\n", f.rel, mode, f.size, f.sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

type overlayWalker struct {
	root  *os.Root
	visit func(rel string, exec bool, data []byte) error
	files []overlayTreeEntry
	bytes int
}

func (w *overlayWalker) dir(rel string, depth int) error {
	if depth > overlayMaxDepth {
		return fmt.Errorf("skills: directory nesting exceeds %d", overlayMaxDepth)
	}
	d, err := w.root.Open(rel)
	if err != nil {
		return fmt.Errorf("skills: read %s: %w", filepath.ToSlash(rel), err)
	}
	entries, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return fmt.Errorf("skills: list %s: %w", filepath.ToSlash(rel), err)
	}
	for _, ent := range entries {
		child := filepath.Join(rel, ent.Name())
		switch t := ent.Type(); {
		case t.IsDir():
			err = w.dir(child, depth+1)
		case t.IsRegular():
			err = w.file(child)
		case t&fs.ModeSymlink != 0:
			err = fmt.Errorf("skills: nested symlink rejected: %s", filepath.ToSlash(child))
		default:
			err = fmt.Errorf("skills: unsupported file type: %s", filepath.ToSlash(child))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *overlayWalker) file(rel string) error {
	if len(w.files) >= overlayMaxFiles {
		return fmt.Errorf("skills: exceeds %d files", overlayMaxFiles)
	}
	slash := filepath.ToSlash(rel)
	was, err := w.root.Lstat(rel)
	if err != nil || !was.Mode().IsRegular() {
		return errOverlayChanged
	}
	f, err := openSkillFileNonBlock(w.root, rel)
	if err != nil {
		return fmt.Errorf("skills: open %s: %w", slash, err)
	}
	defer f.Close()

	is, err := f.Stat()
	if err != nil || !os.SameFile(was, is) || !is.Mode().IsRegular() {
		return errOverlayChanged
	}
	if n, err := fileLinkCount(f, is); err != nil || n > 1 {
		return fmt.Errorf("skills: hard link rejected: %s", slash)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(overlayMaxBytes-w.bytes+1)))
	if err != nil {
		return fmt.Errorf("skills: read %s: %w", slash, err)
	}
	if w.bytes += len(data); w.bytes > overlayMaxBytes {
		return fmt.Errorf("skills: exceeds %d MiB", overlayMaxBytes>>20)
	}
	sum := sha256.Sum256(data)
	e := overlayTreeEntry{
		rel:  slash,
		exec: is.Mode().Perm()&0o100 != 0,
		size: len(data),
		sum:  hex.EncodeToString(sum[:]),
	}
	w.files = append(w.files, e)
	if w.visit != nil {
		return w.visit(slash, e.exec, data)
	}
	return nil
}
