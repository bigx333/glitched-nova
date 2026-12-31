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
		for _, id := range []protocol.PoolProvider{protocol.PoolProviderClaude, protocol.PoolProviderCodex} {
			if (providerID == "" || providerID == string(id)) && s.pool.UsesParent(ctx, string(id)) &&
				!slices.ContainsFunc(localLimits, func(rl protocol.ProviderRateLimits) bool { return rl.Pooled && rl.ProviderID == string(id) }) {
				localLimits = append(localLimits, protocol.ProviderRateLimits{
					ProviderID: string(id), HostID: hosts.LocalHostIDAlias, Pooled: true,
					Unavailable: "Nova uses another machine's account pool here. Settings → Account pool there shows the usage.",
				})
			}
		}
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

const (
	limitResumePrompt  = "Continue where you left off. (Resumed automatically after the usage limit reset.)"
)

var (
	// limitResumeSettle waits for the rate-limit frame that explains a
	// failed run, which may land just after the run ends.
	limitResumeSettle = 3 * time.Second
	// limitResumeGrace is added after the reported reset so the first
	// request isn't refused by a clock skew.
	limitResumeGrace = 90 * time.Second
)

// limitResumeNow is the clock auto-resume reads; tests pin it.
var limitResumeNow = time.Now

// limitResumeTimer is one pending auto-resume step. Its identity tells a
// firing timer whether it is still the thread's current one.
type limitResumeTimer struct{ timer *time.Timer }

// scheduleLimitResume runs on every run end. When auto-resume is on and the
// run failed because of a usage limit, it schedules a "continue" message for
// just after the limit resets. Timers live in memory only: a hub restart
// drops them (the setting's description says so).
func (s *Server) scheduleLimitResume(threadID, runID string, status protocol.RunStatus, _ string) {
	if status != protocol.RunStatusFailed || s.shutting.Load() || s.store == nil || s.registry == nil {
		return
	}
	s.armLimitResume(threadID, limitResumeSettle, func(baseCtx context.Context) { s.evaluateLimitResume(baseCtx, threadID, runID) })
}

func (s *Server) armLimitResume(threadID string, after time.Duration, fn func(ctx context.Context)) {
	s.limitResumeMu.Lock()
	defer s.limitResumeMu.Unlock()
	if s.shutting.Load() {
		return
	}
	if s.limitResumeTimers == nil {
		s.limitResumeTimers = make(map[string]*limitResumeTimer)
	}
	if s.limitResumeCtx == nil {
		s.limitResumeCtx, s.limitResumeCancel = context.WithCancel(context.Background())
	}
	if old := s.limitResumeTimers[threadID]; old != nil {
		old.timer.Stop()
	}
	baseCtx := s.limitResumeCtx
	t := &limitResumeTimer{}
	// Claim the map slot and register on limitResumeWG under limitResumeMu so
	// stopLimitResumes cannot miss an in-flight callback, and superseded
	// timers drop cleanly.
	t.timer = time.AfterFunc(after, func() {
		s.limitResumeMu.Lock()
		if s.shutting.Load() || s.limitResumeTimers[threadID] != t {
			s.limitResumeMu.Unlock()
			return
		}
		delete(s.limitResumeTimers, threadID)
		s.limitResumeWG.Add(1)
		s.limitResumeMu.Unlock()
		defer s.limitResumeWG.Done()
		fn(baseCtx)
	})
	s.limitResumeTimers[threadID] = t
}

func (s *Server) stopLimitResumes() {
	s.limitResumeMu.Lock()
	for id, t := range s.limitResumeTimers {
		t.timer.Stop()
		delete(s.limitResumeTimers, id)
	}
	cancel := s.limitResumeCancel
	s.limitResumeCancel = nil
	s.limitResumeCtx = nil
	s.limitResumeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.limitResumeWG.Wait()
}

