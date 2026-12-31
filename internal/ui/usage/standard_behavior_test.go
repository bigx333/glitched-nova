package usage_test

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/usage"
)

// SET-03. The desktop popover and phone sheet share the same summary.
// Keep each reset with its own percentage, even when the weekly limit is higher.
func TestUsagePairsEachLimitWithItsReset(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "codex", 18, 82))
	defer tt.Close()
	text := strings.Join(tt.Texts(), "\n")
	for _, row := range []string{"Session (5h)\n18%\nResets in 2 hr", "Weekly\n82%\nResets in 4 days"} {
		if !strings.Contains(text, row) {
			t.Errorf("missing %q in %q", row, text)
		}
	}
}

// SET-04. An account with no previous readings should show the reason
// usage is unavailable without suggesting that the subscription is unused.
func TestUsageWithoutReadingsShowsAccountAndReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		windows []protocol.RateLimitWindow
	}{
		{"no windows", nil},
		{"undated percentages", limits("local", "claude", 37, 71).Windows},
		{"unknown percentages", []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)"},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := protocol.ProviderRateLimits{
				HostID: "local", ProviderID: "claude", PoolAccountID: "work", AccountName: "work@example.com",
				Windows: tc.windows, Unavailable: "Sign in again to see usage.",
			}
			tt := renderSummary(t, newState(nil, account), account)
			defer tt.Close()
			if !tt.HasText(account.AccountName) || !tt.HasText(account.Unavailable) || tt.HasText("%") {
				t.Fatalf("unavailable account shows %q", tt.Texts())
			}
		})
	}
}

// SET-04. The hub retains both windows when a pooled account's refresh fails.
func TestUsageAfterFailedRefresh(t *testing.T) {
	rl := limits("local", "claude", 37, 71, inPool("work", "a", "work@example.com", 1))
	seen := now.Add(-5 * time.Minute)
	rl.UpdatedAt = &seen
	rl.Unavailable = "Anthropic couldn't show the usage (HTTP 500)."
	failed := now.Add(-10 * time.Second)
	rl.UnavailableSince = &failed
	st := newState(nil, rl)

	tt := renderSummary(t, st, usage.Reporting(st)[0])
	defer tt.Close()
	if !tt.HasText(rl.AccountName) || !tt.HasText("Last seen 5 min ago. "+rl.Unavailable) || tt.HasText("%") {
		t.Errorf("failed refresh shows %q", tt.Texts())
	}
	if tip := usage.ProviderTooltip(st, rl, now); strings.Contains(tip, "%") {
		t.Errorf("old usage in tooltip %q", tip)
	}
	if _, tip := usage.Highest(st, usage.Reporting(st), now); strings.Contains(tip, "%") {
		t.Errorf("old usage in highest limit %q", tip)
	}
	checkRings(t, usage.ProviderRings(rl, now), ringWant{"5h", usage.RingUnknown, 0}, ringWant{"7d", usage.RingUnknown, 0})
}
