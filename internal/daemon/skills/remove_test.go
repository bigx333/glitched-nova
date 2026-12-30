package skills

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// Remove moves only a real folder that the lock file names, and all of it. An
// update that had fetched the skill doesn't bring it back (CAP-186).
func TestRemoveMovesOnlyWhatWasInstalled(t *testing.T) {
	ctx := context.Background()
	reposRoot, _, _ := setupTestSkillRepo(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T) (reg *Registry, sk protocol.Skill, agents string) {
		reg = NewRegistry(t.TempDir())
		// The home folder itself may be behind a link.
		home := filepath.Join(t.TempDir(), "home")
		must(os.Symlink(t.TempDir(), home))
		reg.GitCloneBase, reg.HomeDir = reposRoot, home
		res, err := reg.Install(ctx, InstallOptions{Source: "acme/agent-skills", SkillID: "test-skill", Scope: "global"})
		must(err)
		if !reg.Installed(res.Skill) {
			t.Fatal("it doesn't count as installed")
		}
		return reg, res.Skill, filepath.Join(home, ".agents")
	}
	link := func(path string) {
		t.Helper()
		elsewhere := filepath.Join(t.TempDir(), "elsewhere")
		must(os.Rename(path, elsewhere))
		must(os.Symlink(elsewhere, path))
	}

	for name, change := range map[string]func(agents string){
		"the skill is a link":         func(a string) { link(filepath.Join(a, "skills", "test-skill")) },
		"the skills folder is a link": func(a string) { link(filepath.Join(a, "skills")) },
		"its parent is a link":        func(a string) { link(a) },
		"the lock file is a link":     func(a string) { link(filepath.Join(a, LockFileName)) },
		"the lock file lacks it":      func(a string) { must(WriteLockFile(filepath.Join(a, LockFileName), protocol.SkillLockFile{})) },
	} {
		t.Run(name, func(t *testing.T) {
			reg, sk, agents := setup(t)
			change(agents)
			file := filepath.Join(agents, "skills", "test-skill", "SKILL.md")
			real, err := filepath.EvalSymlinks(file)
			must(err)
			for _, path := range []string{sk.SourcePath, real} {
				sk.SourcePath = path
				if reg.Installed(sk) {
					t.Errorf("%s counts as installed", path)
				}
				if to, err := reg.Remove(sk); !errors.Is(err, ErrNotInstalled) {
					t.Errorf("removing %s: moved to %q, %v", path, to, err)
				}
			}
			if _, err := os.Stat(file); err != nil {
				t.Error(err)
			}
		})
	}

	reg, sk, agents := setup(t)
	dir, lock := filepath.Join(agents, "skills", "test-skill"), filepath.Join(agents, LockFileName)
	must(os.WriteFile(filepath.Join(dir, "notes.md"), []byte("mine"), 0o644))
	lf, err := ReadLockFile(lock)
	must(err)
	lf.Skills["other"] = protocol.SkillLockEntry{Source: "acme/other"}
	must(WriteLockFile(lock, lf))

	failed := errors.New("disk full")
	if to, err := reg.MoveAway(filepath.Dir(agents), dir, func(string) error { return failed }); to != "" || !errors.Is(err, failed) {
		t.Errorf("a failure after the move: %q, %v", to, err)
	}
	if !reg.Installed(sk) {
		t.Fatal("the folder didn't come back after a failure")
	}
	removed := filepath.Join(reg.DataDir, "removed-skills")
	if left, err := os.ReadDir(removed); err != nil || len(left) != 0 {
		t.Errorf("left after a failure: %v, %v", left, err)
	}
	// A link there could lead back to where skills are looked for.
	must(os.Remove(removed))
	must(os.Symlink(filepath.Dir(dir), removed))
	if to, err := reg.Remove(sk); !errors.Is(err, ErrPathTraversal) || !reg.Installed(sk) {
		t.Errorf("into a link: moved to %q, %v", to, err)
	}
	must(os.Remove(removed))

	// Something new in the old place keeps the folder from moving back.
	blocked := filepath.Join(filepath.Dir(dir), "blocked")
	must(os.Mkdir(blocked, 0o755))
	place := ""
	_, err = reg.MoveAway(filepath.Dir(agents), blocked, func(to string) error {
		place = to
		must(os.MkdirAll(filepath.Join(blocked, "new"), 0o755))
		return protocol.NewRPCError(protocol.ErrCodeConflict, "it changed", true)
	})
	var shown *protocol.RPCError // The app would show only this one.
	if err == nil || errors.As(err, &shown) || !strings.Contains(err.Error(), "it changed") || !strings.Contains(err.Error(), "is now in "+place) {
		t.Errorf("can't move back: %v", err)
	}
	if _, err := os.Stat(place); err != nil {
		t.Error(err)
	}

	to, err := reg.Remove(sk)
	must(err)
	if filepath.Dir(filepath.Dir(to)) != removed || filepath.Base(to) != "test-skill" {
		t.Errorf("moved to %s", to)
	}
	for _, file := range []string{"SKILL.md", "references/guide.md", "notes.md"} {
		if _, err := os.Stat(filepath.Join(to, file)); err != nil {
			t.Error(err)
		}
	}
	if lf, err = ReadLockFile(lock); err != nil || len(lf.Skills) != 1 || lf.Skills["other"].Source != "acme/other" {
		t.Errorf("lock file %+v, %v", lf, err)
	}
	// What an update does once it has fetched a skill.
	if _, err := reg.Install(ctx, InstallOptions{Source: "acme/agent-skills", SkillID: "test-skill", Scope: "global", InstallName: "test-skill"}); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("an update after the removal: %v", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it is back: %v", err)
	}
}
