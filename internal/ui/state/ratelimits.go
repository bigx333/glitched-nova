package state

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// RateLimitPollInterval is how often a visible, active window asks the hub to
// refresh subscription usage. A refresh over a live session costs one frame
// on an open pipe; the hub throttles CLI spawns to one per 10 minutes, and
// streamed events plus turn-end probes keep values current between polls.
const RateLimitPollInterval = 60 * time.Second

// ThreadUsageMaxAge is how long a fetched usage.thread result is reused.
const ThreadUsageMaxAge = 30 * time.Second

// RateLimitWarnPercent and RateLimitCriticalPercent colour usage bars.
const (
	RateLimitWarnPercent     = 80.0
	RateLimitCriticalPercent = 95.0
)

func rateLimitHostKey(hostID string) string {
	h := strings.TrimSpace(hostID)
	if h == "" {
		return "local"
	}
	return h
}

// RateLimitKey keys AppState.RateLimits by host and provider.
func RateLimitKey(hostID, providerID string) string {
	return rateLimitHostKey(hostID) + "|" + strings.TrimSpace(providerID)
}

// UpsertRateLimits stores the latest usage of one provider account.
func (s *AppState) UpsertRateLimits(rl protocol.ProviderRateLimits) {
	if s == nil || strings.TrimSpace(rl.ProviderID) == "" {
		return
	}
	if s.RateLimits == nil {
		s.RateLimits = make(map[string]protocol.ProviderRateLimits)
	}
	rl.HostID = rateLimitHostKey(rl.HostID)
	s.RateLimits[RateLimitKey(rl.HostID, rl.ProviderID)] = rl
}

// SetRateLimits replaces the usage of every host listed in list.
func (s *AppState) SetRateLimits(list []protocol.ProviderRateLimits) {
	if s == nil {
		return
	}
	for _, rl := range list {
		s.UpsertRateLimits(rl)
	}
}

// RateLimitsFor returns the latest usage for providerID on hostID.
func (s *AppState) RateLimitsFor(hostID, providerID string) (protocol.ProviderRateLimits, bool) {
	if s == nil || s.RateLimits == nil {
		return protocol.ProviderRateLimits{}, false
	}
	rl, ok := s.RateLimits[RateLimitKey(hostID, providerID)]
	return rl, ok
}

// RateLimitsForHost returns the usage of every provider on hostID, sorted by
// provider ID.
func (s *AppState) RateLimitsForHost(hostID string) []protocol.ProviderRateLimits {
	if s == nil {
		return nil
	}
	key := rateLimitHostKey(hostID)
	var out []protocol.ProviderRateLimits
	for _, rl := range s.RateLimits {
		if rateLimitHostKey(rl.HostID) == key {
			out = append(out, rl)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProviderID < out[j].ProviderID })
	return out
}

// RateLimitsFetchedAt reports when provider.rateLimits last answered.
func (s *AppState) RateLimitsFetchedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.rateLimitsFetchedAt
}

// PollRateLimits fetches usage from the hub when it was never fetched, or
// (with active set, meaning the window is in front) when the last fetch is
// older than RateLimitPollInterval. force always fetches.
func (s *AppState) PollRateLimits(now time.Time, active, force bool) {
	if s == nil || s.Backend == nil || s.rateLimitsLoading {
		return
	}
	never := s.rateLimitsFetchedAt.IsZero()
	due := active && now.Sub(s.rateLimitsFetchedAt) >= RateLimitPollInterval
	if !force && !never && !due {
		return
	}
	s.rateLimitsLoading = true
	// The first fetch answers from the store immediately; later ones ask the
	// hub to refresh first.
	params := protocol.ProviderRateLimitsParams{Refresh: !never || force}
	var res protocol.ProviderRateLimitsResult
	s.runAsync(20*time.Second, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodProviderRateLimits, params, &res)
	}, func(err error) {
		s.rateLimitsLoading = false
		s.rateLimitsFetchedAt = now
		if err == nil {
			s.SetRateLimits(res.Providers)
		}
	})
}

// ThreadUsage returns the cached usage.thread result for threadID.
func (s *AppState) ThreadUsage(threadID string) (protocol.UsageThreadResult, bool) {
	if s == nil || s.threadUsage == nil {
		return protocol.UsageThreadResult{}, false
	}
	u, ok := s.threadUsage[threadID]
	return u, ok
}

// ThreadUsageLoading reports whether usage.thread is in flight for threadID.
func (s *AppState) ThreadUsageLoading(threadID string) bool {
	return s != nil && s.threadUsageLoading[threadID]
}

// FetchThreadUsage loads usage.thread for threadID unless a result younger
// than ThreadUsageMaxAge is cached.
func (s *AppState) FetchThreadUsage(threadID string, now time.Time) {
	tid := strings.TrimSpace(threadID)
	if s == nil || s.Backend == nil || tid == "" || s.threadUsageLoading[tid] {
		return
	}
	if at, ok := s.threadUsageAt[tid]; ok && now.Sub(at) < ThreadUsageMaxAge {
		return
	}
	if s.threadUsageLoading == nil {
		s.threadUsageLoading = make(map[string]bool)
		s.threadUsageAt = make(map[string]time.Time)
		s.threadUsage = make(map[string]protocol.UsageThreadResult)
	}
	s.threadUsageLoading[tid] = true
	var res protocol.UsageThreadResult
	s.runAsync(20*time.Second, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodUsageThread, protocol.IDParams{ID: tid}, &res)
	}, func(err error) {
		delete(s.threadUsageLoading, tid)
		s.threadUsageAt[tid] = now
		if err == nil {
			s.threadUsage[tid] = res
		}
	})
}

