package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestParseAndSaveSkillDisableModelInvocation(t *testing.T) {
	dir := t.TempDir()
	leafDir := filepath.Join(dir, "principle-leaf")
	if err := os.MkdirAll(leafDir, 0o755); err != nil {
		t.Fatal(err)
	}
	leafPath := filepath.Join(leafDir, "SKILL.md")
	leafRaw := "---\nname: principle-leaf\ndescription: leaf guidance\ndisable-model-invocation: true\n---\n\nFollow this.\n"
	if err := os.WriteFile(leafPath, []byte(leafRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	parsed, err := ParseSkillFile(leafPath, "global", "")
	if err != nil {
		t.Fatalf("ParseSkillFile(leaf): %v", err)
	}
	if !parsed.DisableModelInvocation {
		t.Fatalf("expected DisableModelInvocation=true, got %+v", parsed)
	}
	if parsed.Name != "principle-leaf" || parsed.Scope != "global" {
		t.Fatalf("unexpected parsed skill metadata: %+v", parsed)
	}

	entryDir := filepath.Join(dir, "review-workflow")
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entryPath := filepath.Join(entryDir, "SKILL.md")
	entryRaw := "---\nname: review-workflow\ndescription: entry skill\n---\n\nEntry body.\n"
	if err := os.WriteFile(entryPath, []byte(entryRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	entryParsed, err := ParseSkillFile(entryPath, "global", "")
	if err != nil {
		t.Fatalf("ParseSkillFile(entry): %v", err)
	}
	if entryParsed.DisableModelInvocation {
		t.Fatalf("expected DisableModelInvocation=false by default, got %+v", entryParsed)
	}

	if err := MakeSkillDir(dir, SkillCopyDir(dir, "roundtrip-hidden")); err != nil {
		t.Fatal(err)
	}
	saved, err := SaveSkill(dir, protocol.Skill{
		Name:                   "roundtrip-hidden",
		Description:            "hidden skill",
		Scope:                  "global",
		DisableModelInvocation: true,
		Content:                "Body text",
	})
	if err != nil {
		t.Fatalf("SaveSkill: %v", err)
	}
	if !saved.DisableModelInvocation {
		t.Fatalf("expected SaveSkill round-trip to preserve DisableModelInvocation=true, got %+v", saved)
	}
}

// Saving never makes the folder of a project that has moved away (CAP-224).
func TestSaveSkillLeavesAMovedProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "checkout")
	skills := filepath.Join(root, ".agents", "skills")
	dir := SkillCopyDir(skills, "tidy")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := MakeSkillDir(root, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveSkill(skills, protocol.Skill{ID: "a", Name: "tidy"}); err == nil {
		t.Error("written to a project that moved away after its folder was made")
	}
	if err := MakeSkillDir(root, dir); err == nil {
		t.Error("made a folder in a project that moved away")
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("the project is back: %v", err)
	}

	// Another checkout that took its place keeps its own skill.
	if err := MakeSkillDir(root+"-2", filepath.Join(root+"-2", ".agents", "skills", "tidy")); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(root+"-2", ".agents", "skills")
	if _, err := SaveSkill(theirs, protocol.Skill{ID: "b", Name: "tidy", Content: "theirs"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveSkill(theirs, protocol.Skill{ID: "a", Name: "tidy", Content: "mine"}); err == nil {
		t.Error("written over another skill")
	}
	if sk, err := ParseSkillFile(filepath.Join(theirs, "tidy", "SKILL.md"), "project", ""); err != nil || sk.Content != "theirs" || SkillCopyOwner(filepath.Join(theirs, "tidy")) != "b" {
		t.Errorf("the other skill has %+v, %v", sk, err)
	}
}
