package server

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// rateLimitRefreshTimeout bounds how long provider.rateLimits waits for a
// refresh before answering with what the store has.
const rateLimitRefreshTimeout = 12 * time.Second

func stampRateLimitsHostID(in []protocol.ProviderRateLimits, hostID string) []protocol.ProviderRateLimits {
	out := make([]protocol.ProviderRateLimits, len(in))
	for i, rl := range in {
		rl.HostID = hostID
		out[i] = rl
	}
	return out
}

func (s *Server) handleProviderRateLimits(ctx context.Context, req protocol.Request) (any, error) {
	var p protocol.ProviderRateLimitsParams
	if len(req.Params) > 0 {
		var err error
		p, err = decodeParams[protocol.ProviderRateLimitsParams](req.Params)
		if err != nil {
			return nil, err
		}
	}
	if s.isRemoteHost(p.HostID) {
		hostID := p.HostID
		p.HostID = hosts.LocalHostIDAlias
		var remote protocol.ProviderRateLimitsResult
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProviderRateLimits, p, &remote); err != nil {
			return nil, err
		}
		remote.Providers = stampRateLimitsHostID(remote.Providers, hostID)
		return remote, nil
	}
	providerID := strings.TrimSpace(p.ProviderID)
	if p.Refresh && s.registry != nil {
		refreshCtx, cancel := context.WithTimeout(ctx, rateLimitRefreshTimeout)
		s.registry.RefreshRateLimits(refreshCtx, providerID, true)
		cancel()
	}
	var all []protocol.ProviderRateLimits
	if s.registry != nil {
		all = stampRateLimitsHostID(s.registry.RateLimitSnapshot(providerID), hosts.LocalHostIDAlias)
	}
	if strings.TrimSpace(p.HostID) == "" {
		for _, h := range s.onlineRemoteHosts(ctx) {
			var remote protocol.ProviderRateLimitsResult
			rp := protocol.ProviderRateLimitsParams{HostID: hosts.LocalHostIDAlias, ProviderID: providerID, Refresh: p.Refresh}
			if err := s.proxyTypedRPC(ctx, h.ID, protocol.MethodProviderRateLimits, rp, &remote); err == nil {
				all = append(all, stampRateLimitsHostID(remote.Providers, h.ID)...)
			}
		}
	}
	if all == nil {
		all = []protocol.ProviderRateLimits{}
	}
	return protocol.ProviderRateLimitsResult{Providers: all}, nil
}

// wireRateLimits restores persisted usage and pushes every change to
// subscribers as a DeltaProviderRateLimits event.
func (s *Server) wireRateLimits(dataDir string) {
	if s.registry == nil || s.engine == nil {
		return
	}
	store := s.registry.RateLimits()
	if dataDir != "" {
		store.SetPath(rateLimitsPath(dataDir))
		store.Load()
	}
	store.OnChange(func(rl protocol.ProviderRateLimits) {
		hub := s.engine.Hub()
		if hub == nil {
			return
		}
		rl.HostID = hosts.LocalHostIDAlias
		if rl.PlanLabel == "" {
			if snap := s.registry.RateLimitSnapshot(rl.ProviderID); len(snap) == 1 {
				rl.PlanLabel = snap[0].PlanLabel
			}
		}
		hub.PublishDelta(protocol.DeltaEvent{
			Kind:       protocol.DeltaProviderRateLimits,
			Timestamp:  time.Now().UTC(),
			RateLimits: &rl,
		})
	})
}

func rateLimitsPath(dataDir string) string {
	return filepath.Join(dataDir, "provider-rate-limits.json")
}
