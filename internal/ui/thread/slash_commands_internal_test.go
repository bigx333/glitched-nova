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
			ID:          "pstack-poteto-mode",
			Name:        "poteto-mode",
			Description: "Poteto agent style",
			Scope:       "pstack",
			Enabled:     true,
		},
		{
			ID:          "pstack-setup-pstack",
			Name:        "setup-pstack",
			Description: "Configure pstack models",
			Scope:       "pstack",
			Enabled:     true,
		},
		{
			ID:          "pstack-deslop",
			Name:        "deslop",
			Description: "Remove AI code slop",
			Scope:       "pstack",
			Enabled:     true,
		},
		{
			ID:                     "pstack-principle-laziness",
			Name:                   "principle-laziness-protocol",
			Description:            "Internal principle leaf",
			Scope:                  "pstack",
			Enabled:                true,
			DisableModelInvocation: true,
		},
		{
			ID:          "pstack-disabled",
			Name:        "disabled-pstack",
			Description: "Disabled pstack skill",
			Scope:       "pstack",
			Enabled:     false,
		},
	}

	cmds := availableSlashCommands(st, composerOptions{ThreadID: "th-1"})
	has := func(slug string) bool {
		return slices.ContainsFunc(cmds, func(c slashCommandSpec) bool { return c.Command == slug })
	}

	for _, want := range []string{"/poteto-mode", "/setup-pstack", "/deslop"} {
		if !has(want) {
			t.Fatalf("expected enabled invocable pstack skill %q in slash commands, got %+v", want, cmds)
		}
	}
	for _, hidden := range []string{"/principle-laziness-protocol", "/disabled-pstack"} {
		if has(hidden) {
			t.Fatalf("expected %q to be excluded from slash commands, got %+v", hidden, cmds)
		}
	}
}

func TestComposerSlashPopupHidesDisableModelInvocationSkills(t *testing.T) {
	st, _, tt, _ := composerSubmitFixture(t, "enter")
	st.Skills = []protocol.Skill{
		{
			ID:          "pstack-poteto",
			Name:        "poteto-mode",
			Description: "Poteto workflow",
			Scope:       "pstack",
			Enabled:     true,
			Content:     "Run poteto mode.",
		},
		{
			ID:                     "pstack-principle",
			Name:                   "principle-foundational-thinking",
			Description:            "Internal principle leaf",
			Scope:                  "pstack",
			Enabled:                true,
			DisableModelInvocation: true,
			Content:                "Internal leaf.",
		},
	}
	st.Touch(state.DomainData)
	tt.Frame()

	typeDraft(t, tt, "/p")
	if !tt.HasText("/poteto-mode") {
		t.Fatalf("expected invocable pstack skill /poteto-mode in slash popup; texts=%q", tt.Texts())
	}
	if tt.HasText("/principle-foundational-thinking") {
		t.Fatalf("expected DisableModelInvocation skill excluded from slash popup; texts=%q", tt.Texts())
	}

	// Clearing draft hides slash popup cleanly across frames.
	typeDraft(t, tt, "")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
}
