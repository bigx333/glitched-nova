package protocol

import "testing"

func TestIsCrewSuccessNotification(t *testing.T) {
	for title, want := range map[string]bool{
		"Crew completed: Docs":                          true,
		"3 crew runs completed":                         true,
		"Crew failed: Docs":                             false,
		"3 crew runs finished (2 completed, 1 failed)":  false,
		"3 subagent runs completed":                     false,
		"Subagent completed: Docs":                      false,
		"Agent update (final): 3 crew runs completed":   false,
		"Subagent completed: Count crew runs completed": false,
	} {
		if got := IsCrewSuccessNotification(TurnItem{Kind: TurnItemKindNotification, Phase: TurnPhaseDone, Title: title}); got != want {
			t.Errorf("%q = %v, want %v", title, got, want)
		}
	}
	if IsCrewSuccessNotification(TurnItem{Kind: TurnItemKindNotification, Phase: TurnPhaseFailed, Title: "Crew completed: Docs"}) {
		t.Error("a card marked failed must stay visible")
	}
}
