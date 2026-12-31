package state

import (
	"context"
	"errors"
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

// RateLimitRetryInterval is how long polls wait after a failed fetch, so a
// view polling on every render does not retry in a loop.
const RateLimitRetryInterval = 10 * time.Second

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

// UsageKey keys AppState.RateLimits by account: a host can have several of one
// provider in its account pool, besides the login of its own CLI.
func UsageKey(rl protocol.ProviderRateLimits) string {
	key := RateLimitKey(rl.HostID, rl.ProviderID)
	switch {
	case rl.PoolAccountID != "":
		return key + "|" + rl.PoolAccountID
	case rl.Pooled:
		return key + "|pooled"
	}
	return key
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
	s.RateLimits[UsageKey(rl)] = rl
	s.Touch(DomainData)
}

// replaceRateLimits stores the hub's answer. Accounts of an account pool that it
// doesn't list any more, of the hub or of another host in it, are gone.
func (s *AppState) replaceRateLimits(list []protocol.ProviderRateLimits) {
	answered := map[string]bool{"local": true}
	for _, rl := range list {
		answered[rateLimitHostKey(rl.HostID)] = true
	}
	for key, rl := range s.RateLimits {
		if answered[rl.HostID] && (rl.PoolAccountID != "" || rl.Pooled) {
			delete(s.RateLimits, key)
		}
	}
	s.SetRateLimits(list)
}

// SetRateLimits stores the usage of each account in list.
func (s *AppState) SetRateLimits(list []protocol.ProviderRateLimits) {
	if s == nil {
		return
	}
	for _, rl := range list {
		s.UpsertRateLimits(rl)
	}
	s.Touch(DomainData)
}

// RateLimitsFor returns the latest usage that the sessions of providerID on
// hostID reported.
func (s *AppState) RateLimitsFor(hostID, providerID string) (protocol.ProviderRateLimits, bool) {
	if s == nil || s.RateLimits == nil {
		return protocol.ProviderRateLimits{}, false
	}
	own := protocol.ProviderRateLimits{HostID: hostID, ProviderID: providerID}
	rl, ok := s.RateLimits[UsageKey(own)]
	own.Pooled = true
	if pooled, has := s.RateLimits[UsageKey(own)]; has && (rl.UpdatedAt == nil || pooled.UpdatedAt != nil && pooled.UpdatedAt.After(*rl.UpdatedAt)) {
		return pooled, true
	}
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

// RateLimitsLoading reports whether a provider.rateLimits call is in flight.
func (s *AppState) RateLimitsLoading() bool { return s != nil && s.rateLimitsLoading }

// RateLimitsFailed reports whether the last provider.rateLimits call failed in
// a way that a retry may fix.
func (s *AppState) RateLimitsFailed() bool { return s != nil && !s.rateLimitsFailedAt.IsZero() }

// PollRateLimits fetches usage from the hub when it was never fetched, or
// (with active set, meaning the window is in front) when the last fetch is
// older than RateLimitPollInterval. force always fetches. After a failed
// fetch, polls other than forced ones wait RateLimitRetryInterval.
func (s *AppState) PollRateLimits(now time.Time, active, force bool) {
	if !s.canFetchRateLimits() {
		return
	}
	never := s.rateLimitsFetchedAt.IsZero()
	due := active && now.Sub(s.rateLimitsFetchedAt) >= RateLimitPollInterval
	if !force && (s.rateLimitsRefused || (!never && !due) || now.Sub(s.rateLimitsFailedAt) < RateLimitRetryInterval) {
		return
	}
	// The first fetch answers from the store immediately; later ones ask the
	// hub to refresh first.
	s.fetchRateLimits(now, !never || force)
}

// RateLimitRetryIn reports, while no load has succeeded and the last one
// failed, how long until a poll may retry. It is false while a poll could not
// run (a call in flight, disconnected): the reconnect's hydration reloads.
func (s *AppState) RateLimitRetryIn(now time.Time) (time.Duration, bool) {
	if !s.canFetchRateLimits() || !s.rateLimitsFetchedAt.IsZero() || s.rateLimitsFailedAt.IsZero() {
		return 0, false
	}
	return max(s.rateLimitsFailedAt.Add(RateLimitRetryInterval).Sub(now), time.Second), true
}

// ReloadRateLimits fetches usage from the hub's store, whenever it was last
// fetched: hydration calls it on every connect, so a reconnect picks up the
// deltas missed while offline and a failed load is retried.
func (s *AppState) ReloadRateLimits(now time.Time) {
	if s.RateLimitsLoading() {
		s.rateLimitsAgain = true // The answer may be from before.
	} else if s.canFetchRateLimits() {
		s.fetchRateLimits(now, false)
	}
}

func (s *AppState) canFetchRateLimits() bool {
	if s == nil || s.Backend == nil || s.rateLimitsLoading {
		return false
	}
	return s.Connection == "" || s.Connection == ConnConnected
}

func (s *AppState) fetchRateLimits(now time.Time, refresh bool) {
	s.rateLimitsLoading = true
	s.Touch(DomainData)
	params := protocol.ProviderRateLimitsParams{Refresh: refresh}
	var res protocol.ProviderRateLimitsResult
	gen := s.rateLimitGen
	clock := s.rateLimitClock
	if clock == nil {
		clock = time.Now
	}
	started := clock()
	s.runAsync(20*time.Second, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodProviderRateLimits, params, &res)
	}, func(err error) {
		// A hub switch since the call: the answer belongs to the old hub.
		if gen != s.rateLimitGen {
			return
		}
		s.rateLimitsLoading = false
		// Timed when applied, however long the call took.
		applied := now.Add(clock().Sub(started))
		switch {
		case errors.Is(err, ErrBackendUnavailable) || IsPermanentRPCError(err):
			// No client or permanent RPC error: nothing to retry until reconnect or manual refresh.
			s.rateLimitsFailedAt, s.rateLimitsRefused = time.Time{}, !errors.Is(err, ErrBackendUnavailable)
		case err != nil:
			// Not fetched: the next reload retries, polls after a back-off.
			s.rateLimitsFailedAt, s.rateLimitsRefused = applied, false
		default:
			s.rateLimitsFetchedAt = applied
			s.rateLimitsFailedAt, s.rateLimitsRefused = time.Time{}, false
			s.replaceRateLimits(res.Providers)
		}
		s.Touch(DomainData)
		if again := s.rateLimitsAgain; again {
			s.rateLimitsAgain = false
			if err == nil { // Else a retry follows anyway.
				s.ReloadRateLimits(applied)
			}
		}
	})
}

