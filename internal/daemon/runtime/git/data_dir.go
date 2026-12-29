package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// Nova's data folder has secrets and the database. It can be inside a checkout,
// for example if the home folder is a repository. Nothing that Nova does with
// Git for a client may then show, store or change what is in it: a repository
// that contains the data folder is treated as if that folder weren't there.
// Repositories inside of it, such as managed worktrees, aren't affected.

// ErrDataDir is for a request about files in Nova's own data folder.
var ErrDataDir = errors.New("git: Nova's own data folder can't be used here")

// SetDataDir says where Nova's data folder is.
func (r *Runner) SetDataDir(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	r.dataDir.Store(&dir)
}

// dataDirIn returns the path of the data folder below top, or "" if it isn't
// there. Folders are compared as such, as one may have several names.
func (r *Runner) dataDirIn(top string) string {
	dir := r.dataDir.Load()
	if dir == nil {
		return ""
	}
	want, err := os.Stat(top)
	if err != nil {
		return ""
	}
	rel := ""
	for cur := canonicalPath(*dir); ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		rel = path.Join(filepath.Base(cur), rel)
		if got, err := os.Stat(parent); err == nil && os.SameFile(got, want) {
			return rel
		}
		cur = parent
	}
}

func dataDirSpec(magic, rel string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		magic += ",icase"
	}
	return ":(" + magic + ")" + rel
}

func onlyDataDir(rel string) string { return dataDirSpec("top,literal", rel) }

// WithoutDataDir returns the arguments, from "--" on, that limit a command in
// the repository top to paths, or to all of it, and leave the data folder out.
func (r *Runner) WithoutDataDir(top string, paths ...string) []string {
	rel := r.dataDirIn(top)
	if rel == "" && len(paths) == 0 {
		return nil
	}
	args := append([]string{"--"}, paths...)
	if rel == "" {
		return args
	}
	if len(paths) == 0 {
		args = append(args, ":/")
	}
	return append(args, dataDirSpec("top,exclude,literal", rel))
}

// refuseDataDir refuses a path below top that is in the data folder.
func (r *Runner) refuseDataDir(top, p string) error {
	rel := r.dataDirIn(top)
	if rel == "" {
		return nil
	}
	p = path.Clean(filepath.ToSlash(p))
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		p, rel = strings.ToLower(p), strings.ToLower(rel)
	}
	if p == rel || strings.HasPrefix(p, rel+"/") {
		return ErrDataDir
	}
	return nil
}

// refuseStagedDataDir refuses if files of the data folder are staged: a commit
// takes along all that is.
func (r *Runner) refuseStagedDataDir(ctx context.Context, top string) error {
	rel := r.dataDirIn(top)
	if rel == "" {
		return nil
	}
	out, _, err := r.Run(ctx, top, PriorityInteractive, nil, "diff", "--cached", "--name-only", "-z", "--", onlyDataDir(rel))
	if err != nil {
		return err
	}
	if len(out) > 0 {
		return fmt.Errorf("%w: files in it are staged; unstage them first", ErrDataDir)
	}
	return nil
}

// RestoreTree makes the index and the files of the checkout dir those of tree.
// It refuses if that would write or delete files in the data folder.
func (r *Runner) RestoreTree(ctx context.Context, dir string, env map[string]string, tree string) error {
	if r.dataDir.Load() != nil {
		top, err := r.topLevel(ctx, dir)
		if err != nil {
			return err
		}
		if rel := r.dataDirIn(top); rel != "" {
			// Only what is in the index or in the tree is touched.
			for _, args := range [][]string{
				{"ls-files", "-z", "--", onlyDataDir(rel)},
				{"ls-tree", "--full-tree", "-r", "--name-only", "-z", tree, "--", rel},
			} {
				out, _, err := r.Run(ctx, top, PriorityInteractive, env, args...)
				if err != nil {
					return err
				}
				if len(out) > 0 {
					return fmt.Errorf("%w: going back would change files in it, so no file was changed", ErrDataDir)
				}
			}
		}
	}
	_, _, err := r.Run(ctx, dir, PriorityInteractive, env, "read-tree", "--reset", "-u", tree)
	return err
}

func (r *Runner) topLevel(ctx context.Context, dir string) (string, error) {
	out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return canonicalPath(resolveRelative(dir, out)), nil
}
