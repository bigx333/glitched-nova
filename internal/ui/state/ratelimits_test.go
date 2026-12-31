package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func fp(v float64) *float64 { return &v }

type rateLimitBackend struct {
	BaseBackend
	calls  []protocol.ProviderRateLimitsParams
	result []protocol.ProviderRateLimits
	hosts  []string
}

func (b *rateLimitBackend) Call(_ context.Context, method string, params any, result any) error {
	if method == protocol.MethodProviderRateLimits {
		b.calls = append(b.calls, params.(protocol.ProviderRateLimitsParams))
		*result.(*protocol.ProviderRateLimitsResult) = protocol.ProviderRateLimitsResult{Providers: b.result, Hosts: b.hosts}
	}
	return nil
}

func TestRateLimitLevelThresholds(t *testing.T) {
	for _, tc := range []struct {
		pct  float64
		want int
	}{{0, 0}, {79.9, 0}, {80, 1}, {94.9, 1}, {95, 2}, {100, 2}} {
		if got := RateLimitLevel(tc.pct); got != tc.want {
			t.Errorf("RateLimitLevel(%v)=%d want %d", tc.pct, got, tc.want)
		}
	}
}

func TestRateLimitAccountWindowsAndPercent(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	later := now.Add(2 * time.Hour)
	past := now.Add(-time.Minute)
	rl := protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", Kind: protocol.RateLimitSession, WindowDurationMins: 300, UsedPercent: fp(42.4), ResetsAt: &later},
		{ID: "seven_day", Kind: protocol.RateLimitWeekly, WindowDurationMins: 10080, UsedPercent: fp(18)},
		{ID: "seven_day_opus", Kind: protocol.RateLimitWeekly, Scope: "Opus", UsedPercent: fp(99)},
	}}
	ws := RateLimitAccountWindows(rl)
	if len(ws) != 2 || ws[0].ID != "five_hour" || ws[1].ID != "seven_day" {
		t.Fatalf("a scoped window is not account-wide: %+v", ws)
	}
	if pct, ok := RateLimitWindowPercent(rl, ws[0], now); !ok || FormatRateLimitPercent(pct) != "42%" {
		t.Fatalf("session=%v %v", pct, ok)
	}

	// Unknown percent and a window past its reset are unknown, never 0%.
	rl.Windows[0].ResetsAt = &past
	rl.Windows[1].UsedPercent = nil
	for _, w := range rl.Windows[:2] {
		if _, ok := RateLimitWindowPercent(rl, w, now); ok {
			t.Fatalf("%s must be unknown", w.ID)
		}
	}
	// Stale (restored after a hub restart) hides values.
	stale := protocol.ProviderRateLimits{Stale: true, Windows: []protocol.RateLimitWindow{{ID: "primary", Kind: protocol.RateLimitSession, WindowDurationMins: 300, UsedPercent: fp(50)}}}
	if _, ok := RateLimitWindowPercent(stale, stale.Windows[0], now); ok {
		t.Fatal("stale value must be unknown")
	}
}

func TestFormatResetsInAndLastSeen(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
	cases := map[string]string{
		FormatResetsIn(at(2*time.Hour+13*time.Minute), now): "Resets in 2 hr 13 min",
		FormatResetsIn(at(45*time.Minute), now):             "Resets in 45 min",
		FormatResetsIn(at(3*24*time.Hour+4*time.Hour), now): "Resets in 3 days 4 hr",
		FormatResetsIn(at(30*time.Second), now):             "Resets in <1 min",
		FormatResetsIn(at(-time.Minute), now):               "Reset — refreshing",
		FormatResetsIn(nil, now):                            "",
		FormatLastSeen(at(-5*time.Minute), now):             "5 min ago",
		FormatLastSeen(at(-10*time.Second), now):            "just now",
		FormatLastSeen(nil, now):                            "never",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestRateLimitDeltaAndPolling(t *testing.T) {
	b := &rateLimitBackend{result: []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local", Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: fp(10)}}}}}
	s := NewAppState(b)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s.rateLimitClock = func() time.Time { return now } // calls take no time

	// First poll loads from the store without asking for a refresh.
	s.PollRateLimits(now, false, false)
	if len(b.calls) != 1 || b.calls[0].Refresh {
		t.Fatalf("calls=%+v", b.calls)
	}
	if _, ok := s.RateLimitsFor("", "claude"); !ok {
		t.Fatal("expected claude limits after first poll")
	}
	// Inactive window: no poll even after the interval.
	s.PollRateLimits(now.Add(2*RateLimitPollInterval), false, false)
	// Active but within the interval: no poll.
	s.PollRateLimits(now.Add(RateLimitPollInterval/2), true, false)
	if len(b.calls) != 1 {
		t.Fatalf("unexpected polls: %+v", b.calls)
	}
	// Active and due: a refreshing poll.
	s.PollRateLimits(now.Add(RateLimitPollInterval), true, false)
	if len(b.calls) != 2 || !b.calls[1].Refresh {
		t.Fatalf("calls=%+v", b.calls)
	}

	// A remote hub's delta lands under its host ID, not local.
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind:       protocol.DeltaProviderRateLimits,
		HostID:     "host-2",
		RateLimits: &protocol.ProviderRateLimits{ProviderID: "codex", HostID: "local", PlanLabel: "ChatGPT Plus"},
	}})
	if rl, ok := s.RateLimitsFor("host-2", "codex"); !ok || rl.PlanLabel != "ChatGPT Plus" {
		t.Fatalf("remote delta: %+v ok=%v", rl, ok)
	}
	if _, ok := s.RateLimitsFor("", "codex"); ok {
		t.Fatal("remote delta must not land on the local host")
	}
	// A local delta (empty HostID) updates local.
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind:       protocol.DeltaProviderRateLimits,
		RateLimits: &protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local", Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: fp(55)}}},
	}})
	rl, _ := s.RateLimitsFor("local", "claude")
	if *rl.Windows[0].UsedPercent != 55 {
		t.Fatalf("local delta: %+v", rl)
	}
}

