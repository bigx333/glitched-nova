package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

var ErrNotInstalled = errors.New("skills: Nova didn't install this skill, so it doesn't remove it")

// Installed reports whether Nova installed a skill that was found on disk, so
// that Remove takes it.
func (r *Registry) Installed(sk protocol.Skill) bool {
	_, _, _, _, err := r.installedDir(sk)
	return err == nil
}

// Remove moves the folder of a skill that Nova installed out of the skills
// folder, drops its entry in the lock file, and returns where the folder went.
func (r *Registry) Remove(sk protocol.Skill) (movedTo string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	base, dir, lockPath, lf, err := r.installedDir(sk)
	if err != nil {
		return "", err
	}
	return r.moveAway(base, dir, func(string) error {
		delete(lf.Skills, filepath.Base(dir))
		return WriteLockFile(lockPath, lf)
	})
}

// MoveAway moves the skill folder dir to a new place in the data directory,
// where nothing looks for skills, and then runs then with it. If that fails, the
// folder moves back. Nova deletes no skill: the user may have changed it.
func (r *Registry) MoveAway(base, dir string, then func(to string) error) (movedTo string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.moveAway(base, dir, then)
}

func (r *Registry) moveAway(base, dir string, then func(to string) error) (string, error) {
	if err := RealBelow(base, dir); err != nil {
		return "", err
	}
	if strings.TrimSpace(r.DataDir) == "" {
		return "", fmt.Errorf("%w: dataDir is required to remove a skill", ErrInvalidSource)
	}
	data := filepath.Clean(r.DataDir)
	removed := filepath.Join(data, "removed-skills")
	if err := os.MkdirAll(removed, 0o700); err != nil {
		return "", err
	}
	if err := RealBelow(data, removed); err != nil {
		return "", err
	}
	place, err := "", os.ErrExist
	for errors.Is(err, os.ErrExist) {
		place = filepath.Join(removed, time.Now().UTC().Format("20060102-150405.000000000"))
		err = os.Mkdir(place, 0o700)
	}
	if err != nil {
		return "", err
	}
	defer os.Remove(place) // Fails if the skill is in there.
	to := filepath.Join(place, filepath.Base(dir))
	if err := os.Rename(dir, to); err != nil {
		return "", fmt.Errorf("skills: %s can't be moved to %s, which has to be on the same disk: %w", dir, removed, err)
	}
	if err := then(to); err != nil {
		if back := os.Rename(to, dir); back != nil {
			// Not wrapped: the app would show only the first error, without the place.
			return "", fmt.Errorf("%v; its folder is now in %s, as it can't move back: %v", err, to, back)
		}
		return "", err
	}
	return to, nil
}

// RealBelow returns an error unless dir and every folder between base and it
// are real ones: a link leads to what isn't Nova's.
func RealBelow(base, dir string) error {
	for ; dir != base; dir = filepath.Dir(dir) {
		if err := ensureWithinRoot(base, dir); err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is a link or a file", ErrPathTraversal, dir)
		}
	}
	return nil
}

// installedDir returns the folder of a skill that Nova installed: a real one,
// directly in the skills folder of its scope, that the lock file names.
func (r *Registry) installedDir(sk protocol.Skill) (base, dir, lockPath string, lf protocol.SkillLockFile, err error) {
	if sk.Scope != "global" && sk.Scope != "drive" {
		return "", "", "", lf, ErrNotInstalled
	}
	root, lockPath, err := r.ScopePaths(sk.Scope, "")
	if err != nil {
		return "", "", "", lf, err
	}
	base, dir = filepath.Dir(filepath.Dir(root)), filepath.Join(root, filepath.Base(filepath.Dir(sk.SourcePath)))
	// SourcePath has no links, also none above base.
	if file, serr := filepath.EvalSymlinks(filepath.Join(dir, "SKILL.md")); serr != nil || file != sk.SourcePath || RealBelow(base, dir) != nil {
		return "", "", "", lf, ErrNotInstalled
	}
	// Writing the lock file would put a plain one in a link's place.
	if info, serr := os.Lstat(lockPath); serr != nil || !info.Mode().IsRegular() {
		return "", "", "", lf, ErrNotInstalled
	}
	if lf, err = ReadLockFile(lockPath); err != nil {
		return "", "", "", lf, err
	}
	if _, ok := lf.Skills[filepath.Base(dir)]; !ok {
		return "", "", "", lf, ErrNotInstalled
	}
	return base, dir, lockPath, lf, nil
}
