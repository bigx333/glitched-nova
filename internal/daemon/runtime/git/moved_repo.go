package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SameFolder reports whether both paths lead to one folder, by whatever names.
func SameFolder(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// SameCheckout reports whether both folders are in one checkout, the main one of a
// repository or one of its worktrees.
func (r *Runner) SameCheckout(ctx context.Context, a, b string) bool {
	if SameFolder(a, b) {
		return true
	}
	x, errX := r.topLevel(ctx, a)
	y, errY := r.topLevel(ctx, b)
	return errX == nil && errY == nil && SameFolder(x, y)
}

// RealPathOfGone is a path without links, as Git names it, also of a folder that
// isn't there any more, or that a link leads to which leads nowhere now.
func RealPathOfGone(path string) string {
	path = filepath.Clean(path)
	for range 40 { // links in links, as many as the system follows
		real, next := canonicalPathOfGone(path), ""
		for at := real; at != filepath.Dir(at); at = filepath.Dir(at) {
			to, err := os.Readlink(at)
			if err != nil {
				continue
			}
			below, err := filepath.Rel(at, real)
			if err != nil {
				return real
			}
			next = filepath.Join(resolveRelative(filepath.Dir(at), to), below)
			break
		}
		if next == "" {
			return real
		}
		path = next
	}
	return path
}

// FollowRepo links a worktree that Nova made to the repository with commonGitDir
// again, after that moved there. The worktree was at the path was and is at the
// path is, which differ if it lies in the folder that moved. It reports false for
// one that it left alone because this repository doesn't have it. Run again, it
// goes on where it was cut off.
func FollowRepo(commonGitDir, was, is string) (ok bool, err error) {
	if !isFolder(is) || isLink(is) {
		return true, nil // gone, or on a disk that is away
	}
	if ok, err = follow(commonGitDir, was, is); err != nil {
		return false, fmt.Errorf("git worktree: link %s to the moved repository: %w", is, err)
	}
	return ok, nil
}

func follow(commonGitDir, was, is string) (bool, error) {
	own, ok := ownGitDir(is)
	if !ok {
		return false, nil
	}
	if !hasRiftMarker(is) { // A copy by rift has a repository of its own.
		here := filepath.Join(commonGitDir, "worktrees", filepath.Base(own))
		back, ok := backLink(here)
		if !ok || isThere(own) && !SameFolder(own, here) {
			return false, nil
		}
		at := filepath.Join(is, ".git")
		if !SameFolder(back, at) && filepath.Clean(back) != filepath.Join(was, ".git") {
			return false, nil // the entry of another worktree of the same name
		}
		if filepath.Clean(back) != at {
			if err := replaceFile(filepath.Join(here, "gitdir"), at+"\n", 0o644); err != nil {
				return false, err
			}
		}
		if own != here {
			if err := replaceFile(at, "gitdir: "+here+"\n", 0o644); err != nil {
				return false, err
			}
		}
	}
	place, common, ok := readMark(is)
	real := canonicalPath(is)
	if !ok || place != real && place != filepath.Clean(was) || isThere(common) && !SameFolder(common, commonGitDir) {
		return true, nil // It isn't marked as Nova's, and stays so.
	}
	if place == real && common == commonGitDir {
		return true, nil
	}
	return true, markMade(commonGitDir, is)
}

// backLink reads where the worktree of an entry in worktrees/ has its .git file.
func backLink(entry string) (string, bool) {
	raw, _, ok := readRegularFileNoFollow(filepath.Join(entry, "gitdir"), 16<<10)
	at := strings.TrimSpace(string(raw))
	return resolveRelative(entry, at), ok && at != ""
}

// CutOffWorktrees counts the worktrees that lost their repository when that
// moved and that Nova didn't make, so that `git worktree repair` is the user's.
func CutOffWorktrees(commonGitDir string) (n int) {
	entries, _ := os.ReadDir(filepath.Join(commonGitDir, "worktrees"))
	for _, e := range entries {
		entry := filepath.Join(commonGitDir, "worktrees", e.Name())
		at, ok := backLink(entry)
		if !ok || isThere(filepath.Join(entry, worktreeMark)) {
			continue
		}
		if own, ok := ownGitDir(filepath.Dir(at)); ok && !isThere(own) {
			n++
		}
	}
	return n
}

// replaceFile leaves either the old text or the new one, whenever it is cut off.
func replaceFile(path, text string, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nova-link-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return err
}