// switchingBackend switches hubs while a call is in flight (runAsync runs
// headless calls synchronously, so the switch lands between call and apply).
type switchingBackend struct {
	rateLimitBackend
	usage  protocol.UsageThreadResult
	during func()
}

func (b *switchingBackend) Call(ctx context.Context, method string, params any, result any) error {
	if method == protocol.MethodUsageThread {
		*result.(*protocol.UsageThreadResult) = b.usage
	} else {
		_ = b.rateLimitBackend.Call(ctx, method, params, result)
	}
	if b.during != nil {
		during := b.during
		b.during = nil
		during()
	}
	return nil
}

func TestRateLimitsHubSwitchDropsInFlightAnswers(t *testing.T) {
	b := &switchingBackend{rateLimitBackend: rateLimitBackend{result: []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local"}}}}
	s := NewAppState(b)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	b.during = s.resetRateLimits
	s.PollRateLimits(now, true, false)
	if _, ok := s.RateLimitsFor("", "claude"); ok {
		t.Fatal("the old hub's limits must not land after a switch")
	}
	if !s.RateLimitsFetchedAt().IsZero() {
		t.Fatal("the old hub's answer must not stamp the fetch time")
	}
	// The new hub's initial load still happens, from its store.
	s.PollRateLimits(now, false, false)
	if n := len(b.calls); n != 2 || b.calls[1].Refresh {
		t.Fatalf("want an initial (non-refresh) load after the switch, calls=%+v", b.calls)
	}
	if _, ok := s.RateLimitsFor("", "claude"); !ok {
		t.Fatal("new hub's limits missing")
	}

	// usage.thread answering after a switch must neither panic nor land.
	b.usage = protocol.UsageThreadResult{ThreadID: "th-1"}
	b.during = s.resetRateLimits
	s.FetchThreadUsage("th-1", now)
	if _, ok := s.ThreadUsage("th-1"); ok || s.ThreadUsageLoading("th-1") {
		t.Fatal("old hub's thread usage must be dropped")
	}
	s.FetchThreadUsage("th-1", now)
	if _, ok := s.ThreadUsage("th-1"); !ok {
		t.Fatal("thread usage should load after the switch")
	}
}

func TestRemoveThreadForgetsThreadUsage(t *testing.T) {
	b := &switchingBackend{usage: protocol.UsageThreadResult{ThreadID: "th-1"}}
	s := NewAppState(b)
	s.UpsertThread(protocol.Thread{ID: "th-1"})
	s.FetchThreadUsage("th-1", time.Now())
	if _, ok := s.ThreadUsage("th-1"); !ok {
		t.Fatal("setup: usage not loaded")
	}
	s.RemoveThread("th-1")
	if _, ok := s.ThreadUsage("th-1"); ok {
		t.Fatal("RemoveThread must clear cached thread usage")
	}
	if _, ok := s.threadUsageAt["th-1"]; ok {
		t.Fatal("RemoveThread must clear the usage fetch time")
	}
}

func TestRateLimitRefreshIn(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s := NewAppState(&rateLimitBackend{})
	if d := s.RateLimitRefreshIn(now); d != time.Minute {
		t.Fatalf("nothing pending: want a minute, got %v", d)
	}
	reset := now.Add(20 * time.Second)
	rl := protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{{ID: "a", ResetsAt: &reset}}}
	if d := s.RateLimitRefreshIn(now, rl); d != 20*time.Second {
		t.Fatalf("nearest reset: got %v", d)
	}
	seen := now.Add(-protocol.RateLimitRejectedNoResetTTL + 5*time.Second)
	rej := protocol.ProviderRateLimits{UpdatedAt: &seen, Windows: []protocol.RateLimitWindow{{ID: "b", Status: protocol.RateLimitStatusRejected}}}
	if d := s.RateLimitRefreshIn(now, rej); d != 5*time.Second {
		t.Fatalf("no-reset rejection expiry: got %v", d)
	}
	s.rateLimitsFetchedAt = now.Add(-RateLimitPollInterval + 10*time.Second)
	if d := s.RateLimitRefreshIn(now); d != 10*time.Second {
		t.Fatalf("next poll: got %v", d)
	}
	// Overdue (inactive window) falls back to a minute, never a busy loop.
	s.rateLimitsFetchedAt = now.Add(-time.Hour)
	if d := s.RateLimitRefreshIn(now); d != time.Minute {
		t.Fatalf("overdue poll: got %v", d)
	}
}

type unavailableOnceRateLimitBackend struct {
	rateLimitBackend
	fail bool
}

func (b *unavailableOnceRateLimitBackend) Call(ctx context.Context, method string, params any, result any) error {
	if method == protocol.MethodProviderRateLimits && b.fail {
		return ErrBackendUnavailable
	}
	return b.rateLimitBackend.Call(ctx, method, params, result)
}

func TestPollRateLimitsSkipsStartupAndUnavailableSuppression(t *testing.T) {
	b := &unavailableOnceRateLimitBackend{
		rateLimitBackend: rateLimitBackend{
			result: []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local"}},
		},
	}
	s := NewAppState(b)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// Disconnected/reconnecting window skips polling until connected.
	s.Connection = ConnReconnecting
	s.PollRateLimits(now, true, false)
	if len(b.calls) != 0 || !s.RateLimitsFetchedAt().IsZero() {
		t.Fatalf("expected no poll while reconnecting, calls=%d fetchedAt=%v", len(b.calls), s.RateLimitsFetchedAt())
	}

	// Backend unavailable while connected does not suppress the next poll.
	s.Connection = ConnConnected
	b.fail = true
	s.PollRateLimits(now, true, false)
	if !s.RateLimitsFetchedAt().IsZero() {
		t.Fatalf("ErrBackendUnavailable must not stamp rateLimitsFetchedAt, got %v", s.RateLimitsFetchedAt())
	}

	// Next poll once backend is ready succeeds immediately within the interval.
	b.fail = false
	s.PollRateLimits(now.Add(time.Second), true, false)
	if len(b.calls) != 1 || b.calls[0].Refresh {
		t.Fatalf("expected immediate initial store load once available, calls=%+v", b.calls)
	}
	if _, ok := s.RateLimitsFor("", "claude"); !ok {
		t.Fatal("expected claude limits once backend became available")
	}
}

// failingRateLimitBackend fails provider.rateLimits while fail is set.
type failingRateLimitBackend struct {
	rateLimitBackend
	fail bool
}

func (b *failingRateLimitBackend) Call(ctx context.Context, method string, params any, result any) error {
	if method == protocol.MethodProviderRateLimits && b.fail {
		b.calls = append(b.calls, params.(protocol.ProviderRateLimitsParams))
		return errors.New("provider.rateLimits: boom")
	}
	return b.rateLimitBackend.Call(ctx, method, params, result)
}

// A failed fetch is retried (after a back-off for polls, at once for a
// reload) instead of counting as fetched until a delta arrives.
func TestRateLimitsRetryAfterFailedFetch(t *testing.T) {
	b := &failingRateLimitBackend{rateLimitBackend: rateLimitBackend{result: []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local"}}}, fail: true}
	s := NewAppState(b)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s.rateLimitClock = func() time.Time { return now } // calls take no time

	s.PollRateLimits(now, false, false)
	if len(b.calls) != 1 || !s.RateLimitsFetchedAt().IsZero() {
		t.Fatalf("a failed fetch must not count as fetched: calls=%d fetchedAt=%v", len(b.calls), s.RateLimitsFetchedAt())
	}
	// Renders keep polling; the failure backs them off.
	s.PollRateLimits(now.Add(time.Second), true, false)
	if len(b.calls) != 1 {
		t.Fatalf("polls must back off after a failure, calls=%d", len(b.calls))
	}
	b.fail = false
	s.PollRateLimits(now.Add(RateLimitRetryInterval), false, false)
	if len(b.calls) != 2 || b.calls[1].Refresh {
		t.Fatalf("want a store load retry after the back-off, calls=%+v", b.calls)
	}
	if _, ok := s.RateLimitsFor("", "claude"); !ok || s.RateLimitsFetchedAt().IsZero() {
		t.Fatal("retry must load the limits")
	}

	// A reload (Hydrate) retries a failure at once.
	s2 := NewAppState(&failingRateLimitBackend{rateLimitBackend: b.rateLimitBackend, fail: true})
	b2 := s2.Backend.(*failingRateLimitBackend)
	s2.ReloadRateLimits(now)
	b2.fail = false
	s2.ReloadRateLimits(now.Add(time.Second))
	if _, ok := s2.RateLimitsFor("", "claude"); !ok {
		t.Fatal("a reload must retry a failed fetch at once")
	}
}

// ReloadRateLimits refetches from the hub's store even when usage was
// fetched before, so a reconnect picks up deltas missed while offline.
func TestReloadRateLimitsRefetchesFromStore(t *testing.T) {
	b := &rateLimitBackend{result: []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local", PlanLabel: "Pro"}}}
	s := NewAppState(b)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s.ReloadRateLimits(now)
	b.result = []protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local", PlanLabel: "Max"}}
	s.ReloadRateLimits(now.Add(time.Second))
	if len(b.calls) != 2 || b.calls[0].Refresh || b.calls[1].Refresh {
		t.Fatalf("want two store loads, calls=%+v", b.calls)
	}
	if rl, _ := s.RateLimitsFor("", "claude"); rl.PlanLabel != "Max" {
		t.Fatalf("reload must take the store's latest: %+v", rl)
	}
}

// slowFailingBackend fails provider.rateLimits after advancing the fake
// clock by delay, like a call that times out.
type slowFailingBackend struct {
	rateLimitBackend
	clock *time.Time
	delay time.Duration
}

func (b *slowFailingBackend) Call(_ context.Context, method string, params any, _ any) error {
	if method == protocol.MethodProviderRateLimits {
		b.calls = append(b.calls, params.(protocol.ProviderRateLimitsParams))
		*b.clock = b.clock.Add(b.delay)
		return errors.New("provider.rateLimits: timeout")
	}
	return nil
}

// The retry back-off runs from when the call failed, not when it started:
// a call that timed out after 20s must not be retried at once.
func TestRateLimitsBackOffFromFailure(t *testing.T) {
	start := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clock := start
	b := &slowFailingBackend{clock: &clock, delay: 20 * time.Second}
	s := NewAppState(b)
	s.rateLimitClock = func() time.Time { return clock }

	s.PollRateLimits(start, false, false)
	s.PollRateLimits(clock.Add(time.Second), false, false)
	if len(b.calls) != 1 {
		t.Fatalf("re-polled 1s after a 20s failure, calls=%d", len(b.calls))
	}
	s.PollRateLimits(clock.Add(RateLimitRetryInterval), false, false)
	if len(b.calls) != 2 {
		t.Fatalf("want a retry %v after the failure, calls=%d", RateLimitRetryInterval, len(b.calls))
	}
}

// slowBackend answers provider.rateLimits after advancing the fake clock.
type slowBackend struct {
	rateLimitBackend
	clock *time.Time
	delay time.Duration
	err   error
}

func (b *slowBackend) Call(ctx context.Context, method string, params any, result any) error {
	*b.clock = b.clock.Add(b.delay)
	if b.err != nil {
		return b.err
	}
	return b.rateLimitBackend.Call(ctx, method, params, result)
}

// Success is timed like failure: when the answer was applied.
func TestRateLimitsFetchedAtIsAppliedTime(t *testing.T) {
	start := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clock := start
	s := NewAppState(&slowBackend{clock: &clock, delay: 5 * time.Second})
	s.rateLimitClock = func() time.Time { return clock }
	s.PollRateLimits(start, false, false)
	if got := s.RateLimitsFetchedAt(); !got.Equal(start.Add(5 * time.Second)) {
		t.Fatalf("fetchedAt=%v, want the applied time %v", got, start.Add(5*time.Second))
	}
}

// A retry is due only while it could run: not while disconnected, and not
// after the backend became unavailable (nothing to retry against).
func TestRateLimitRetryInOnlyWhenFetchable(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	b := &slowBackend{clock: &now, err: errors.New("boom")}
	s := NewAppState(b)
	s.rateLimitClock = func() time.Time { return now }
	s.ReloadRateLimits(now)
	if _, due := s.RateLimitRetryIn(now); !due {
		t.Fatal("a failed load is due a retry while connected")
	}
	s.Connection = ConnDisconnected
	if _, due := s.RateLimitRetryIn(now); due {
		t.Fatal("no retry is due while disconnected")
	}
	s.Connection = ConnConnected
	b.err = ErrBackendUnavailable
	s.ReloadRateLimits(now)
	if _, due := s.RateLimitRetryIn(now); due {
		t.Fatal("no retry is due once the backend is unavailable")
	}

	// Permanent non-retryable RPC errors must stop auto-retries too.
	for _, code := range []protocol.ErrorCode{
		protocol.ErrCodeNotFound,
		protocol.ErrCodeUnsupported,
		protocol.ErrCodeForbidden,
		protocol.ErrCodeUnauthorized,
	} {
		b.err = protocol.NewRPCError(code, "unsupported", false)
		s.ReloadRateLimits(now)
		if _, due := s.RateLimitRetryIn(now); due {
			t.Fatalf("no retry is due on permanent RPC error %s", code)
		}
	}
}

func TestHubAnswerReplacesAccounts(t *testing.T) {
	pool := func(id string) protocol.ProviderRateLimits {
		return protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local", PoolAccountID: id, AccountName: id}
	}
	remote := protocol.ProviderRateLimits{ProviderID: "codex", HostID: "vps-1"}
	own := protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local"}
	b := &rateLimitBackend{result: []protocol.ProviderRateLimits{own, pool("p1"), pool("p2")}, hosts: []string{"local"}}
	s := NewAppState(b)
	s.UpsertRateLimits(remote)
	s.ReloadRateLimits(time.Now())
	if len(s.RateLimits) != 4 {
		t.Fatalf("limits = %+v", s.RateLimits)
	}
	// An event without usage says that the pool's accounts changed.
	b.result = []protocol.ProviderRateLimits{pool("p2")}
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaProviderRateLimits}})
	if _, gone := s.RateLimits[UsageKey(pool("p1"))]; gone || len(s.RateLimits) != 2 {
		t.Errorf("limits = %+v, want p2 and those of the host that didn't answer", s.RateLimits)
	}
	b.result, b.hosts = nil, []string{"local", "vps-1"}
	s.ReloadRateLimits(time.Now())
	if len(s.RateLimits) != 0 {
		t.Errorf("limits = %+v after both hosts said that they have none", s.RateLimits)
	}
}

// An event can be newer than the answer, which waits for the slowest host.
func TestEventWhileLoadingLoadsAgain(t *testing.T) {
	b := &rateLimitBackend{hosts: []string{"local"}}
	s := NewAppState(b)
	answers := make(chan func(), 2)
	s.asyncDispatch = func(fn func()) { answers <- fn }
	s.ReloadRateLimits(time.Now())
	first := <-answers
	event := protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local", AccountKey: "a"}
	b.result = []protocol.ProviderRateLimits{event}
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaProviderRateLimits, RateLimits: &event}})
	first()
	(<-answers)()
	if rl, ok := s.RateLimitsFor("", "claude"); !ok || rl.AccountKey != "a" || s.RateLimitsLoading() || len(b.calls) != 2 {
		t.Errorf("limits = %+v after %d calls", s.RateLimits, len(b.calls))
	}
}

func TestReloadWhileLoadingLoadsAgain(t *testing.T) {
	b := &rateLimitBackend{}
	s := NewAppState(b)
	s.rateLimitsLoading = true
	s.ReloadRateLimits(time.Now())
	if len(b.calls) != 0 {
		t.Fatal("asked while an answer was on its way")
	}
	s.rateLimitsLoading = false
	s.ReloadRateLimits(time.Now())
	if len(b.calls) != 2 || s.rateLimitsAgain {
		t.Errorf("asked %d times, want once more after the answer", len(b.calls))
	}
}

func TestRateLimitsForPrefersTheLatestSessions(t *testing.T) {
	s := NewAppState(nil)
	older, newer := time.Now().Add(-time.Hour), time.Now()
	s.UpsertRateLimits(protocol.ProviderRateLimits{ProviderID: "codex", AccountKey: "own", UpdatedAt: &older})
	s.UpsertRateLimits(protocol.ProviderRateLimits{ProviderID: "codex", AccountKey: "pool", Pooled: true, UpdatedAt: &newer})
	if rl, ok := s.RateLimitsFor("", "codex"); !ok || rl.AccountKey != "pool" {
		t.Errorf("got %+v", rl)
	}
}
