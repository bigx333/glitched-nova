package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
)

const (
	hubSettingsPath = hubRPCPrefix + "agent-settings"
	hubSettingsWait = 2 * time.Second // An agent's start waits for it.
)

// hubSettings is what this sandbox last heard of the user's choices on the hub.
// They are kept in memory only: the hub has them.
type hubSettings struct {
	mu     sync.Mutex
	last   provider.AgentSettings
	models []string // to ask for; only ever grows
	asked  int      // how many of them last knows about
}

// ask returns the models to ask the hub for, with more among them.
func (h *hubSettings) ask(more []string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range more {
		if !slices.Contains(h.models, m) {
			h.models = append(h.models, m)
		}
	}
	return slices.Clone(h.models)
}

// hubSettingsAsk is a sandbox's question.
type hubSettingsAsk struct {
	Models []string `json:"models"`
}

func (h *hubSettings) current() provider.AgentSettings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

// agentSettingsHere is the hub's side: what the user chose on this machine.
func (s *Server) agentSettingsHere(ctx context.Context, ask hubSettingsAsk) provider.AgentSettings {
	a := s.readAgentSettings().Answer(ask.Models)
	if prefs, err := s.store.GetPreferences(ctx); err == nil {
		a.Nova = &provider.NovaChoices{
			CompactBeforeExpire:  new(prefs.CompactBeforeExpireEnabled()),
			PromptSuggestions:    new(prefs.PromptSuggestionsEnabled()),
			AutoResumeAfterLimit: new(prefs.AutoResumeAfterLimitEnabled()),
		}
		s.instructionsForSandboxes(prefs, a.Nova)
	}
	return a
}

// longestInstruction is more than an agent can be started with anyway.
const longestInstruction = 100 << 10

// instructionsForSandboxes adds the user's own texts to give, unless the user keeps
// them here, and returns those that it holds back. One with a secret isn't sent
// with a gap: that could say something else.
func (s *Server) instructionsForSandboxes(prefs protocol.AppPreferences, give *provider.NovaChoices) (held []protocol.HeldText) {
	if !prefs.InstructionsOnSandboxesEnabled() {
		return nil
	}
	var known []string
	all, asked := false, false
	for _, text := range []struct {
		name, text string
		to         **string
	}{
		{"Global instructions", prefs.GlobalInstructions, &give.GlobalInstructions},
		{"Captain prompt", prefs.CaptainPrompt, &give.CaptainPrompt},
		{"Crew prompt", prefs.CrewPrompt, &give.CrewPrompt},
	} {
		if strings.TrimSpace(text.text) == "" {
			*text.to = new("")
			continue
		}
		if !asked {
			known, all = s.engine.SecretsEver()
			asked = true
		}
		why := ""
		switch found, ok := redact.Suspect(text.text, known); {
		case ok && found.Known:
			why = fmt.Sprintf("Line %d has the value of a saved secret.", found.Line)
		case ok:
			why = fmt.Sprintf("Line %d has something that looks like a password or a key.", found.Line)
		case !all:
			why = "Nova couldn't read all saved secrets to check for them."
		case len(text.text) > longestInstruction:
			why = "It is too long."
		default:
			*text.to = &text.text
			continue
		}
		held = append(held, protocol.HeldText{Name: text.name, Why: why})
	}
	return held
}

// shownPreferences is prefs for the apps.
func (s *Server) shownPreferences(prefs protocol.AppPreferences) protocol.AppPreferences {
	prefs.HeldFromSandboxes = nil
	if !s.onManagedSandbox() {
		prefs.HeldFromSandboxes = s.instructionsForSandboxes(prefs, new(provider.NovaChoices))
	}
	return prefs
}

// agentSettings is the sandbox's side. Without an answer in time, what the hub
// said before still holds. Machines that no hub made have settings of their own.
func (s *Server) agentSettings(ctx context.Context, driverID, model string) provider.AgentSettings {
	if !s.onManagedSandbox() {
		return provider.AgentSettings{}
	}
	wait := hubSettingsWait
	if s.fromHub.current() != (provider.AgentSettings{}) {
		wait = 0 // for a hub that is away
	}
	ctx, cancel := context.WithTimeout(ctx, hubSettingsWait)
	defer cancel()
	models := s.fromHub.ask(s.registry.ModelsToAskFor(ctx, driverID, model))
	body, _ := json.Marshal(hubSettingsAsk{models})
	status, raw, err := s.askHub(ctx, wait, hubSettingsPath, body)
	var reply hubReply
	var news provider.AgentSettings
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Error != nil || json.Unmarshal(reply.Result, &news) != nil {
		return s.fromHub.current()
	}
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	if len(models) < s.fromHub.asked {
		return s.fromHub.last // Another agent asked for more meanwhile.
	}
	s.fromHub.last, s.fromHub.asked = s.fromHub.last.Updated(news, models), len(models)
	if prefs, err := s.store.GetPreferences(ctx); err == nil {
		s.switchLocked(prefs)
	}
	return s.fromHub.last
}

// setSwitches goes by the hub on a sandbox, and else by prefs.
func (s *Server) setSwitches(prefs protocol.AppPreferences) {
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	s.switchLocked(prefs)
}

func (s *Server) switchLocked(prefs protocol.AppPreferences) {
	prefs = s.fromHub.last.Nova.Over(prefs)
	s.engine.SetIdleCompaction(prefs.CompactBeforeExpireEnabled())
	s.engine.SetPromptSuggestionsEnabled(prefs.PromptSuggestionsEnabled())
}

// resumesAfterLimit reports whether the user wants threads here to go on once a
// usage limit resets.
func (s *Server) resumesAfterLimit(ctx context.Context) bool {
	prefs, err := s.store.GetPreferences(ctx)
	return err == nil && s.fromHub.current().Nova.Over(prefs).AutoResumeAfterLimitEnabled()
}
