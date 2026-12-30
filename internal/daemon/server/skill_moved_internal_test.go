package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// If something else takes the place of a skill's folder just before it moves, that
// moves back and the skill stays (CAP-186).
func TestSkillFolderSwappedBeforeItMoves(t *testing.T) {
	data := t.TempDir()
	srv, err := New(Config{DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(t.Context())
	sk, err := srv.store.SaveSkill(t.Context(), protocol.SkillSaveParams{Name: "tidy", Scope: "global"})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(data, "skills")
	dir := filepath.Join(root, "tidy")
	move := func() (string, error) {
		return srv.skillRegistry.MoveAway(data, dir, func(to string) error { return srv.deleteMovedSkill(t.Context(), sk.ID, to) })
	}
	for _, id := range []string{"another", ""} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := workspace.MakeSkillDir(data, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := workspace.SaveSkill(root, protocol.Skill{ID: id, Name: "tidy"}); err != nil {
			t.Fatal(err)
		}
		if to, err := move(); err == nil || to != "" {
			t.Errorf("that of %q moved to %q", id, to)
		}
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
			t.Errorf("that of %q didn't move back: %v", id, err)
		}
		if _, err := srv.store.GetSkill(t.Context(), sk.ID); err != nil {
			t.Errorf("the skill: %v", err)
		}
	}
	if _, err := workspace.SaveSkill(root, sk); err != nil {
		t.Fatal(err)
	}
	if to, err := move(); err != nil || to == "" {
		t.Errorf("its own: %q, %v", to, err)
	}
	if _, err := srv.store.GetSkill(t.Context(), sk.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the skill: %v", err)
	}
}
