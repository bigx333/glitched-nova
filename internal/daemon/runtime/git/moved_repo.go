package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MovedWorktree is a worktree that Nova made of a repository that moved. Was and
// Is differ if it lies in the folder that moved.
type MovedWorktree struct{ Was, Is string }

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

// RealPathOfGone is a path without links, as Git names it, also of a folder that
// isn't there any more.
func RealPathOfGone(path string) string { return canonicalPathOfGone(path) }

// FollowRepo links worktrees to the repository with commonGitDir again after that
// moved there. It leaves one alone that belongs to another repository, which the
// one at the old place may be. Run again, it goes on where it was cut off.
func FollowRepo(commonGitDir string, all []MovedWorktree) error {
	for _, wt := range all {
		if !isFolder(wt.Is) || isLink(wt.Is) {
			continue // gone, or on a disk that is away
		}
		if err := follow(commonGitDir, wt); err != nil {
			return fmt.Errorf("git worktree: link %s to the moved repository: %w", wt.Is, err)
		}
	}
	return nil
}

func follow(commonGitDir string, wt MovedWorktree) error {
	own, ok := ownGitDir(wt.Is)
	if !ok {
		return nil
	}
	if !hasRiftMarker(wt.Is) { // A copy by rift has a repository of its own.
		here := filepath.Join(commonGitDir, "worktrees", filepath.Base(own))
		back, ok := backLink(here)
		if !ok || isThere(own) && !SameFolder(own, here) {
			return nil
		}
		at := filepath.Join(wt.Is, ".git")
		if !SameFolder(back, at) && filepath.Clean(back) != filepath.Join(wt.Was, ".git") {
			return nil // the entry of another worktree of the same name
		}
		if filepath.Clean(back) != at {
			if err := replaceFile(filepath.Join(here, "gitdir"), at+"\n"); err != nil {
				return err
			}
		}
		if own != here {
			if err := replaceFile(at, "gitdir: "+here+"\n"); err != nil {
				return err
			}
		}
	}
	place, common, ok := readMark(wt.Is)
	real := canonicalPath(wt.Is)
	if !ok || place != real && place != filepath.Clean(wt.Was) || isThere(common) && !SameFolder(common, commonGitDir) {
		return nil
	}
	if place == real && common == commonGitDir {
		return nil
	}
	return markMade(commonGitDir, wt.Is)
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
func replaceFile(path, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nova-link-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return err
}
