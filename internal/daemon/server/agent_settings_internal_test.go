package server

import (
	"testing"

	"glitched-nova/internal/daemon/provider"
)

// An answer from before the user turned sharing off can arrive after a newer one.
func TestALateAnswerOfTheHubDoesNotUndoANewerOne(t *testing.T) {
	var h hubSettings
	models, first := h.ask([]string{"a"})
	_, second := h.ask([]string{"a"})
	if !h.hearLocked(provider.AgentSettings{Nova: &provider.NovaChoices{}}, models, second) {
		t.Fatal("the newer answer wasn't taken")
	}
	if h.hearLocked(provider.AgentSettings{Nova: &provider.NovaChoices{GlobalInstructions: new("withdrawn")}}, models, first) || h.current().Nova.GlobalInstructions != nil {
		t.Errorf("the late answer holds: %+v", h.current().Nova)
	}
	models, third := h.ask([]string{"b"})
	if !h.hearLocked(provider.AgentSettings{Nova: &provider.NovaChoices{GlobalInstructions: new("back")}}, models, third) {
		t.Error("the next answer wasn't taken")
	}
}
