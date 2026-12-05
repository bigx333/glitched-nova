package pages_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestSettingsUsageSubscriptionLimitsAndProviderPlan(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, AccountLabel: "dev@nova.local", PlanLabel: "Claude Max"},
		{ID: "codex", Name: "Codex", Available: true, Authenticated: true, AccountLabel: "dev@nova.local"},
	})
	used, weekly := 84.0, 12.0
	reset := time.Now().Add(3 * time.Hour)
	seen := time.Now().Add(-2 * time.Minute)
	st.SetRateLimits([]protocol.ProviderRateLimits{{
		ProviderID: "claude", HostID: "local", PlanLabel: "Claude Max", UpdatedAt: &seen,
		Windows: []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: &used, ResetsAt: &reset},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly", WindowDurationMins: 10080, UsedPercent: &weekly},
		},
	}})
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, routes)
	}, 1440, 1280)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
	tt.Frame()
	for _, want := range []string{"Subscription limits", "Claude Code", "Claude Max", "Session (5h)", "84%", "12%", "Codex", "No usage seen yet. It appears after the next turn."} {
		if !tt.HasText(want) {
			t.Fatalf("usage page missing %q; texts=%q", want, tt.Texts())
		}
	}
	if len(bk.callsFor(protocol.MethodProviderRateLimits)) == 0 {
		t.Fatal("usage page should load provider.rateLimits")
	}

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	found := false
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "dev@nova.local · Claude Max") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected plan next to account; texts=%q", tt.Texts())
	}
}