func (s *AppState) resetRateLimits() {
	s.RateLimits = make(map[string]protocol.ProviderRateLimits)
	s.rateLimitsFetchedAt = time.Time{}
	s.rateLimitsLoading = false
	s.threadUsage = nil
	s.threadUsageLoading = nil
	s.threadUsageAt = nil
}

// runAsync runs work off the UI thread when a window is attached and applies
// the result on it; headless (tests) it runs synchronously.
func (s *AppState) runAsync(timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if s.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		apply(work(ctx))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		s.Dispatch(func() { apply(err) })
	}()
}

// RateLimitLevel grades a usage percentage: 0 normal, 1 warning (>= 80%),
// 2 critical (>= 95%).
func RateLimitLevel(pct float64) int {
	switch {
	case pct >= RateLimitCriticalPercent:
		return 2
	case pct >= RateLimitWarnPercent:
		return 1
	}
	return 0
}

// RateLimitWindowPercent returns the window's usage when it is known and
// current: not stale, and not past its reset (after which the old value no
// longer applies).
func RateLimitWindowPercent(rl protocol.ProviderRateLimits, w protocol.RateLimitWindow, now time.Time) (float64, bool) {
	if rl.Stale || w.UsedPercent == nil {
		return 0, false
	}
	if w.ResetsAt != nil && !w.ResetsAt.After(now) {
		return 0, false
	}
	return *w.UsedPercent, true
}

// RateLimitChipWindows returns the account-wide session and weekly windows
// shown in the composer chip.
func RateLimitChipWindows(rl protocol.ProviderRateLimits) []protocol.RateLimitWindow {
	var out []protocol.RateLimitWindow
	for _, w := range rl.Windows {
		if w.Scope != "" {
			continue
		}
		if w.Kind == protocol.RateLimitSession || w.Kind == protocol.RateLimitWeekly {
			out = append(out, w)
		}
	}
	return out
}

// RateLimitChipText renders "5h 42% · 7d 18%". Unknown values show "—".
func RateLimitChipText(rl protocol.ProviderRateLimits, now time.Time) string {
	ws := RateLimitChipWindows(rl)
	if len(ws) == 0 {
		return "Limits —"
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		if pct, ok := RateLimitWindowPercent(rl, w, now); ok {
			parts = append(parts, w.ShortLabel()+" "+formatPercent(pct))
		} else {
			parts = append(parts, w.ShortLabel()+" —")
		}
	}
	return strings.Join(parts, " · ")
}

// RateLimitMaxLevel is the highest RateLimitLevel among the known windows.
func RateLimitMaxLevel(rl protocol.ProviderRateLimits, windows []protocol.RateLimitWindow, now time.Time) int {
	level := 0
	for _, w := range windows {
		if pct, ok := RateLimitWindowPercent(rl, w, now); ok {
			level = max(level, RateLimitLevel(pct))
		}
	}
	return level
}

func formatPercent(pct float64) string {
	return strconv.Itoa(int(pct+0.5)) + "%"
}

// FormatRateLimitPercent renders a known percentage as "42%".
func FormatRateLimitPercent(pct float64) string { return formatPercent(pct) }

// FormatDurationShort renders d as "2 hr 13 min", "3 days 4 hr" or "45 min".
func FormatDurationShort(d time.Duration) string {
	if d < time.Minute {
		return "<1 min"
	}
	mins := int(d.Round(time.Minute) / time.Minute)
	days, hrs, m := mins/(24*60), (mins/60)%24, mins%60
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	switch {
	case days > 0 && hrs > 0:
		return plural(days, "day", "days") + " " + strconv.Itoa(hrs) + " hr"
	case days > 0:
		return plural(days, "day", "days")
	case hrs > 0 && m > 0:
		return strconv.Itoa(hrs) + " hr " + strconv.Itoa(m) + " min"
	case hrs > 0:
		return strconv.Itoa(hrs) + " hr"
	}
	return strconv.Itoa(m) + " min"
}

// FormatResetsIn renders "Resets in 2 hr 13 min" for a future reset, or
// "Reset — refreshing" once it has passed.
func FormatResetsIn(resetsAt *time.Time, now time.Time) string {
	if resetsAt == nil {
		return ""
	}
	if !resetsAt.After(now) {
		return "Reset — refreshing"
	}
	return "Resets in " + FormatDurationShort(resetsAt.Sub(now))
}

// FormatLastSeen renders "just now", "5 min ago" or "2 days ago".
func FormatLastSeen(at *time.Time, now time.Time) string {
	if at == nil || at.IsZero() {
		return "never"
	}
	d := now.Sub(*at)
	if d < time.Minute {
		return "just now"
	}
	return FormatDurationShort(d) + " ago"
}
