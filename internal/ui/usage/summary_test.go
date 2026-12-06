package usage_test

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/usage"
)

var now = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func pct(v float64) *float64 { return &v }

func limits(hostID, providerID string, session, weekly float64, mutate ...func(*protocol.ProviderRateLimits)) protocol.ProviderRateLimits {
	r1 := now.Add(2 * time.Hour)
	r2 := now.Add(4 * 24 * time.Hour)
	seen := now.Add(-time.Minute)
	rl := protocol.ProviderRateLimits{
		ProviderID: providerID, HostID: hostID, UpdatedAt: &seen,
		Windows: []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: pct(session), ResetsAt: &r1},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly", WindowDurationMins: 10080, UsedPercent: pct(weekly), ResetsAt: &r2},
		},
	}
	for _, m := range mutate {
		m(&rl)
	}
	return rl
}

func newState(hosts []protocol.Host, list ...protocol.ProviderRateLimits) *state.AppState {
	st := state.NewAppState(nil)
	st.Hosts = hosts
	st.SetRateLimits(list)
	return st
}

var vps = protocol.Host{ID: "vps-1", Name: "VPS", Kind: protocol.HostKindMachine}

func TestReportingFiltersAndSorts(t *testing.T) {
	st := newState([]protocol.Host{vps},
		limits("vps-1", "claude", 1, 1),
		limits("gone-host", "claude", 1, 1), // removed host
		limits("local", "codex", 1, 1),
		limits("local", "claude", 1, 1),
		protocol.ProviderRateLimits{ProviderID: "claude", HostID: "vps-2"},
		limits("local", "antigravity", 1, 1),                              // no subscription limits
		protocol.ProviderRateLimits{ProviderID: "codex", HostID: "vps-1"}, // no windows yet
	)
	var got []string
	for _, rl := range usage.Reporting(st) {
		got = append(got, rl.HostID+"|"+rl.ProviderID)
	}
	want := []string{"local|claude", "local|codex", "vps-1|claude"}
	if len(got) != len(want) {
		t.Fatalf("Reporting = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Reporting = %q, want %q", got, want)
		}
	}
	if usage.Reporting(newState(nil)) != nil {
		t.Fatal("no accounts reports nothing")
	}
}

func TestHighest(t *testing.T) {
	rejected := func(rl *protocol.ProviderRateLimits) { rl.Windows[0].Status = protocol.RateLimitStatusRejected }
	unlabelled := func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
		rl.Windows[0].WindowDurationMins = 0
		rl.Windows[0].Kind = "other"
		rl.Windows[0].Label = ""
	}
	stale := func(rl *protocol.ProviderRateLimits) { rl.Stale = true }
	opus := func(rl *protocol.ProviderRateLimits) {
		r := now.Add(time.Hour)
		rl.Windows = append(rl.Windows, protocol.RateLimitWindow{ID: "opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus", UsedPercent: pct(100), ResetsAt: &r, Status: protocol.RateLimitStatusRejected})
	}
	for _, tc := range []struct {
		name  string
		list  []protocol.ProviderRateLimits
		level int
		tip   string
	}{
		{"none", nil, 0, "Usage limits"},
		{"normal", []protocol.ProviderRateLimits{limits("local", "claude", 42, 54)}, 0, "Usage: Claude Code 7d 54%"},
		{"highest across providers", []protocol.ProviderRateLimits{limits("local", "claude", 42, 54), limits("local", "codex", 82, 3)}, 1, "Usage: Codex 5h 82%"},
		{"critical", []protocol.ProviderRateLimits{limits("local", "claude", 96, 54)}, 2, "Usage: Claude Code 5h 96%"},
		{"full but allowed is red, not reached", []protocol.ProviderRateLimits{limits("local", "claude", 100, 54, func(rl *protocol.ProviderRateLimits) { rl.Windows[0].Status = protocol.RateLimitStatusAllowed })}, 2, "Usage: Claude Code 5h 100%"},
		{"stale ignored", []protocol.ProviderRateLimits{limits("local", "claude", 99, 99, stale), limits("local", "codex", 10, 20)}, 0, "Usage: Codex 7d 20%"},
		{"rejected wins", []protocol.ProviderRateLimits{limits("local", "codex", 90, 3), limits("local", "claude", 100, 30, rejected)}, 2, "Usage: Claude Code 5h limit reached"},
		{"unlabelled rejection", []protocol.ProviderRateLimits{limits("local", "claude", 100, 30, unlabelled)}, 2, "Usage: Claude Code limit reached"},
		{"model-scoped rejection is not account-wide", []protocol.ProviderRateLimits{limits("local", "claude", 10, 20, opus)}, 0, "Usage: Claude Code 7d 20%"},
		{"remote host named", []protocol.ProviderRateLimits{limits("local", "claude", 10, 20), limits("vps-1", "claude", 70, 1)}, 0, "Usage: Claude Code · VPS 5h 70%"},
	} {
		st := newState([]protocol.Host{vps})
		level, tip := usage.Highest(st, tc.list, now)
		if level != tc.level || tip != tc.tip {
			t.Errorf("%s: Highest = %d %q, want %d %q", tc.name, level, tip, tc.level, tc.tip)
		}
	}
}
