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

func limitsFixture(t *testing.T, providerID string, limits []protocol.ProviderRateLimits, threadOpts ...func(*protocol.Thread)) (*state.AppState, *ui.Tester, *limitsBackend, string) {
	t.Helper()
	t.Cleanup(thread.SetNowForTest(limitsNow))
	b := &limitsBackend{limits: limits}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	tid := "th-limits"
	th := protocol.Thread{
		ID:         tid,
		Title:      "Limits",
		Status:     protocol.ThreadStatusIdle,
		ProviderID: providerID,
		ContextUsage: &protocol.ContextUsage{
			UsedTokens: 84000, LimitTokens: 200000, PercentUsed: 42,
		},
	}
	for _, opt := range threadOpts {
		opt(&th)
	}
	st.UpsertThread(th)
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

func hasTextPrefix(tt *ui.Tester, prefix string) (string, bool) {
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, prefix) {
			return txt, true
		}
	}
	return "", false
}

func hasExactText(tt *ui.Tester, want string) bool {
	for _, txt := range tt.Texts() {
		if txt == want {
			return true
		}
	}
	return false
}

func withModel(model string) func(*protocol.Thread) {
	return func(th *protocol.Thread) { th.ModelID = model }
}

func opusRejected(rl *protocol.ProviderRateLimits) {
	r := limitsNow.Add(3 * 24 * time.Hour)
	rl.Windows = append(rl.Windows, protocol.RateLimitWindow{
		ID: "seven_day_opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus",
		WindowDurationMins: 10080, UsedPercent: pf(100), ResetsAt: &r, Status: protocol.RateLimitStatusRejected,
	})
}

func TestLimitBannerRespectsModelScope(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(20, 30, opusRejected), withModel("claude-sonnet-5-5"))
	if txt, ok := hasTextPrefix(tt, "Claude Code: "); ok || tt.HasText("Limit reached") {
		t.Fatalf("an Opus-only limit must not flag a Sonnet thread: %q", txt)
	}
	_, tt, _, _ = limitsFixture(t, "claude", claudeLimits(20, 30, opusRejected), withModel("claude-opus-5-5"))
	if _, ok := hasTextPrefix(tt, "Claude Code: Weekly (Opus) limit reached"); !ok || !tt.HasText("Limit reached") {
		t.Fatalf("expected the Opus banner on an Opus thread; texts=%q", tt.Texts())
	}
}

func TestLimitsChipFullButAllowedIsRedNotReached(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusAllowed // extra usage in use
	}))
	if !tt.HasText("5h 100% · 7d 30%") || tt.HasText("Limit reached") {
		t.Fatalf("100%% while allowed must show the percentage, not a limit hit; texts=%q", tt.Texts())
	}
	if _, ok := hasTextPrefix(tt, "Claude Code: "); ok {
		t.Fatal("no banner while requests still succeed")
	}
}

func TestLimitBannerAutoResumeOnlyForPausedRun(t *testing.T) {
	rejected := func(rl *protocol.ProviderRateLimits) { rl.Windows[0].Status = protocol.RateLimitStatusRejected }
	on := true
	for _, tc := range []struct {
		name   string
		status protocol.ThreadStatus
		runErr string
		want   bool
	}{
		{"idle thread", protocol.ThreadStatusIdle, "", false},
		{"run failed on the limit", protocol.ThreadStatusError, "Claude AI usage limit reached", true},
		{"run failed otherwise", protocol.ThreadStatusError, "tool crashed: exit status 2", false},
		{"run failed, no error text", protocol.ThreadStatusError, "", false},
	} {
		st, tt, _, tid := limitsFixture(t, "claude", claudeLimits(100, 30, rejected), func(th *protocol.Thread) { th.Status = tc.status })
		st.Preferences.AutoResumeAfterLimit = &on
		if tc.runErr != "" {
			if st.ThreadErrors == nil {
				st.ThreadErrors = map[string]string{}
			}
			st.ThreadErrors[tid] = tc.runErr
		}
		tt.Frame()
		txt, ok := hasTextPrefix(tt, "Claude Code: Session (5h) limit reached")
		if !ok {
			t.Fatalf("%s: banner missing; texts=%q", tc.name, tt.Texts())
		}
		if got := strings.HasSuffix(txt, " · will resume automatically"); got != tc.want {
			t.Fatalf("%s: banner=%q, want auto-resume phrase=%v", tc.name, txt, tc.want)
		}
	}
}

