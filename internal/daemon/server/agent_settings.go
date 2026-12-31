package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
)

const (
	hubSettingsPath = hubRPCPrefix + "agent-settings"
	hubSettingsWait = 2 * time.Second // An agent's start waits for it.
)

// hubSettings is what this sandbox last heard of the user's choices on the hub.
// They are kept in memory only, as the hub has them, except for the rules: those
// also hold after a restart while the hub is away.
type hubSettings struct {
	mu     sync.Mutex
	last   provider.AgentSettings
	models []string // to ask for; only ever grows
	heard  int      // answers so far
	about  int      // how many of models last is about

	rulesFile string // "" to keep none
	saved     savedRules
}

// savedRules are the rules of an AgentSettings, by the same names.
type savedRules struct {
	Rules        *provider.ClaudeRules `json:"claudeRules"`
	RulesUnknown bool                  `json:"claudeRulesUnknown,omitempty"`
}

// loadRules reads the rules from before a restart.
func (h *hubSettings) loadRules(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rulesFile, h.last.RulesUnknown = path, true
	var was savedRules
	if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &was) == nil && was.Rules != nil {
		h.saved, h.last.Rules, h.last.RulesUnknown = was, was.Rules, was.RulesUnknown
	}
}

func (h *hubSettings) saveRulesLocked() {
	rules := savedRules{h.last.Rules, h.last.RulesUnknown}
	if h.rulesFile == "" || rules.Rules == nil || reflect.DeepEqual(rules, h.saved) {
		return
	}
	raw, err := json.Marshal(rules)
	if err == nil {
		err = lifecycle.WriteFileAtomic(h.rulesFile, raw, 0o600)
	}
	if err != nil {
		log.Printf("server: the hub's rules for Claude Code were not saved: %v", err)
		return
	}
	h.saved = rules
}

// ask returns the models to ask the hub for, with more among them, and how many
// answers there were before this question.
func (h *hubSettings) ask(more []string) ([]string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range more {
		if !slices.Contains(h.models, m) {
			h.models = append(h.models, m)
		}
	}
	return slices.Clone(h.models), h.heard
}

// hearLocked takes an answer of the hub to a question for models, asked after
// heard answers, and returns what holds for whoever asked. Of questions that
// overlapped, the answer that the hub read last counts, not the last to arrive.
func (h *hubSettings) hearLocked(news provider.AgentSettings, models []string, heard int) provider.AgentSettings {
	updated := h.last.Updated(news, models)
	if heard == h.heard || news.ReadAt > h.last.ReadAt {
		h.last, h.about = updated, len(models)
		h.heard++
		h.saveRulesLocked()
		return h.last
	}
	// Only what it says about more models is news.
	if h.last.Claude != nil && updated.Claude != nil && len(models) > h.about {
		c := *h.last.Claude
		c.ModelWindows = maps.Clone(c.ModelWindows)
		for _, m := range models[h.about:] {
			if w, ok := updated.Claude.ModelWindows[m]; ok {
				if c.ModelWindows == nil {
					c.ModelWindows = make(map[string]int64)
				}
				c.ModelWindows[m] = w
			}
		}
		h.last.Claude, h.about = &c, len(models)
	}
	return h.last
}

// hubSettingsAsk is a sandbox's question.
type hubSettingsAsk struct {
	Models []string `json:"models"`
}

func (h *hubSettings) hasHeard() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.heard > 0
}

func (h *hubSettings) current() provider.AgentSettings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

// agentSettingsHere is the hub's side: what the user chose on this machine.
func (s *Server) agentSettingsHere(ctx context.Context, ask hubSettingsAsk) provider.AgentSettings {
	s.hubAnswers.Lock()
	defer s.hubAnswers.Unlock()
	s.lastHubAnswer = max(s.lastHubAnswer+1, time.Now().UnixNano())
	a := s.readAgentSettings().Answer(ask.Models)
	a.ReadAt = s.lastHubAnswer
	if prefs, err := s.store.GetPreferences(ctx); err == nil {
		a.Nova = &provider.NovaChoices{
			CompactBeforeExpire:  new(prefs.CompactBeforeExpireEnabled()),
			PromptSuggestions:    new(prefs.PromptSuggestionsEnabled()),
			AutoResumeAfterLimit: new(prefs.AutoResumeAfterLimitEnabled()),
			WrittenTitles:        new(prefs.WrittenTitlesEnabled()),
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
		if len(text.text) > longestInstruction {
			held = append(held, protocol.HeldText{Name: text.name, Why: "It is too long."})
			continue
		}
		why := ""
		switch found, ok := redact.Suspect(text.text, known); {
		case ok && found.Known:
			why = fmt.Sprintf("Line %d has the value of a saved secret.", found.Line)
		case ok:
			why = fmt.Sprintf("Line %d has something that looks like a password or a key.", found.Line)
		case !all:
			why = "Nova couldn't read all saved secrets to check for them."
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
	if s.fromHub.hasHeard() {
		wait = 0 // for a hub that is away
	}
	ctx, cancel := context.WithTimeout(ctx, hubSettingsWait)
	defer cancel()
	models, heard := s.fromHub.ask(s.registry.ModelsToAskFor(ctx, driverID, model))
	body, _ := json.Marshal(hubSettingsAsk{models})
	status, raw, err := s.askHub(ctx, wait, hubSettingsPath, body)
	var reply hubReply
	var news provider.AgentSettings
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Error != nil || json.Unmarshal(reply.Result, &news) != nil {
		last := s.fromHub.current()
		// The user may have turned off meanwhile what costs something.
		nova := provider.NovaChoices{}
		if last.Nova != nil {
			nova = *last.Nova
		}
		nova.WrittenTitles, nova.Old, last.Nova = new(false), true, &nova
		return last
	}
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	settings := s.fromHub.hearLocked(news, models, heard)
	if prefs, err := s.store.GetPreferences(ctx); err == nil {
		go s.switchLocked(prefs)() // An agent that hangs may not hold up this one.
	}
	if n := s.fromHub.last.Nova; n != nil && n.AutoResumeAfterLimit != nil {
		if err := s.keepContinueAfterLimit(ctx, *n.AutoResumeAfterLimit); err != nil {
			log.Printf("server: keep the hub's setting for usage limits: %v", err)
			old := *n
			old.Old, settings.Nova = true, &old // Nothing goes on by the one from before.
		}
	}
	return settings
}

// keepContinueAfterLimit makes the hub's setting this sandbox's own, by which the runs
// here go that wait for a usage limit to reset.
func (s *Server) keepContinueAfterLimit(ctx context.Context, on bool) error {
	prefs, err := s.store.GetPreferences(ctx)
	if err == nil && prefs.AutoResumeAfterLimitEnabled() != on {
		_, err = s.store.UpdatePreferences(ctx, fmt.Appendf(nil, `{"autoResumeAfterLimit":%t}`, on))
	}
	return err
}

// setSwitches goes by the hub on a sandbox, and else by prefs.
func (s *Server) setSwitches(prefs protocol.AppPreferences) {
	s.fromHub.mu.Lock()
	tell := s.switchLocked(prefs)
	s.fromHub.mu.Unlock()
	tell()
}

// switchLocked needs fromHub.mu, and tell, which can wait for an agent, runs without.
func (s *Server) switchLocked(prefs protocol.AppPreferences) (tell func()) {
	prefs = s.fromHub.last.Nova.Over(prefs)
	s.engine.SetIdleCompaction(prefs.CompactBeforeExpireEnabled())
	return s.engine.SwitchPromptSuggestions(prefs.PromptSuggestionsEnabled())
}
