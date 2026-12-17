package thread_test

import (
	"context"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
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
	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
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

func TestLimitHitBanner(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(100, 60, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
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
	for _, want := range []string{"This thread", "2 runs", "Input", "12K", "Output", "3.4K", "Cache read", "50K", "Cache write", "2K", "Total", "67.4K", "Estimated cost", "$1.23"} {
		if !tt.HasText(want) {
			t.Fatalf("thread usage missing %q; texts=%q", want, tt.Texts())
		}
	}
}

func TestContextPopoverThreadUsageHidesZeroCacheWrite(t *testing.T) {
	_, tt, b, tid := limitsFixture(t, "codex", nil)
	b.threadUsage = &protocol.UsageThreadResult{
		ThreadID: tid,
		Usage: protocol.TokenUsage{
			InputTokens: 62_400, OutputTokens: 19_800, CacheReadTokens: 510_000, ReasoningTokens: 34_200,
			TotalTokens: 626_400, EstimatedCostUSD: 1.42,
		},
		Runs: []protocol.Run{{ID: "r1"}},
	}
	if err := tt.Click("42%"); err != nil {
		t.Fatalf("open context popover: %v", err)
	}
	for _, want := range []string{"62.4K", "510K", "Reasoning", "34.2K", "626.4K"} {
		if !tt.HasText(want) {
			t.Fatalf("thread usage missing %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Cache write") {
		t.Fatalf("zero CacheWriteTokens should omit Cache write row; texts=%q", tt.Texts())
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
	if txt, ok := hasTextPrefix(tt, "Claude Code: "); ok {
		t.Fatalf("an Opus-only limit must not flag a Sonnet thread: %q", txt)
	}
	_, tt, _, _ = limitsFixture(t, "claude", claudeLimits(20, 30, opusRejected), withModel("claude-opus-5-5"))
	if _, ok := hasTextPrefix(tt, "Claude Code: Weekly (Opus) limit reached"); !ok {
		t.Fatalf("expected the Opus banner on an Opus thread; texts=%q", tt.Texts())
	}
}

func TestLimitBannerHiddenWhileFullButAllowed(t *testing.T) {
	_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusAllowed // extra usage in use
	}))
	if _, ok := hasTextPrefix(tt, "Claude Code: "); ok {
		t.Fatal("no banner while requests still succeed")
	}
}

func TestLimitBannerAutoResumeOnlyForPausedRun(t *testing.T) {
	rejected := func(rl *protocol.ProviderRateLimits) { rl.Windows[0].Status = protocol.RateLimitStatusRejected }
	off := false
	for _, tc := range []struct {
		name       string
		status     protocol.ThreadStatus
		runErr     string
		autoResume *bool
		want       bool
	}{
		{"idle thread", protocol.ThreadStatusIdle, "", nil, false},
		{"run failed on the limit", protocol.ThreadStatusError, "Claude AI usage limit reached", nil, true},
		{"run failed on the limit, auto-resume off", protocol.ThreadStatusError, "Claude AI usage limit reached", &off, false},
		{"run failed otherwise", protocol.ThreadStatusError, "tool crashed: exit status 2", nil, false},
		{"run failed, no error text", protocol.ThreadStatusError, "", nil, false},
	} {
		st, tt, _, tid := limitsFixture(t, "claude", claudeLimits(100, 30, rejected), func(th *protocol.Thread) { th.Status = tc.status })
		st.Preferences.AutoResumeAfterLimit = tc.autoResume
		if tc.runErr != "" {
			if st.ThreadErrors == nil {
				st.ThreadErrors = map[string]string{}
			}
			st.ThreadErrors[tid] = tc.runErr
			st.Touch(state.DomainData)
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

// countingLimitsView renders the composer of a thread and reports rendered frames.
func countingLimitsView(t *testing.T, providerID string, limits []protocol.ProviderRateLimits) *ui.Tester {
	t.Helper()
	st, _, _, tid := limitsFixture(t, providerID, limits)
	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 1100, 800)
	tt.Frame()
	return tt
}

func TestNoLimitsRedrawWhenNothingShown(t *testing.T) {
	tt := countingLimitsView(t, "antigravity", nil)
	before := tt.Stats().Frames
	tt.Advance(10 * time.Minute)
	if after := tt.Stats().Frames; after != before {
		t.Fatalf("idle thread without usage limits redrew %d times", after-before)
	}
}

// Usage limits live in the sidebar gauge and Settings, not the composer:
// attach precedes the model while context is grouped with permissions.
func TestComposerHasNoUsageChip(t *testing.T) {
	for _, width := range []int{1100, 560} {
		// Session 57% differs from the 42% context meter, so even a bare
		// compact chip would show up.
		_, tt, _, _ := limitsFixture(t, "claude", claudeLimits(57, 18, nil))
		tt.Resize(float32(width), 800)
		tt.Frame()
		tt.Frame()
		for _, a := range tt.AccessAll() {
			if strings.HasPrefix(a.Name, "Usage limits") {
				t.Fatalf("width %d: composer must not show a usage chip: %+v", width, a)
			}
		}
		if hasExactText(tt, "5h 57% · 7d 18%") || hasExactText(tt, "57%") || hasExactText(tt, "Limits —") {
			t.Fatalf("width %d: usage chip text in the composer; texts=%q", width, tt.Texts())
		}
		var meter ui.Rect
		ok := false
		for _, a := range tt.AccessAll() {
			if strings.HasPrefix(a.Name, "Context ") && strings.HasSuffix(a.Name, "(42%)") {
				meter, ok = a.Bounds, true
			}
		}
		if !ok {
			t.Fatalf("width %d: context meter missing", width)
		}
		att, ok := tt.AccessByRole(ui.RoleButton, "Attach files")
		attach := att.Bounds
		if !ok {
			t.Fatalf("width %d: attach button missing", width)
		}
		if attach.X+attach.W >= meter.X {
			t.Fatalf("width %d: attach overlaps meter", width)
		}
		perm, ok := tt.AccessByRole(ui.RoleButton, "Permissions: Ask for approval")
		if !ok || perm.Bounds.X < meter.X+meter.W {
			t.Fatalf("width %d: context meter %+v must precede permissions %+v", width, meter, perm)
		}
	}
}

// The banner schedules its own redraw: it clears when the window resets
// with no other event, and a thread under its limits schedules none.
func TestLimitBannerRedrawsAtReset(t *testing.T) {
	tt := countingLimitsView(t, "claude", claudeLimits(100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
	if _, ok := hasTextPrefix(tt, "Claude Code: Session (5h) limit reached"); !ok {
		t.Fatalf("expected banner; texts=%q", tt.Texts())
	}
	// Countdown redraws only: a few a minute, never per frame.
	before := tt.Stats().Frames
	tt.Advance(time.Minute)
	if n := tt.Stats().Frames - before; n == 0 || n > 3 {
		t.Fatalf("banner redrew %d times in a minute, want 1-3", n)
	}
	t.Cleanup(thread.SetNowForTest(limitsNow.Add(3 * time.Hour)))
	tt.Advance(61 * time.Second)
	if txt, ok := hasTextPrefix(tt, "Claude Code: "); ok {
		t.Fatalf("banner must clear at reset without another event: %q", txt)
	}

	tt = countingLimitsView(t, "claude", claudeLimits(42, 18, nil))
	before = tt.Stats().Frames
	tt.Advance(10 * time.Minute)
	if after := tt.Stats().Frames; after != before {
		t.Fatalf("thread under its limits redrew %d times", after-before)
	}
}
