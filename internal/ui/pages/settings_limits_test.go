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
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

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

func TestSettingsAutoResumeAfterLimitDefaultsOn(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Preferences.AutoResumeAfterLimit = nil
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if !tt.HasText("Resume after usage limit resets") {
		t.Fatalf("expected auto-resume row in General; texts=%q", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "Off by default") {
			t.Fatalf("auto-resume description must not say it is off by default: %q", txt)
		}
	}

	before := len(bk.updateSettings)
	if err := tt.Click("Toggle Resume after usage limit resets"); err != nil {
		t.Fatalf("click Toggle Resume after usage limit resets: %v", err)
	}
	tt.Frame()
	if p := st.Preferences.AutoResumeAfterLimit; p == nil || *p {
		t.Fatalf("expected AutoResumeAfterLimit=false after toggling the default-on switch, got %v", p)
	}
	if len(bk.updateSettings) <= before {
		t.Fatalf("expected UpdateSettings called on toggle, before=%d after=%d", before, len(bk.updateSettings))
	}
	if last := bk.updateSettings[len(bk.updateSettings)-1]; last.AutoResumeAfterLimit == nil || *last.AutoResumeAfterLimit {
		t.Fatalf("expected persisted AutoResumeAfterLimit=false, got %v", last.AutoResumeAfterLimit)
	}
}

func TestSettingsUsageOneCardPerAccount(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	st.Hosts = []protocol.Host{{ID: "vps-1", Name: "VPS", Kind: protocol.HostKindMachine}}
	st.SetProviders([]protocol.ProviderInfo{{ID: "codex", Name: "Codex", Available: true, Authenticated: true}})
	usageOf := func(host, account string, used float64, age time.Duration) protocol.ProviderRateLimits {
		seen, reset := time.Now().Add(-age), time.Now().Add(3*time.Hour)
		return protocol.ProviderRateLimits{
			ProviderID: "codex", HostID: host, AccountKey: account, UpdatedAt: &seen,
			Windows: []protocol.RateLimitWindow{{ID: "primary", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: &used, ResetsAt: &reset}},
		}
	}
	st.SetRateLimits([]protocol.ProviderRateLimits{usageOf("local", "a", 11, time.Hour), usageOf("vps-1", "a", 77, time.Minute)})
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
	tt.Frame()
	if !tt.HasText("77%") || tt.HasText("11%") || tt.HasText("Codex · VPS") {
		t.Fatalf("one account must have one card with its latest usage; texts=%q", tt.Texts())
	}
	st.UpsertRateLimits(usageOf("vps-1", "b", 77, time.Minute))
	tt.Frame()
	if !tt.HasText("77%") || !tt.HasText("11%") || !tt.HasText("Codex · VPS") {
		t.Fatalf("two accounts must keep a card each; texts=%q", tt.Texts())
	}
	failed := usageOf("local", "a", 11, time.Hour)
	failed.Unavailable = "Usage request failed (HTTP 500)."
	st.UpsertRateLimits(failed)
	tt.Frame()
	if tt.HasText("11%") || !tt.HasText("77%") || !tt.HasText("Last seen 1 hr ago. "+failed.Unavailable) {
		t.Fatalf("only the failed account should lose its percentage; texts=%q", tt.Texts())
	}
}
