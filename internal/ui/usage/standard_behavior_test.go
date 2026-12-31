package usage_test

import (
	"strings"
	"testing"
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

// SET-04. Missing readings must not look like an unused subscription.
func TestUnreadableUsageKeepsTheAccountWithoutPercentages(t *testing.T) {
	account := limits("local", "claude", 37, 71)
	account.PoolAccountID, account.AccountName = "work", "work@example.com"
	account.Unavailable = "Sign in again to see usage."
	account.UpdatedAt = nil
	for i := range account.Windows {
		account.Windows[i].UsedPercent = nil
	}
	tt := renderSummary(t, newState(nil, account), account)
	defer tt.Close()
	if !tt.HasText(account.AccountName) || !tt.HasText(account.Unavailable) || tt.HasText("%") {
		t.Fatalf("unavailable account shows %q", tt.Texts())
	}
}
