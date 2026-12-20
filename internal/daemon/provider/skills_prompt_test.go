package provider

import (
	"strings"
	"testing"
)

func TestFormatPromptSkillListSkipsDisableModelInvocation(t *testing.T) {
	out := FormatPromptSkillList(SessionSkills{
		Root: "/tmp/overlay",
		List: []SessionSkill{
			{
				Name:        "review-workflow",
				Description: "Primary workflow entry point",
				Path:        "/tmp/overlay/skills/review-workflow/SKILL.md",
			},
			{
				Name:                   "principle-foundational-thinking",
				Description:            "Internal principle read via relative path",
				Path:                   "/tmp/overlay/skills/principle-foundational-thinking/SKILL.md",
				DisableModelInvocation: true,
			},
			{
				Name:        "deslop",
				Description: "Clean up code style",
				Path:        "/tmp/overlay/skills/deslop/SKILL.md",
			},
		},
	})

	if !strings.Contains(out, "review-workflow") {
		t.Fatalf("expected entry skill review-workflow in prompt list, got:\n%s", out)
	}
	if !strings.Contains(out, "deslop") {
		t.Fatalf("expected entry skill deslop in prompt list, got:\n%s", out)
	}
	if strings.Contains(out, "principle-foundational-thinking") {
		t.Fatalf("expected DisableModelInvocation skill to be omitted from prompt list, got:\n%s", out)
	}
}

func TestFormatPromptSkillListReturnsEmptyWhenAllDisabled(t *testing.T) {
	out := FormatPromptSkillList(SessionSkills{
		Root: "/tmp/overlay",
		List: []SessionSkill{
			{
				Name:                   "principle-only",
				Description:            "Hidden leaf",
				Path:                   "/tmp/overlay/skills/principle-only/SKILL.md",
				DisableModelInvocation: true,
			},
		},
	})
	if out != "" {
		t.Fatalf("expected empty string when all skills have DisableModelInvocation=true, got %q", out)
	}
}
