package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOverlaySkillFixture(t *testing.T, root, folderName, fmName, desc, body string) string {
	t.Helper()
	dir := filepath.Join(root, folderName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	var content strings.Builder
	content.WriteString("---\n")
	if fmName != "" {
		content.WriteString("name: " + fmName + "\n")
	}
	if desc != "" {
		content.WriteString("description: " + desc + "\n")
	}
	content.WriteString("---\n\n" + body + "\n")
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content.String()), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	return dir
}

func TestOverlayPrecedenceWorktreeDisabledAndSafety(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	dataDir := filepath.Join(tmp, "data")
	projectRoot := filepath.Join(tmp, "repo")
	worktreeDir := filepath.Join(dataDir, "worktrees", "wt-1")

	// Home skill (~/.glitched-nova/skills)
	writeOverlaySkillFixture(t, filepath.Join(home, ".glitched-nova", "skills"), "shared", "shared", "from home", "home body")
	writeOverlaySkillFixture(t, filepath.Join(home, ".glitched-nova", "skills"), "home-only", "", "home only desc", "body")

	// DataDir skill (<dataDir>/skills) overrides home by name
	writeOverlaySkillFixture(t, filepath.Join(dataDir, "skills"), "shared", "shared", "from datadir", "datadir body")

	// Drive skill (<dataDir>/drive/skills)
	writeOverlaySkillFixture(t, filepath.Join(dataDir, "drive", "skills"), "drive-only", "drive-only", "from drive", "drive body")

	// Disabled skill is excluded
	writeOverlaySkillFixture(t, filepath.Join(dataDir, "skills"), "disabled-sk", "Disabled SK", "must be skipped", "skip")

	// .agents/skills and .claude/skills are NOT staged (harnesses read them natively)
	writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".agents", "skills"), "agents-native", "agents-native", "native", "native")
	writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".claude", "skills"), "claude-native", "claude-native", "native", "native")

	// Project skill (.glitched-nova/skills) overrides dataDir & home, plus sibling reference file
	projSkill := writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".glitched-nova", "skills"), "shared", "shared", "from project", "project body")
	if err := os.MkdirAll(filepath.Join(projSkill, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projSkill, "references", "guide.md"), []byte("ref guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Bad folder name and symlink escaping project are skipped
	writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".glitched-nova", "skills"), "Bad_Name", "Bad_Name", "bad", "bad")
	outsideSkill := writeOverlaySkillFixture(t, tmp, "outside-skill", "outside-skill", "outside", "outside")
	if err := os.Symlink(outsideSkill, filepath.Join(projectRoot, ".glitched-nova", "skills", "escape-link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// Nested symlink inside a skill folder is rejected
	nestedBad := writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".glitched-nova", "skills"), "nested-sym", "nested-sym", "nested", "bad")
	if err := os.Symlink(filepath.Join(outsideSkill, "SKILL.md"), filepath.Join(nestedBad, "leak.md")); err != nil {
		t.Fatalf("nested symlink: %v", err)
	}

	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Worktree without its own .glitched-nova/skills falls back to projectRoot
	set := FindOverlaySkills(dataDir, home, worktreeDir, projectRoot, map[string]bool{"disabled sk": true})

	gotDesc := make(map[string]string, len(set.Skills))
	for _, sk := range set.Skills {
		gotDesc[sk.Name] = sk.Description
	}
	want := map[string]string{
		"shared":     "from project",
		"home-only":  "home only desc",
		"drive-only": "from drive",
	}
	if len(gotDesc) != len(want) {
		t.Fatalf("skills = %+v, want %+v", gotDesc, want)
	}
	for name, desc := range want {
		if gotDesc[name] != desc {
			t.Fatalf("skill %q desc = %q, want %q", name, gotDesc[name], desc)
		}
	}

	root, err := BuildOverlay(dataDir, set)
	if err != nil {
		t.Fatalf("BuildOverlay: %v", err)
	}
	if !strings.HasPrefix(root, OverlayRunsDir(dataDir)) {
		t.Fatalf("overlay root %q not under %q", root, OverlayRunsDir(dataDir))
	}
	if _, err := os.Stat(filepath.Join(root, ".claude-plugin", "plugin.json")); err != nil {
		t.Fatalf("missing plugin.json: %v", err)
	}
	refData, err := os.ReadFile(filepath.Join(root, "skills", "shared", "references", "guide.md"))
	if err != nil || string(refData) != "ref guide\n" {
		t.Fatalf("missing staged sibling file: %q err=%v", string(refData), err)
	}
	info, err := os.Stat(OverlaySkillFile(root, "shared"))
	if err != nil || info.Mode().Perm()&0o222 != 0 {
		t.Fatalf("staged SKILL.md should be read-only, mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Rebuilding same set returns same path.
	rootAgain, err := BuildOverlay(dataDir, set)
	if err != nil || rootAgain != root {
		t.Fatalf("BuildOverlay reuse = %q (err %v), want %q", rootAgain, err, root)
	}

	// Editing a skill produces a distinct hash/overlay; ClearOverlays removes both.
	writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".glitched-nova", "skills"), "shared", "shared", "from project v2", "updated body")
	set2 := FindOverlaySkills(dataDir, home, worktreeDir, projectRoot, nil)
	root2, err := BuildOverlay(dataDir, set2)
	if err != nil || root2 == root {
		t.Fatalf("expected new overlay path after edit, got %q (old %q) err=%v", root2, root, err)
	}
	if err := ClearOverlays(dataDir); err != nil {
		t.Fatalf("ClearOverlays: %v", err)
	}
	if _, err := os.Stat(OverlayRunsDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("ClearOverlays did not remove run-skills: err=%v", err)
	}
}

