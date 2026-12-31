package usage_test

import (
	"fmt"
	"slices"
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

func TestReportingListsEachAccountOnce(t *testing.T) {
	account := func(key string, age time.Duration) func(*protocol.ProviderRateLimits) {
		return func(rl *protocol.ProviderRateLimits) {
			seen := now.Add(-age)
			rl.AccountKey, rl.UpdatedAt = key, &seen
		}
	}
	vps2 := protocol.Host{ID: "vps-2", Name: "Second", Kind: protocol.HostKindMachine}
	for _, tc := range []struct {
		name string
		list []protocol.ProviderRateLimits
		want []string // host|provider|session %
	}{
		{"same account, remote is newer", []protocol.ProviderRateLimits{
			limits("local", "codex", 10, 1, account("a", time.Hour)), limits("vps-1", "codex", 77, 1, account("a", time.Minute)),
		}, []string{"local|codex|77"}},
		{"same account, local is newer", []protocol.ProviderRateLimits{
			limits("local", "claude", 10, 1, account("a", time.Minute)), limits("vps-1", "claude", 77, 1, account("a", time.Hour)),
		}, []string{"local|claude|10"}},
		{"same account on two remotes", []protocol.ProviderRateLimits{
			limits("vps-1", "codex", 10, 1, account("a", time.Hour)), limits("vps-2", "codex", 77, 1, account("a", time.Minute)),
		}, []string{"vps-1|codex|77"}},
		{"different accounts", []protocol.ProviderRateLimits{
			limits("local", "codex", 10, 1, account("a", time.Hour)), limits("vps-1", "codex", 77, 1, account("b", time.Minute)),
		}, []string{"local|codex|10", "vps-1|codex|77"}},
		{"unknown accounts are not guessed", []protocol.ProviderRateLimits{
			limits("local", "codex", 10, 1), limits("vps-1", "codex", 10, 1),
		}, []string{"local|codex|10", "vps-1|codex|10"}},
		{"removed host does not count", []protocol.ProviderRateLimits{
			limits("local", "codex", 10, 1, account("a", time.Hour)), limits("gone", "codex", 77, 1, account("a", time.Minute)),
		}, []string{"local|codex|10"}},
	} {
		var got []string
		for _, rl := range usage.Reporting(newState([]protocol.Host{vps, vps2}, tc.list...)) {
			got = append(got, fmt.Sprintf("%s|%s|%.0f", rl.HostID, rl.ProviderID, *rl.Windows[0].UsedPercent))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: Reporting = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOnePerAccountKeepsWindowsOfOlderReport(t *testing.T) {
	hub, sandbox := limits("local", "claude", 10, 20), limits("vps-1", "claude", 30, 0)
	earlier := now.Add(-time.Hour)
	hub.AccountKey, sandbox.AccountKey, hub.UpdatedAt = "a", "a", &earlier
	sandbox.Windows = sandbox.Windows[:1] // A Claude turn reports one window.
	for _, list := range [][]protocol.ProviderRateLimits{{hub, sandbox}, {sandbox, hub}} {
		got := usage.OnePerAccount(list)
		if len(got) != 1 || len(got[0].Windows) != 2 || *got[0].Windows[0].UsedPercent != 30 || *got[0].Windows[1].UsedPercent != 20 {
			t.Fatalf("merged = %+v, want the new session and the known weekly usage", got)
		}
	}
	// A third report between the two has the latest weekly usage.
	other, between := limits("vps-2", "claude", 15, 25), now.Add(-10*time.Minute)
	other.AccountKey, other.UpdatedAt = "a", &between
	if got := usage.OnePerAccount([]protocol.ProviderRateLimits{hub, sandbox, other}); got[0].HostID != "local" ||
		*got[0].Windows[0].UsedPercent != 30 || *got[0].Windows[1].UsedPercent != 25 {
		t.Fatalf("merged = %+v, want each window's latest usage", got)
	}
	if len(sandbox.Windows) != 1 {
		t.Fatal("merging changed the report")
	}

	reset := now.Add(-30 * time.Minute)
	hub.Windows[1].ResetsAt = &reset
	if got := usage.OnePerAccount([]protocol.ProviderRateLimits{hub, sandbox}); len(got[0].Windows) != 1 {
		t.Fatalf("a window that has reset since must go: %+v", got[0].Windows)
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

func inPool(id, key, name string, number int) func(*protocol.ProviderRateLimits) {
	return func(rl *protocol.ProviderRateLimits) {
		rl.PoolAccountID, rl.AccountKey, rl.AccountName, rl.AccountNumber = id, key, name, number
	}
}

func keyed(key string) func(*protocol.ProviderRateLimits) {
	return func(rl *protocol.ProviderRateLimits) { rl.AccountKey = key }
}

func viaPool(rl *protocol.ProviderRateLimits) { rl.Pooled = true }

func withoutUsage(why string) func(*protocol.ProviderRateLimits) {
	return func(rl *protocol.ProviderRateLimits) { rl.Windows, rl.UpdatedAt, rl.Unavailable = nil, nil, why }
}

// Every account in use has an entry, and none has two.
func TestReportingWithAnAccountPool(t *testing.T) {
	claude := func(host string, m ...func(*protocol.ProviderRateLimits)) protocol.ProviderRateLimits {
		return limits(host, "claude", 10, 1, m...)
	}
	signedIn := protocol.ProviderInfo{ID: "claude", Available: true, Authenticated: true}
	byPool, signedOut := signedIn, signedIn
	byPool.SignedOut = true
	signedOut.Authenticated, signedOut.SignedOut = false, true
	for _, tc := range []struct {
		name     string
		provider protocol.ProviderInfo
		list     []protocol.ProviderRateLimits
		want     []string // host|pool account|number
	}{
		{"two pooled accounts", byPool, []protocol.ProviderRateLimits{
			claude("local", inPool("p2", "b", "two", 2)), claude("local", inPool("p1", "a", "one", 1)),
		}, []string{"local|p1|1", "local|p2|2"}},
		{"pooled without usage", byPool, []protocol.ProviderRateLimits{claude("local", inPool("p1", "", "one", 1), withoutUsage(""))}, []string{"local|p1|0"}},
		{"the CLI has the pool's login", signedIn, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "a", "one", 1)), claude("local", keyed("a")),
		}, []string{"local|p1|0"}},
		{"the CLI may have the pool's login: the pool's isn't identified", signedIn, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "", "one", 1)), claude("local", keyed("a")),
		}, []string{"local|p1|0"}},
		{"the CLI may have the pool's login: its own isn't identified", signedIn, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "a", "one", 1)), claude("local"),
		}, []string{"local|p1|0"}},
		{"the CLI has another login", signedIn, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "a", "one", 1)), claude("local", keyed("b")),
		}, []string{"local|p1|1", "local||2"}},
		{"sandboxes use the pool", byPool, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "a", "one", 1)), claude("vps-1", keyed("a"), viaPool), claude("vps-2", viaPool),
		}, []string{"local|p1|0"}},
		{"an older sandbox says the pool's account has no limits", byPool, []protocol.ProviderRateLimits{
			claude("local", inPool("p1", "a", "one", 1)), claude("vps-1", withoutUsage("no limits")),
		}, []string{"local|p1|0"}},
		{"a sandbox used an account that is off", signedOut, []protocol.ProviderRateLimits{claude("vps-1", keyed("off"), viaPool)}, nil},
		{"the hub uses the pool of another", byPool, []protocol.ProviderRateLimits{claude("local", viaPool)}, []string{"local||0"}},
		{"signed in, nothing reported", signedIn, nil, []string{"local||0"}},
		{"signed in, no usage", signedIn, []protocol.ProviderRateLimits{claude("local", withoutUsage("why"))}, []string{"local||0"}},
		{"signed out", signedOut, nil, nil},
		{"signed out after use", signedOut, []protocol.ProviderRateLimits{claude("local", keyed("a"))}, nil},
	} {
		st := newState([]protocol.Host{vps, {ID: "vps-2", Name: "Second", Kind: protocol.HostKindMachine}}, tc.list...)
		st.SetProviders([]protocol.ProviderInfo{tc.provider})
		all := usage.Reporting(st)
		var got []string
		for _, rl := range all {
			got = append(got, fmt.Sprintf("%s|%s|%d", rl.HostID, rl.PoolAccountID, usage.AccountNumber(all, rl)))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A newer report by the CLI brings its usage, not its identity.
func TestMergedPoolAccountKeepsItsName(t *testing.T) {
	older := now.Add(-time.Hour)
	pool := limits("local", "codex", 10, 1, inPool("p1", "a", "dev@example.com", 1), func(rl *protocol.ProviderRateLimits) { rl.UpdatedAt = &older })
	got := usage.OnePerAccount([]protocol.ProviderRateLimits{pool, limits("vps-1", "codex", 77, 1, keyed("a"), viaPool)})
	if len(got) != 1 || got[0].PoolAccountID != "p1" || got[0].AccountName != "dev@example.com" || got[0].HostID != "local" || got[0].Pooled || *got[0].Windows[0].UsedPercent != 77 {
		t.Errorf("merged = %+v", got)
	}
	if name := usage.AccountName(newState(nil), got[0]); name != "Codex · dev@example.com" {
		t.Errorf("name %q", name)
	}
}

func TestStatusLineSaysWhy(t *testing.T) {
	seen := now.Add(-3 * time.Hour)
	for _, tc := range []struct {
		rl   protocol.ProviderRateLimits
		want string
	}{
		{protocol.ProviderRateLimits{Unavailable: "Sign in again."}, "Sign in again."},
		{protocol.ProviderRateLimits{Unavailable: "Sign in again.", UpdatedAt: &seen, Stale: true}, "Last seen 3 hr ago. Sign in again."},
		{protocol.ProviderRateLimits{}, "No usage seen yet. It appears after the next turn."},
	} {
		if got := usage.StatusLine(tc.rl, true, now); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
	if tip := usage.ProviderTooltip(newState(nil), protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local"}, now); tip != "Claude Code · usage not known" {
		t.Errorf("tooltip %q", tip)
	}
}
