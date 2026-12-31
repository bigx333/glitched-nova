package provider

import (
	"slices"
	"testing"
)

// Claude Code and Codex are told which skills to leave out (34).
func TestCLIsAreToldWhichSkillsAreOff(t *testing.T) {
	off := []SkillOff{{Folder: "tidy", Path: `/home/a "b"/.agents/skills/tidy/SKILL.md`}}
	if got, want := claudeSessionSettings(true, off, nil), `{"fastMode":true,"skillOverrides":{"tidy":"off"}}`; got != want {
		t.Errorf("Claude Code gets %s, want %s", got, want)
	}
	if got, want := codexSkillArgs(off), []string{"-c", `skills.config=[{path="/home/a \"b\"/.agents/skills/tidy/SKILL.md",enabled=false}]`}; !slices.Equal(got, want) {
		t.Errorf("Codex gets %s, want %s", got, want)
	}
	if got := codexSkillArgs(nil); got != nil {
		t.Errorf("Codex gets %s for nothing", got)
	}
}