func TestOverlayPstackTierPrecedenceAndDisableModelInvocation(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	dataDir := filepath.Join(tmp, "data")
	projectRoot := filepath.Join(tmp, "repo")
	pstackSkillsDir := filepath.Join(dataDir, "pstack", "pack", "skills")

	// Pstack skills living inside dataDir (<dataDir>/pstack/pack/skills).
	writeOverlaySkillFixture(t, pstackSkillsDir, "poteto-mode", "poteto-mode", "from pstack", "pstack body")
	writeOverlaySkillFixture(t, pstackSkillsDir, "override-by-datadir", "override-by-datadir", "pstack version", "pstack body")
	writeOverlaySkillFixture(t, pstackSkillsDir, "override-by-project", "override-by-project", "pstack version", "pstack body")

	leafDir := filepath.Join(pstackSkillsDir, "principle-leaf")
	if err := os.MkdirAll(leafDir, 0o755); err != nil {
		t.Fatal(err)
	}
	leafMD := "---\nname: principle-leaf\ndescription: leaf skill\ndisable-model-invocation: true\n---\n\nLeaf body\n"
	if err := os.WriteFile(filepath.Join(leafDir, "SKILL.md"), []byte(leafMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// User overrides in <dataDir>/skills and <project>/.glitched-nova/skills.
	writeOverlaySkillFixture(t, filepath.Join(dataDir, "skills"), "override-by-datadir", "override-by-datadir", "datadir override", "datadir body")
	writeOverlaySkillFixture(t, filepath.Join(projectRoot, ".glitched-nova", "skills"), "override-by-project", "override-by-project", "project override", "project body")

	// (a) Non-empty pstackSkillsDir merges pstack skills into the single overlay.
	withPstack := FindOverlaySkillsWithPstack(dataDir, home, projectRoot, projectRoot, pstackSkillsDir, nil)
	byName := make(map[string]OverlaySkill, len(withPstack.Skills))
	for _, sk := range withPstack.Skills {
		byName[sk.Name] = sk
	}
	if len(byName) != 4 {
		t.Fatalf("expected 4 skills with pstack enabled, got %+v", byName)
	}
	if sk := byName["poteto-mode"]; sk.Source != OverlaySourcePstack || sk.Description != "from pstack" || sk.DisableModelInvocation {
		t.Fatalf("unexpected poteto-mode skill: %+v", sk)
	}
	if sk := byName["principle-leaf"]; sk.Source != OverlaySourcePstack || !sk.DisableModelInvocation {
		t.Fatalf("expected principle-leaf to have DisableModelInvocation=true, got %+v", sk)
	}
	// (c) Higher-precedence tiers override pstack skills of the same name.
	if sk := byName["override-by-datadir"]; sk.Source != OverlaySourceDataDir || sk.Description != "datadir override" {
		t.Fatalf("expected dataDir override to win over pstack, got %+v", sk)
	}
	if sk := byName["override-by-project"]; sk.Source != OverlaySourceProject || sk.Description != "project override" {
		t.Fatalf("expected project override to win over pstack, got %+v", sk)
	}

	// Single overlay stages both entry-point and disable-model-invocation leaf skills.
	root, err := BuildOverlay(dataDir, withPstack)
	if err != nil {
		t.Fatalf("BuildOverlay: %v", err)
	}
	for _, name := range []string{"poteto-mode", "principle-leaf", "override-by-datadir", "override-by-project"} {
		if _, err := os.Stat(OverlaySkillFile(root, name)); err != nil {
			t.Fatalf("expected %s staged in single overlay: %v", name, err)
		}
	}

	// (b) Omitting pstackSkillsDir excludes all pstack skills.
	withoutPstack := FindOverlaySkillsWithPstack(dataDir, home, projectRoot, projectRoot, "", nil)
	if len(withoutPstack.Skills) != 2 {
		t.Fatalf("expected 2 skills when pstackSkillsDir is empty, got %+v", withoutPstack.Skills)
	}
	for _, sk := range withoutPstack.Skills {
		if sk.Source == OverlaySourcePstack {
			t.Fatalf("unexpected pstack skill when pstack disabled: %+v", sk)
		}
	}
}
