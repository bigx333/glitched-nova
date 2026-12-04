package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func fp(v float64) *float64 { return &v }

type rateLimitBackend struct {
	BaseBackend
	calls  []protocol.ProviderRateLimitsParams
	result []protocol.ProviderRateLimits
}

func (b *rateLimitBackend) Call(_ context.Context, method string, params any, result any) error {
	if method == protocol.MethodProviderRateLimits {
		b.calls = append(b.calls, params.(protocol.ProviderRateLimitsParams))
		result.(*protocol.ProviderRateLimitsResult).Providers = b.result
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

func TestRateLimitChipText(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	later := now.Add(2 * time.Hour)
	past := now.Add(-time.Minute)
	rl := protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", Kind: protocol.RateLimitSession, WindowDurationMins: 300, UsedPercent: fp(42.4), ResetsAt: &later},
		{ID: "seven_day", Kind: protocol.RateLimitWeekly, WindowDurationMins: 10080, UsedPercent: fp(18)},
		{ID: "seven_day_opus", Kind: protocol.RateLimitWeekly, Scope: "Opus", UsedPercent: fp(99)},
	}}
	if got := RateLimitChipText(rl, now); got != "5h 42% · 7d 18%" {
		t.Fatalf("chip=%q", got)
	}
	if lvl := RateLimitMaxLevel(rl, RateLimitChipWindows(rl), now); lvl != 0 {
		t.Fatalf("scoped window must not colour the chip, level=%d", lvl)
	}

	// Unknown percent and a window past its reset render "—", never 0%.
	rl.Windows[0].ResetsAt = &past
	rl.Windows[1].UsedPercent = nil
	if got := RateLimitChipText(rl, now); got != "5h — · 7d —" {
		t.Fatalf("chip=%q", got)
	}
	// Stale (restored after a hub restart) hides values.
	stale := protocol.ProviderRateLimits{Stale: true, Windows: []protocol.RateLimitWindow{{ID: "primary", Kind: protocol.RateLimitSession, WindowDurationMins: 300, UsedPercent: fp(50)}}}
	if got := RateLimitChipText(stale, now); got != "5h —" {
		t.Fatalf("stale chip=%q", got)
	}
	if got := RateLimitChipText(protocol.ProviderRateLimits{}, now); got != "Limits —" {
		t.Fatalf("empty chip=%q", got)
	}

	warn := protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{{ID: "a", Kind: protocol.RateLimitSession, UsedPercent: fp(81)}}}
	if lvl := RateLimitMaxLevel(warn, warn.Windows, now); lvl != 1 {
		t.Fatalf("81%% level=%d", lvl)
	}
	warn.Windows[0].UsedPercent = fp(96)
	if lvl := RateLimitMaxLevel(warn, warn.Windows, now); lvl != 2 {
		t.Fatalf("96%% level=%d", lvl)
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
