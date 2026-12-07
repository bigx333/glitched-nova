package usage_test

import (
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

func renderSummary(t *testing.T, st *state.AppState, rl protocol.ProviderRateLimits) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(280), s.Padding(12), s.Gap(10)).Children(func() {
			usage.ProviderSummary("sum", st, theme.Current(), rl, now)
		})
	}, 400, 400)
	tt.Frame()
	return tt
}

func hasPrefix(tt *ui.Tester, prefix string) bool {
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, prefix) {
			return true
		}
	}
	return false
}

func TestProviderSummaryNormal(t *testing.T) {
	st := newState(nil)
	// The stream sent no plan: the CLI auth probe's plan shows.
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Max"}})
	tt := renderSummary(t, st, limits("local", "claude", 42, 18))
	for _, want := range []string{"Claude Code usage", "Claude Max", "Session (5h)", "Weekly", "42%", "18%", "Updated 1 min ago"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q; texts=%q", want, tt.Texts())
		}
	}
	if !hasPrefix(tt, "Resets in 2 hr · ") {
		t.Fatalf("expected 'Resets in 2 hr · <clock>'; texts=%q", tt.Texts())
	}
	if hasPrefix(tt, "Session (5h) limit reached") || tt.HasText("Limit reached") {
		t.Fatal("no limit hit at 42%")
	}
}

func TestProviderSummaryStaleShowsLastSeen(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 37, 18, func(rl *protocol.ProviderRateLimits) {
		seen := now.Add(-3 * time.Hour)
		rl.UpdatedAt = &seen
		rl.Stale = true
	}))
	if !tt.HasText("Last seen 3 hr ago — waiting for a turn or refresh") {
		t.Fatalf("expected last seen; texts=%q", tt.Texts())
	}
	if tt.HasText("37%") || tt.HasText("18%") {
		t.Fatal("stale percentage must not be shown as current")
	}
	for _, txt := range tt.Texts() {
		if strings.HasSuffix(txt, "0%") {
			t.Fatalf("unknown values render as —, never 0%%: %q", txt)
		}
	}
}

func TestProviderSummaryFullButAllowedIsNotReached(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusAllowed // extra usage in use
	}))
	if !tt.HasText("100%") || tt.HasText("Limit reached") || hasPrefix(tt, "Session (5h) limit reached") {
		t.Fatalf("100%% while allowed shows the percentage, not a limit hit; texts=%q", tt.Texts())
	}
}

func TestProviderSummaryLimitHitIsAccountWide(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
	if !hasPrefix(tt, "Session (5h) limit reached · resets in 2 hr (") || !tt.HasText("Limit reached") {
		t.Fatalf("account-wide limit hit: headline and row; texts=%q", tt.Texts())
	}

	// A model-scoped limit marks its row but is not the account's limit hit.
	tt = renderSummary(t, newState(nil), limits("local", "claude", 20, 30, func(rl *protocol.ProviderRateLimits) {
		r := now.Add(3 * 24 * time.Hour)
		rl.Windows = append(rl.Windows, protocol.RateLimitWindow{ID: "opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus", WindowDurationMins: 10080, UsedPercent: pct(100), ResetsAt: &r, Status: protocol.RateLimitStatusRejected})
	}))
	if hasPrefix(tt, "Weekly (Opus) limit reached") {
		t.Fatalf("model-scoped limit must not be the headline; texts=%q", tt.Texts())
	}
	if !tt.HasText("Weekly (Opus)") || !tt.HasText("Limit reached") {
		t.Fatalf("model-scoped row shows its limit; texts=%q", tt.Texts())
	}
}

func TestProviderSummaryRemoteAccount(t *testing.T) {
	st := newState([]protocol.Host{vps})
	// The local and remote CLIs report different plans: the remote one shows.
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Max"}})
	st.HostProviders["vps-1"] = []protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Team"}}
	tt := renderSummary(t, st, limits("vps-1", "claude", 42, 18))
	if !tt.HasText("Claude Code usage · VPS") {
		t.Fatalf("remote account must name its host; texts=%q", tt.Texts())
	}
	if !tt.HasText("Claude Team") || tt.HasText("Claude Max") {
		t.Fatalf("remote account must show the remote CLI's plan; texts=%q", tt.Texts())
	}
}
