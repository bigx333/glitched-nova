package server

import (
	"testing"

	"glitched-nova/internal/daemon/provider"
)

// Answers from before and after the user turned sharing off can cross.
func TestTheHubsNewestAnswerHoldsWheneverItArrives(t *testing.T) {
	with := func(readAt int64) provider.AgentSettings {
		return provider.AgentSettings{ReadAt: readAt, Nova: &provider.NovaChoices{GlobalInstructions: new("withdrawn"), PromptSuggestions: new(false)}}
	}
	without := func(readAt int64) provider.AgentSettings {
		return provider.AgentSettings{ReadAt: readAt, Nova: &provider.NovaChoices{}}
	}
	var h hubSettings
	models, before := h.ask([]string{"a"})
	h.hearLocked(without(2), models, before)
	if got := h.hearLocked(with(1), models, before); got.Nova.GlobalInstructions != nil || h.current().Nova.GlobalInstructions != nil {
		t.Errorf("the older answer holds: %+v", h.current().Nova)
	}
	if h.hearLocked(with(3), models, before); h.current().Nova.GlobalInstructions == nil {
		t.Error("the newer answer to a question asked at the same time was dropped")
	}
	// The hub's clock may go back. A switch that it doesn't name stays.
	_, before = h.ask(nil)
	if h.hearLocked(without(1), models, before); h.current().Nova.GlobalInstructions != nil || h.current().Nova.PromptSuggestions == nil {
		t.Errorf("the answer to a later question gives %+v", h.current().Nova)
	}
}
