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

// Auto-resume after a usage limit (opt-in: AppPreferences.AutoResumeAfterLimit).

const (
	// limitResumeMaxWait skips resets further out than a week plus a day:
	// those are not a session or weekly window.
	limitResumeMaxWait = 8 * 24 * time.Hour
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
	s.armLimitResume(threadID, limitResumeSettle, func(*limitResumeTimer) { s.evaluateLimitResume(threadID, runID) })
}

func (s *Server) armLimitResume(threadID string, after time.Duration, fn func(t *limitResumeTimer)) {
	s.limitResumeMu.Lock()
	defer s.limitResumeMu.Unlock()
	if s.shutting.Load() {
		return
	}
	if s.limitResumeTimers == nil {
		s.limitResumeTimers = make(map[string]*limitResumeTimer)
	}
	if old := s.limitResumeTimers[threadID]; old != nil {
		old.timer.Stop()
	}
	t := &limitResumeTimer{}
	// The callback reads only t itself, set before the map holds it.
	t.timer = time.AfterFunc(after, func() { fn(t) })
	s.limitResumeTimers[threadID] = t
}

func (s *Server) stopLimitResumes() {
	s.limitResumeMu.Lock()
	defer s.limitResumeMu.Unlock()
	for id, t := range s.limitResumeTimers {
		t.timer.Stop()
		delete(s.limitResumeTimers, id)
	}
}

// usageLimitError reports whether a run error reads as a subscription usage
// limit: "Claude AI usage limit reached", "You've hit your session limit",
// Codex's usageLimitExceeded, "rate limit exceeded".
func usageLimitError(msg string) bool {
	m := strings.ToLower(msg)
	if !strings.Contains(m, "limit") {
		return false
	}
	for _, q := range []string{"usage", "hit your", "reached", "rate", "exceeded"} {
		if strings.Contains(m, q) {
			return true
		}
	}
	return false
}

// limitResumeTarget reports when threadID's provider limit resets, if the
// thread is still waiting on the run that hit it.
func (s *Server) limitResumeTarget(ctx context.Context, threadID, runID string) (time.Time, bool) {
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
	if !duringRun && !usageLimitError(last.Error) {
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
	if !rejected || w.ResetsAt == nil || w.ResetsAt.Sub(now) > limitResumeMaxWait {
		return time.Time{}, false
	}
	return *w.ResetsAt, true
}

func (s *Server) evaluateLimitResume(threadID, runID string) {
	if s.shutting.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resetAt, ok := s.limitResumeTarget(ctx, threadID, runID)
	if !ok {
		return
	}
	wait := resetAt.Sub(limitResumeNow()) + limitResumeGrace
	s.armLimitResume(threadID, wait, func(t *limitResumeTimer) { s.fireLimitResume(threadID, runID, t) })
}

func (s *Server) fireLimitResume(threadID, runID string, self *limitResumeTimer) {
	if s.shutting.Load() {
		return
	}
	s.limitResumeMu.Lock()
	current := s.limitResumeTimers[threadID] == self
	if current {
		delete(s.limitResumeTimers, threadID)
	}
	s.limitResumeMu.Unlock()
	// A newer arm replaced this timer after it fired: that one decides.
	if !current {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Re-check everything: the user may have sent a message, archived the
	// thread or turned the setting off while we waited. A still-rejected
	// window (a later reset) re-arms instead of sending.
	if _, stillLimited := s.limitResumeTarget(ctx, threadID, runID); stillLimited {
		s.evaluateLimitResume(threadID, runID)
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
	_, _ = s.engine.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: threadID, Text: limitResumePrompt})
}
