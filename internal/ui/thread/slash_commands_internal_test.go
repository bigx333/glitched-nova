package thread

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestAvailableSlashCommandsFiltersDisableModelInvocation(t *testing.T) {
	st := state.NewAppState(nil)
	st.Skills = []protocol.Skill{
		{
			ID:          "skill-plan-mode",
			Name:        "plan-mode",
			Description: "Planning workflow",
			Scope:       "global",
			Enabled:     true,
		},
		{
			ID:          "skill-setup-project",
			Name:        "setup-project",
			Description: "Configure project setup",
			Scope:       "global",
			Enabled:     true,
		},
		{
			ID:          "skill-deslop",
			Name:        "deslop",
			Description: "Remove AI code slop",
			Scope:       "global",
			Enabled:     true,
		},
		{
			ID:                     "skill-principle-laziness",
			Name:                   "principle-laziness-protocol",
			Description:            "Internal principle leaf",
			Scope:                  "global",
			Enabled:                true,
			DisableModelInvocation: true,
		},
		{
			ID:          "skill-disabled",
			Name:        "disabled-skill",
			Description: "Disabled skill",
			Scope:       "global",
			Enabled:     false,
		},
	}

	cmds := availableSlashCommands(st, composerOptions{ThreadID: "th-1"})
	has := func(slug string) bool {
		return slices.ContainsFunc(cmds, func(c slashCommandSpec) bool { return c.Command == slug })
	}

	for _, want := range []string{"/plan-mode", "/setup-project", "/deslop"} {
		if !has(want) {
			t.Fatalf("expected enabled invocable skill %q in slash commands, got %+v", want, cmds)
		}
	}
	for _, hidden := range []string{"/principle-laziness-protocol", "/disabled-skill"} {
		if has(hidden) {
			t.Fatalf("expected %q to be excluded from slash commands, got %+v", hidden, cmds)
		}
	}
}

func TestComposerSlashPopupHidesDisableModelInvocationSkills(t *testing.T) {
	st, _, tt, _ := composerSubmitFixture(t)
	st.Skills = []protocol.Skill{
		{
			ID:          "skill-plan",
			Name:        "plan-mode",
			Description: "Planning workflow",
			Scope:       "global",
			Enabled:     true,
			Content:     "Run plan mode.",
		},
		{
			ID:                     "skill-principle",
			Name:                   "principle-foundational-thinking",
			Description:            "Internal principle leaf",
			Scope:                  "global",
			Enabled:                true,
			DisableModelInvocation: true,
			Content:                "Internal leaf.",
		},
	}
	st.Touch(state.DomainData)
	tt.Frame()

	typeDraft(t, tt, "/p")
	if !tt.HasText("/plan-mode") {
		t.Fatalf("expected invocable skill /plan-mode in slash popup; texts=%q", tt.Texts())
	}
	if tt.HasText("/principle-foundational-thinking") {
		t.Fatalf("expected DisableModelInvocation skill excluded from slash popup; texts=%q", tt.Texts())
	}

	// Clearing draft hides slash popup cleanly across frames.
	typeDraft(t, tt, "")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
}
