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
