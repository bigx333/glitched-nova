package server

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// handleProviderRateLimits answers with the names of pooled accounts, mostly email
// addresses: only clients with full access may call it.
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
		remote.Hosts = []string{hostID}
		return remote, nil
	}
	providerID := strings.TrimSpace(p.ProviderID)
	var remotes []protocol.Host
	if strings.TrimSpace(p.HostID) == "" {
		remotes = s.onlineRemoteHosts(ctx)
	}
	fanCtx, cancel := context.WithTimeout(ctx, rateLimitRefreshTimeout)
	defer cancel()

	var (
		localLimits  []protocol.ProviderRateLimits
		pooledLimits []protocol.ProviderRateLimits
		remoteSlices = make([][]protocol.ProviderRateLimits, len(remotes))
		answered     = make([]bool, len(remotes))
		wg           sync.WaitGroup
	)
	if s.registry != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p.Refresh {
				s.registry.RefreshRateLimits(fanCtx, providerID, true)
			}
			localLimits = stampRateLimitsHostID(s.registry.RateLimitSnapshot(providerID), hosts.LocalHostIDAlias)
		}()
	}
	if s.pool != nil {
		wg.Go(func() {
			if p.Refresh {
				s.pool.RefreshLimits(fanCtx, providerID)
			}
			// What the hub knows already counts, however long the refresh took.
			list, err := s.pool.UsageLimits(ctx, providerID)
			if err != nil {
				log.Printf("usage of the account pool: %v", err)
			}
			pooledLimits = stampRateLimitsHostID(list, hosts.LocalHostIDAlias)
		})
	}
	for i, h := range remotes {
		wg.Add(1)
		go func(idx int, hostID string) {
			defer wg.Done()
			var remote protocol.ProviderRateLimitsResult
			rp := protocol.ProviderRateLimitsParams{HostID: hosts.LocalHostIDAlias, ProviderID: providerID, Refresh: p.Refresh}
			if err := s.proxyTypedRPC(fanCtx, hostID, protocol.MethodProviderRateLimits, rp, &remote); err == nil {
				remoteSlices[idx], answered[idx] = stampRateLimitsHostID(remote.Providers, hostID), true
			}
		}(i, h.ID)
	}
	wg.Wait()

	if s.pool != nil {
		// What a session reported while the pool served it is about an account
		// that may be off or gone by now, unless it is another pool's.
		localLimits = slices.DeleteFunc(localLimits, func(rl protocol.ProviderRateLimits) bool {
			return rl.Pooled && !s.pool.UsesParent(ctx, rl.ProviderID) &&
				!slices.ContainsFunc(pooledLimits, func(p protocol.ProviderRateLimits) bool { return p.AccountKey != "" && p.AccountKey == rl.AccountKey })
		})
	}
	// An app that keeps one entry per host and provider keeps the last.
	all := make([]protocol.ProviderRateLimits, 0, len(localLimits)+len(pooledLimits))
	all = append(all, localLimits...)
	all = append(all, pooledLimits...)
	complete := []string{hosts.LocalHostIDAlias}
	for i, rs := range remoteSlices {
		all = append(all, rs...)
		if answered[i] {
			complete = append(complete, remotes[i].ID)
		}
	}
	return protocol.ProviderRateLimitsResult{Providers: all, Hosts: complete}, nil
}

// poolUsageDelay gathers changes of the pool's usage, which can come with
// every request, into one look at it.
const poolUsageDelay = 2 * time.Second

// poolUsageChanged tells the apps to load the usage again if that of the pool's
// accounts is another one than they were told of. The event itself has no
// usage: it goes to every client, whatever that may see.
func (s *Server) poolUsageChanged() {
	if s.shutting.Load() || !s.poolUsagePending.CompareAndSwap(false, true) {
		return
	}
	time.AfterFunc(poolUsageDelay, func() { s.goCleanup(s.tellPoolUsage) })
}

func (s *Server) tellPoolUsage() {
	// One at a time, so that an older look doesn't replace a newer one. A change
	// from here on gets a look of its own.
	s.poolUsageMu.Lock()
	defer s.poolUsageMu.Unlock()
	s.poolUsagePending.Store(false)
	list, err := s.pool.UsageLimits(context.Background(), "")
	if err != nil {
		return
	}
	for i := range list { // Only what somebody sees change counts.
		list[i].UpdatedAt = nil
		for j, w := range list[i].Windows {
			if w.UsedPercent != nil {
				used := math.Round(*w.UsedPercent)
				list[i].Windows[j].UsedPercent = &used
			}
		}
	}
	slices.SortFunc(list, func(a, b protocol.ProviderRateLimits) int { return cmp.Compare(a.PoolAccountID, b.PoolAccountID) })
	raw, _ := json.Marshal(list)
	same := string(raw) == s.poolUsageSeen
	s.poolUsageSeen = string(raw)
	if hub := s.engine.Hub(); !same && hub != nil {
		hub.PublishDelta(protocol.DeltaEvent{Kind: protocol.DeltaProviderRateLimits, Timestamp: time.Now().UTC()})
	}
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
			for _, known := range s.registry.RateLimitSnapshot(rl.ProviderID) {
				if known.Pooled == rl.Pooled {
					rl.PlanLabel = known.PlanLabel
				}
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
