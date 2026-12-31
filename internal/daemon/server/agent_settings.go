package server

import (
	"context"
	"encoding/json"
	"net/http"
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
	mu   sync.Mutex
	last provider.AgentSettings
}

func (h *hubSettings) current() provider.AgentSettings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

// agentSettingsHere is the hub's side: what the user chose on this machine.
func (s *Server) agentSettingsHere(ctx context.Context) provider.AgentSettings {
	a := s.readAgentSettings()
	if prefs, err := s.store.GetPreferences(ctx); err == nil {
		on := prefs.CompactBeforeExpireEnabled()
		a.Nova = &provider.NovaChoices{CompactBeforeExpire: &on}
	}
	return a
}

// agentSettings is the sandbox's side. Without an answer in time, what the hub
// said before still holds. Machines that no hub made have settings of their own.
func (s *Server) agentSettings(ctx context.Context) provider.AgentSettings {
	if !s.onManagedSandbox() {
		return provider.AgentSettings{}
	}
	wait := hubSettingsWait
	if s.fromHub.current() != (provider.AgentSettings{}) {
		wait = 0 // for a hub that is away
	}
	ctx, cancel := context.WithTimeout(ctx, hubSettingsWait)
	defer cancel()
	status, raw, err := s.askHub(ctx, wait, hubSettingsPath, []byte("{}"))
	var reply hubReply
	var news provider.AgentSettings
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Error != nil || json.Unmarshal(reply.Result, &news) != nil {
		return s.fromHub.current()
	}
	s.fromHub.mu.Lock()
	defer s.fromHub.mu.Unlock()
	s.fromHub.last = s.fromHub.last.Updated(news)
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
