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
		return provider.AgentSettings{ReadAt: readAt, Nova: &provider.NovaChoices{PromptSuggestions: new(true)}}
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
	// The hub's clock may go back.
	_, before = h.ask(nil)
	if h.hearLocked(without(1), models, before); h.current().Nova.GlobalInstructions != nil {
		t.Errorf("the answer to a later question gives %+v", h.current().Nova)
	}
	// An older hub knows neither the texts nor most switches.
	_, before = h.ask(nil)
	h.hearLocked(with(5), models, before)
	_, before = h.ask(nil)
	h.hearLocked(provider.AgentSettings{Nova: &provider.NovaChoices{CompactBeforeExpire: new(false)}}, models, before)
	if n := h.current().Nova; n.GlobalInstructions == nil || n.PromptSuggestions == nil || n.CompactBeforeExpire == nil {
		t.Errorf("an older hub leaves %+v", n)
	}
}

// An older answer adds only the models that the newer one says nothing about.
func TestAnOlderAnswerOfTheHubAddsItsModels(t *testing.T) {
	answer := func(readAt, compactAt int64, windows ...*int64) provider.AgentSettings {
		return provider.AgentSettings{ReadAt: readAt, Claude: &provider.ClaudeChoices{AutoCompactWindow: compactAt, AskedWindows: windows}}
	}
	var h hubSettings
	few, before := h.ask([]string{"claude-a"})
	more, _ := h.ask([]string{"claude-b"})
	h.hearLocked(answer(2, 300_000, new(int64(300_000))), few, before)
	got := h.hearLocked(answer(1, 200_000, new(int64(200_000)), new(int64(400_000))), more, before).Claude
	if got.AutoCompactWindow != 300_000 || got.ModelWindows["claude-a"] != 300_000 || got.ModelWindows["claude-b"] != 400_000 {
		t.Errorf("got %d, %v", got.AutoCompactWindow, got.ModelWindows)
	}
}