// IsPermanentRPCError reports an RPC error that retrying cannot fix: not
// found, unsupported, forbidden or unauthorized, unless marked retryable.
func IsPermanentRPCError(err error) bool {
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Retryable {
		return false
	}
	switch rpcErr.Code {
	case protocol.ErrCodeNotFound,
		protocol.ErrCodeUnsupported,
		protocol.ErrCodeForbidden,
		protocol.ErrCodeUnauthorized:
		return true
	}
	return false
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
		s.resetThreadUsage()
	}
	s.threadUsageLoading[tid] = true
	s.Touch(DomainData)
	var res protocol.UsageThreadResult
	gen := s.rateLimitGen
	s.runAsync(20*time.Second, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodUsageThread, protocol.IDParams{ID: tid}, &res)
	}, func(err error) {
		if gen != s.rateLimitGen {
			return
		}
		delete(s.threadUsageLoading, tid)
		s.threadUsageAt[tid] = now
		if err == nil {
			s.threadUsage[tid] = res
		}
		s.Touch(DomainData)
	})
}

// resetRateLimits forgets the previous hub's usage on a hub switch. Bumping
// rateLimitGen drops the answers of calls still in flight to the old hub; the
// new hub's hydration reloads its values.
func (s *AppState) resetRateLimits() {
	s.rateLimitGen++
	s.RateLimits = make(map[string]protocol.ProviderRateLimits)
	s.rateLimitsFetchedAt = time.Time{}
	s.rateLimitsFailedAt = time.Time{}
	s.rateLimitsLoading, s.rateLimitsRefused, s.rateLimitsAgain = false, false, false
	s.resetThreadUsage()
}

func (s *AppState) resetThreadUsage() {
	s.threadUsage = make(map[string]protocol.UsageThreadResult)
	s.threadUsageLoading = make(map[string]bool)
	s.threadUsageAt = make(map[string]time.Time)
}

// forgetThreadUsage drops the cached usage of a removed thread.
func (s *AppState) forgetThreadUsage(threadID string) {
	delete(s.threadUsage, threadID)
	delete(s.threadUsageLoading, threadID)
	delete(s.threadUsageAt, threadID)
}

// RateLimitRefreshIn is how long until usage shown now changes on its own:
// the next minute of a "Resets in" countdown, the next poll, or
// RateLimitNextChange. Views showing usage pass it to Context.After so they
// redraw then rather than every frame.
func (s *AppState) RateLimitRefreshIn(now time.Time, shown ...protocol.ProviderRateLimits) time.Duration {
	d := time.Minute
	if s != nil && !s.rateLimitsFetchedAt.IsZero() {
		if wait := s.rateLimitsFetchedAt.Add(RateLimitPollInterval).Sub(now); wait > 0 && wait < d {
			d = wait
		}
	}
	if wait, ok := RateLimitNextChange(now, shown...); ok && wait < d {
		d = wait
	}
	return max(d, time.Second)
}

// RateLimitNextChange is how long until the shown limits change by
// themselves, with no countdown: the nearest window reset or expiry of a
// rejection without a reset. ok is false when none is ahead.
func RateLimitNextChange(now time.Time, shown ...protocol.ProviderRateLimits) (d time.Duration, ok bool) {
	consider := func(at time.Time) {
		if wait := at.Sub(now); wait > 0 && (!ok || wait < d) {
			d, ok = wait, true
		}
	}
	for _, rl := range shown {
		for _, w := range rl.Windows {
			if w.ResetsAt != nil {
				consider(*w.ResetsAt)
			} else if w.Rejected() && rl.UpdatedAt != nil {
				consider(rl.UpdatedAt.Add(protocol.RateLimitRejectedNoResetTTL))
			}
		}
	}
	return d, ok
}

// runAsync runs work off the UI thread when a window is attached and applies
// the result on it; headless (tests) it runs synchronously unless a test set
// asyncDispatch.
func (s *AppState) runAsync(timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if s.asyncDispatch != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			err := work(ctx)
			s.asyncDispatch(func() { apply(err) })
		}()
		return
	}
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

// RateLimitAccountWindows returns the account-wide session and weekly
// windows, which grade an account's overall usage.
func RateLimitAccountWindows(rl protocol.ProviderRateLimits) []protocol.RateLimitWindow {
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

// FormatRateLimitPercent renders a known percentage as "42%".
func FormatRateLimitPercent(pct float64) string {
	return strconv.Itoa(int(pct+0.5)) + "%"
}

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
