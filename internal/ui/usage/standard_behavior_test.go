package usage_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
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
