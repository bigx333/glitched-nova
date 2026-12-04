package thread_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type limitsBackend struct {
	mockBackend
	limits      []protocol.ProviderRateLimits
	threadUsage *protocol.UsageThreadResult
}

func (b *limitsBackend) Call(ctx context.Context, method string, params any, result any) error {
	switch method {
	case protocol.MethodProviderRateLimits:
		result.(*protocol.ProviderRateLimitsResult).Providers = b.limits
		return nil
	case protocol.MethodUsageThread:
		if b.threadUsage != nil {
			*result.(*protocol.UsageThreadResult) = *b.threadUsage
		}
		return nil
	}
	return b.mockBackend.Call(ctx, method, params, result)
}

var limitsNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func pf(v float64) *float64 { return &v }

func limitsFixture(t *testing.T, providerID string, limits []protocol.ProviderRateLimits) (*state.AppState, *ui.Tester, *limitsBackend, string) {
	t.Helper()
	t.Cleanup(thread.SetNowForTest(limitsNow))
	b := &limitsBackend{limits: limits}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	tid := "th-limits"
	st.UpsertThread(protocol.Thread{
		ID:         tid,
		Title:      "Limits",
		Status:     protocol.ThreadStatusIdle,
		ProviderID: providerID,
		ContextUsage: &protocol.ContextUsage{
			UsedTokens: 84000, LimitTokens: 200000, PercentUsed: 42,
		},
	})
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, PlanLabel: "Claude Max"}})
	// What the hub pushed before this view opened.
	st.SetRateLimits(limits)
	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ChatView(c, st, tid)
	}
	return st, ui.NewTester(view, 1100, 800), b, tid
}

func claudeLimits(session, weekly float64, mutate func(*protocol.ProviderRateLimits)) []protocol.ProviderRateLimits {
	r1 := limitsNow.Add(2*time.Hour + 13*time.Minute)
	r2 := limitsNow.Add(4 * 24 * time.Hour)
	seen := limitsNow.Add(-time.Minute)
	rl := protocol.ProviderRateLimits{
		ProviderID: "claude", HostID: "local", PlanLabel: "Claude Max", UpdatedAt: &seen,
		Windows: []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: pf(session), ResetsAt: &r1},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly", WindowDurationMins: 10080, UsedPercent: pf(weekly), ResetsAt: &r2},
		},
	}
	if mutate != nil {
		mutate(&rl)
	}
	return []protocol.ProviderRateLimits{rl}
}

func TestLimitsChipEmptyShowsNoZero(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", nil)
	if !tt.HasText("Limits —") {
		t.Fatalf("expected empty chip; texts=%q", tt.Texts())
	}
	if err := tt.Click("Usage limits Limits —"); err != nil {
		t.Fatalf("open popover: %v", err)
	}
	if !tt.HasText("Claude Code usage") || !tt.HasText("Claude Max") {
		t.Fatalf("popover header/plan missing; texts=%q", tt.Texts())
	}
	if !tt.HasText("No usage seen yet. It appears after the next turn.") {
		t.Fatalf("expected empty-state line; texts=%q", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "0%") && !strings.Contains(txt, "200") {
			t.Fatalf("empty state must never show 0%%: %q", txt)
		}
	}
	if tt.HasText("Session (5h) limit reached") {
		t.Fatal("no banner without data")
	}
}

func TestLimitsChipNormalAndPopover(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(42, 18, nil))
	if !tt.HasText("5h 42% · 7d 18%") {
		t.Fatalf("expected chip text; texts=%q", tt.Texts())
	}
	if err := tt.Click("Usage limits 5h 42% · 7d 18%"); err != nil {
		t.Fatalf("open popover: %v", err)
	}
	for _, want := range []string{"Session (5h)", "Weekly", "42%", "18%", "Claude Max", "Updated 1 min ago"} {
		if !tt.HasText(want) {
			t.Fatalf("popover missing %q; texts=%q", want, tt.Texts())
		}
	}
	found := false
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, "Resets in 2 hr 13 min · ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected 'Resets in 2 hr 13 min · <clock>'; texts=%q", tt.Texts())
	}
}

func TestLimitsChipWarningLevels(t *testing.T) {
	for _, tc := range []struct {
		session float64
		text    string
		level   int
	}{
		{82, "5h 82% · 7d 18%", 1},
		{96, "5h 96% · 7d 18%", 2},
	} {
		st, tt, _, _ := limitsFixture(t, "claude", claudeLimits(tc.session, 18, nil))
		if !tt.HasText(tc.text) {
			t.Fatalf("expected %q; texts=%q", tc.text, tt.Texts())
		}
		rl, _ := st.RateLimitsFor("local", "claude")
		if got := state.RateLimitMaxLevel(rl, state.RateLimitChipWindows(rl), limitsNow); got != tc.level {
			t.Fatalf("%v%%: level %d want %d", tc.session, got, tc.level)
		}
		if tt.HasText("Limit reached") {
			t.Fatalf("%v%% is a warning, not a limit hit", tc.session)
		}
	}
}

func TestLimitsChipStaleShowsLastSeen(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(37, 18, func(rl *protocol.ProviderRateLimits) {
		seen := limitsNow.Add(-3 * time.Hour)
		rl.UpdatedAt = &seen
		rl.Stale = true
	}))
	if !tt.HasText("5h — · 7d —") {
		t.Fatalf("stale values must be hidden; texts=%q", tt.Texts())
	}
	if err := tt.Click("Usage limits 5h — · 7d —"); err != nil {
		t.Fatalf("open popover: %v", err)
	}
	if !tt.HasText("Last seen 3 hr ago — waiting for a turn or refresh") {
		t.Fatalf("expected last seen; texts=%q", tt.Texts())
	}
	if tt.HasText("37%") || tt.HasText("18%") {
		t.Fatal("stale percentage must not be shown as current")
	}
}

func TestLimitHitChipAndBanner(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(100, 60, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
	if !tt.HasText("Limit reached") {
		t.Fatalf("expected limit-hit chip; texts=%q", tt.Texts())
	}
	found := false
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, "Claude Code: Session (5h) limit reached · resets in 2 hr 13 min (") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected inline limit banner; texts=%q", tt.Texts())
	}
}

func TestLimitsChipHiddenForProvidersWithoutLimits(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "antigravity", nil)
	if tt.HasText("Limits —") {
		t.Fatalf("no chip for a provider without subscription limits; texts=%q", tt.Texts())
	}
}

func TestContextPopoverThreadUsage(t *testing.T) {
	st, tt, b, tid := limitsFixture(t, "claude", nil)
	b.threadUsage = &protocol.UsageThreadResult{
		ThreadID: tid,
		Usage: protocol.TokenUsage{
			InputTokens: 12000, OutputTokens: 3400, CacheReadTokens: 50000, CacheWriteTokens: 2000,
			TotalTokens: 67400, EstimatedCostUSD: 1.234,
		},
		Runs: []protocol.Run{{ID: "r1"}, {ID: "r2"}},
	}
	_ = st
	if err := tt.Click("42%"); err != nil {
		t.Fatalf("open context popover: %v", err)
	}
	for _, want := range []string{"This thread", "2 runs", "Input", "Output", "Cache read", "Estimated cost", "$1.23"} {
		if !tt.HasText(want) {
			t.Fatalf("thread usage missing %q; texts=%q", want, tt.Texts())
		}
	}
}
