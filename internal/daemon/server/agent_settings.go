package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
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
		compact, titles := prefs.CompactBeforeExpireEnabled(), prefs.WrittenTitlesEnabled()
		a.Nova = &provider.NovaChoices{CompactBeforeExpire: &compact, WrittenTitles: &titles}
	}
	return a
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
		last := s.fromHub.current()
		// The user may have turned off meanwhile what costs something.
		nova := provider.NovaChoices{}
		if last.Nova != nil {
			nova = *last.Nova
		}
		nova.WrittenTitles, last.Nova = new(false), &nova
		return last
	}
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	if len(models) < s.fromHub.asked {
		return s.fromHub.last // Another agent asked for more meanwhile.
	}
	s.fromHub.last, s.fromHub.asked = s.fromHub.last.Updated(news, models), len(models)
	if n := s.fromHub.last.Nova; n != nil && n.CompactBeforeExpire != nil {
		s.engine.SetIdleCompaction(*n.CompactBeforeExpire)
	}
	return s.fromHub.last
}

// setIdleCompaction goes by the hub on a sandbox, and else by prefs.
func (s *Server) setIdleCompaction(prefs protocol.AppPreferences) {
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	on := prefs.CompactBeforeExpireEnabled()
	if n := s.fromHub.last.Nova; n != nil && n.CompactBeforeExpire != nil {
		on = *n.CompactBeforeExpire
	}
	s.engine.SetIdleCompaction(on)
}