func TestLimitBannerWithoutResetExpires(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
		rl.Windows[0].ResetsAt = nil
	}))
	if _, ok := hasTextPrefix(tt, "Claude Code: Session (5h) limit reached"); !ok {
		t.Fatalf("expected banner right after the update; texts=%q", tt.Texts())
	}
	// No newer update confirms the rejection: it expires.
	t.Cleanup(thread.SetNowForTest(limitsNow.Add(protocol.RateLimitRejectedNoResetTTL)))
	tt.Frame()
	if _, ok := hasTextPrefix(tt, "Claude Code: "); ok {
		t.Fatalf("a rejection without a reset must not persist; texts=%q", tt.Texts())
	}
}

// countingLimitsView renders the composer of a thread and counts frames.
func countingLimitsView(t *testing.T, providerID string, limits []protocol.ProviderRateLimits) (*ui.Tester, *int) {
	t.Helper()
	st, _, _, tid := limitsFixture(t, providerID, limits)
	frames := 0
	view := func(c *ui.Context) {
		frames++
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ChatView(c, st, tid)
	}
	tt := ui.NewTester(view, 1100, 800)
	tt.Frame()
	return tt, &frames
}

func TestLimitsChipSchedulesRedraw(t *testing.T) {
	tt, frames := countingLimitsView(t, "claude", claudeLimits(42, 18, nil))
	before := *frames
	tt.Advance(61 * time.Second)
	if *frames == before {
		t.Fatal("a visible limits chip must schedule a redraw for its countdown and poll")
	}
	// Not per frame: a few redraws a minute at most.
	before = *frames
	tt.Advance(60 * time.Second)
	if n := *frames - before; n > 5 {
		t.Fatalf("limits chip redrew %d times in a minute; it must not tick per frame", n)
	}
}

func TestNoLimitsRedrawWhenNothingShown(t *testing.T) {
	tt, frames := countingLimitsView(t, "antigravity", nil)
	before := *frames
	tt.Advance(10 * time.Minute)
	if *frames != before {
		t.Fatalf("idle thread without a limits chip redrew %d times", *frames-before)
	}
}

func TestLimitsChipCompactWhenNarrow(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(37, 18, nil))
	tt.SetSize(560, 800)
	tt.Frame()
	tt.Frame()
	if hasExactText(tt, "5h 37% · 7d 18%") || !hasExactText(tt, "37%") {
		t.Fatalf("narrow composer should show the compact chip; texts=%q", tt.Texts())
	}
	if _, ok := tt.Access("Usage limits 5h 37% · 7d 18%"); !ok {
		t.Fatal("compact chip keeps the full text in its label")
	}

	_, tt, _, _ = limitsFixture(t, "claude", claudeLimits(100, 18, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
	tt.SetSize(560, 800)
	tt.Frame()
	tt.Frame()
	if hasExactText(tt, "Limit reached") {
		t.Fatalf("narrow limit-hit chip is icon-only; texts=%q", tt.Texts())
	}
	if _, ok := tt.Access("Usage limits Limit reached"); !ok {
		t.Fatal("compact limit-hit chip keeps its label")
	}
}

func TestLimitsPopoverLimitHitRespectsModelScope(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(20, 30, opusRejected), withModel("claude-opus-5-5"))
	if err := tt.Click("Usage limits Limit reached"); err != nil {
		t.Fatalf("open popover: %v", err)
	}
	if _, ok := hasTextPrefix(tt, "Weekly (Opus) limit reached · resets in 3 days ("); !ok {
		t.Fatalf("popover must name the Opus limit on an Opus thread; texts=%q", tt.Texts())
	}

	_, tt, _, _ = limitsFixture(t, "claude", claudeLimits(20, 30, opusRejected), withModel("claude-sonnet-5-5"))
	if err := tt.Click("Usage limits 5h 20% · 7d 30%"); err != nil {
		t.Fatalf("open popover: %v", err)
	}
	if txt, ok := hasTextPrefix(tt, "Weekly (Opus) limit reached"); ok {
		t.Fatalf("an Opus-only limit must not be the Sonnet thread's limit hit: %q", txt)
	}
	if !tt.HasText("Weekly (Opus)") {
		t.Fatalf("the Opus window still lists; texts=%q", tt.Texts())
	}
}