// limitResumeTarget reports when threadID's provider limit resets, if the
// thread is still waiting on the run that hit it. With orEnded a limit counts
// too that has reset since the run ended, as when the machine slept meanwhile.
func (s *Server) limitResumeTarget(ctx context.Context, threadID, runID string, orEnded bool) (time.Time, bool) {
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil || !prefs.AutoResumeAfterLimitEnabled() {
		return time.Time{}, false
	}
	th, err := s.store.GetThread(ctx, threadID)
	if err != nil || th.Archived || th.ActiveRunID != "" {
		return time.Time{}, false
	}
	runs, err := s.store.ListRuns(ctx, threadID)
	if err != nil || len(runs) == 0 {
		return time.Time{}, false
	}
	last := runs[len(runs)-1]
	// Anything newer than the failed run means someone already moved on.
	if last.ID != runID || last.Status != protocol.RunStatusFailed {
		return time.Time{}, false
	}
	providerID := strings.TrimSpace(last.ProviderID)
	if providerID == "" {
		providerID = strings.TrimSpace(th.ProviderID)
	}
	// Only a run the limit stopped: the provider reported a rejection while
	// it ran, or its error says so. Any other failure while some window
	// happens to be exhausted is not ours to retry.
	rejectedAt := s.registry.RateLimits().LastRejectedAt(providerID)
	duringRun := !rejectedAt.IsZero() && !rejectedAt.Before(last.StartedAt)
	if !duringRun && !protocol.IsUsageLimitError(last.Error) {
		return time.Time{}, false
	}
	rl, ok := s.registry.RateLimits().Get(providerID)
	if !ok {
		return time.Time{}, false
	}
	modelID := strings.TrimSpace(last.ModelID)
	if modelID == "" {
		modelID = strings.TrimSpace(th.ModelID)
	}
	now := limitResumeNow()
	w, rejected := rl.RejectedWindow(now, modelID)
	if !rejected && orEnded && last.CompletedAt != nil {
		// Which limit held when the run ended?
		then, _ := s.registry.RateLimits().GetAsOf(providerID, *last.CompletedAt)
		w, rejected = then.RejectedWindow(*last.CompletedAt, modelID)
	}
	if !rejected || w.ResetsAt == nil || w.ResetsAt.Sub(now) > protocol.LimitResumeMaxWait {
		return time.Time{}, false
	}
	return *w.ResetsAt, true
}

func (s *Server) evaluateLimitResume(baseCtx context.Context, threadID, runID string) {
	if s.shutting.Load() || baseCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
	defer cancel()
	resetAt, ok := s.limitResumeTarget(ctx, threadID, runID, true)
	if !ok {
		return
	}
	wait := max(0, resetAt.Sub(limitResumeNow())+limitResumeGrace)
	s.armLimitResume(threadID, wait, func(nextCtx context.Context) { s.fireLimitResume(nextCtx, threadID, runID) })
}

func (s *Server) fireLimitResume(baseCtx context.Context, threadID, runID string) {
	if s.shutting.Load() || baseCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
	defer cancel()
	// Re-check everything: the user may have sent a message, archived the
	// thread or turned the setting off while we waited. A still-rejected
	// window (a later reset) re-arms instead of sending.
	if _, stillLimited := s.limitResumeTarget(ctx, threadID, runID, false); stillLimited {
		s.evaluateLimitResume(baseCtx, threadID, runID)
		return
	}
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil || !prefs.AutoResumeAfterLimitEnabled() {
		return
	}
	th, err := s.store.GetThread(ctx, threadID)
	if err != nil || th.Archived || th.ActiveRunID != "" {
		return
	}
	runs, err := s.store.ListRuns(ctx, threadID)
	if err != nil || len(runs) == 0 || runs[len(runs)-1].ID != runID {
		return
	}
	if s.shutting.Load() || ctx.Err() != nil {
		return
	}
	_, _ = s.engine.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: threadID, Text: limitResumePrompt})
}
