package accountpool

import (
	"net/http"
	"testing"

	"glitched-nova/internal/protocol"
)

func emptyQuota() protocol.PoolQuota {
	return protocol.PoolQuota{AccountID: "a", PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}}}
}

func TestModelFamilyAndTimeParsing(t *testing.T) {
	for model, want := range map[string]protocol.PoolModelFamily{
		"claude-fable-5": protocol.PoolFamilyFable, "Claude-Sonnet-4.5": protocol.PoolFamilySonnet,
		"claude-opus-5-5": protocol.PoolFamilyOpus, "claude-haiku-5": protocol.PoolFamilyHaiku, "gpt-5": protocol.PoolFamilyOther, "": protocol.PoolFamilyOther,
	} {
		if got := ModelFamily(model); got != want {
			t.Errorf("ModelFamily(%q) = %s, want %s", model, got, want)
		}
	}
	if got := EpochMS(1_800_000_000); got != 1_800_000_000_000 {
		t.Errorf("EpochMS(seconds) = %d", got)
	}
	if got := EpochMS(1_800_000_000_123); got != 1_800_000_000_123 {
		t.Errorf("EpochMS(ms) = %d", got)
	}
	if got := ParseResetMS("2027-01-15T08:00:00Z"); got == nil || *got != 1_800_000_000_000 {
		t.Errorf("ParseResetMS(date) = %v", got)
	}
	if ParseResetMS("  ") != nil || ParseResetMS("soon") != nil {
		t.Error("ParseResetMS must reject blank and junk")
	}
	if RetryAfterMS("", 0) != 1000 || RetryAfterMS("2.5", 0) != 2500 || RetryAfterMS("junk", 0) != 1000 {
		t.Error("RetryAfterMS numeric/default")
	}
	if got := RetryAfterMS("Thu, 01 Jan 1970 00:00:10 GMT", 4000); got != 6000 {
		t.Errorf("RetryAfterMS(date) = %d", got)
	}
}

func TestQuotaFromClaudeHeadersFoldsWindowsAndScopedFamily(t *testing.T) {
	h := http.Header{}
	h.Set("anthropic-ratelimit-unified-5h-utilization", "0.5")
	h.Set("anthropic-ratelimit-unified-5h-status", "allowed")
	h.Set("anthropic-ratelimit-unified-7d-reset", "1800000100")
	h.Set("anthropic-ratelimit-unified-7d_opus-utilization", "0.99")
	h.Set("anthropic-ratelimit-unified-7d_opus-reset", "1800000200")
	q := QuotaFromClaudeHeaders(emptyQuota(), h, protocol.PoolFamilyOpus, 42)
	if *q.FiveHourUtilization != 0.5 || q.FiveHourStatus != "allowed" || *q.SevenDayResetAt != 1_800_000_100_000 || *q.ObservedAt != 42 {
		t.Fatalf("shared windows = %+v", q.PoolQuotaState)
	}
	opus := q.FamilyWeekly.Get(protocol.PoolFamilyOpus)
	if opus == nil || *opus.Utilization != 0.99 || *opus.ResetAt != 1_800_000_200_000 || opus.Source != protocol.PoolQuotaSourceHeader {
		t.Fatalf("opus = %+v", opus)
	}
	if !IsPastThreshold(q, protocol.PoolFamilyOpus, 0.98, 0) || IsPastThreshold(q, protocol.PoolFamilySonnet, 0.98, 0) {
		t.Fatal("opus family must be past the threshold, sonnet not")
	}
	if IsQuotaExhausted(q, protocol.PoolFamilyOpus, 0) {
		t.Fatal("opus is not refused yet")
	}
	again := QuotaFromClaudeHeaders(q, http.Header{}, protocol.PoolFamilyOpus, 99)
	if *again.ObservedAt != 42 || *again.FiveHourUtilization != 0.5 {
		t.Fatalf("no-header fold changed quota: %+v", again.PoolQuotaState)
	}
	rej := http.Header{}
	rej.Set("anthropic-ratelimit-unified-7d_sonnet-status", "Rejected")
	if !IsClaudeQuotaRejection(rej) || IsClaudeQuotaRejection(http.Header{"Retry-After": {"5"}}) {
		t.Fatal("IsClaudeQuotaRejection")
	}
}

func TestQuotaFromClaudeUsagePayload(t *testing.T) {
	payload := []byte(`{
		"five_hour": {"utilization": 40, "resets_at": "2027-01-15T08:00:00Z"},
		"seven_day": {"utilization": "100"},
		"seven_day_sonnet": {"utilization": 10, "resets_at": 1800000000},
		"limits": [
			{"kind": "weekly_scoped", "percent": 50, "scope": {"model": {"display_name": "Opus"}}},
			{"kind": "weekly_scoped", "percent": 70, "scope": {"model": {"display_name": "Opus"}}},
			{"group": "session", "percent": 99, "scope": {"model": {"display_name": "Haiku"}}}
		]
	}`)
	q, ok := QuotaFromClaudeUsage(emptyQuota(), payload, 7)
	if !ok {
		t.Fatal("payload ignored")
	}
	if *q.FiveHourUtilization != 0.4 || *q.FiveHourResetAt != 1_800_000_000_000 || q.FiveHourStatus != "allowed" {
		t.Fatalf("five hour = %+v", q.PoolQuotaState)
	}
	if *q.SevenDayUtilization != 1 || q.SevenDayStatus != "rejected" {
		t.Fatalf("seven day = %+v", q.PoolQuotaState)
	}
	if o := q.FamilyWeekly.Get(protocol.PoolFamilyOpus); o == nil || *o.Utilization != 0.7 {
		t.Fatalf("opus keeps the stronger limit: %+v", o)
	}
	if s := q.FamilyWeekly.Get(protocol.PoolFamilySonnet); s == nil || *s.ResetAt != 1_800_000_000_000 {
		t.Fatalf("sonnet = %+v", s)
	}
	if q.FamilyWeekly.Get(protocol.PoolFamilyHaiku) != nil {
		t.Fatal("non-weekly limit must be ignored")
	}
	if _, ok := QuotaFromClaudeUsage(emptyQuota(), []byte(`{}`), 7); ok {
		t.Fatal("empty payload must report no usage")
	}
}

func TestQuotaFromCodexHeadersAndUsage(t *testing.T) {
	h := http.Header{}
	h.Set("x-codex-primary-used-percent", "100")
	h.Set("x-codex-primary-window-minutes", "300")
	h.Set("x-codex-primary-reset-after-seconds", "60")
	h.Set("x-codex-secondary-used-percent", "20")
	h.Set("x-codex-secondary-window-minutes", "10080")
	h.Set("x-codex-secondary-reset-at", "1800000500")
	prev := emptyQuota()
	prev.HeldUntil = i64(5)
	prev.SevenDayStatus = "rejected"
	q := QuotaFromCodexHeaders(prev, h, quotaRefusal{refused: true}, 1000)
	if len(q.LimitWindows) != 2 || q.LimitWindows[0].Status != "rejected" || *q.LimitWindows[0].ResetAt != 61_000 {
		t.Fatalf("windows = %+v", q.LimitWindows)
	}
	if q.HeldUntil != nil || q.SevenDayStatus != "" {
		t.Fatal("codex observation must clear hold and Claude slots")
	}
	if !IsCodexQuotaRejection(h) || IsCodexQuotaRejection(http.Header{"X-Codex-Primary-Used-Percent": {"99"}}) {
		t.Fatal("IsCodexQuotaRejection")
	}
	if got := GoverningWeeklyResetAt(q, protocol.PoolFamilyOther); got == nil || *got != 1_800_000_500_000 {
		t.Fatalf("weekly reset from 10080-minute window = %v", got)
	}
	if same := QuotaFromCodexHeaders(q, http.Header{}, quotaRefusal{}, 2000); *same.ObservedAt != 1000 {
		t.Fatal("no codex headers must keep the quota")
	}

	usage := []byte(`{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":50,"limit_window_seconds":18000,"reset_after_seconds":10},
		"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":1800000000}}}`)
	u, plan, ok := QuotaFromCodexUsage(emptyQuota(), usage, 1000)
	if !ok || plan != "pro" || len(u.LimitWindows) != 2 || *u.LimitWindows[0].WindowMinutes != 300 ||
		*u.LimitWindows[0].ResetAt != 11_000 || u.LimitWindows[1].Status != "rejected" || u.LimitWindows[0].Source != protocol.PoolQuotaSourceUsage {
		t.Fatalf("usage = %+v plan=%q ok=%v", u.LimitWindows, plan, ok)
	}
	if _, _, ok := QuotaFromCodexUsage(emptyQuota(), []byte(`{}`), 0); ok {
		t.Fatal("payload without rate_limit must be ignored")
	}
}

func TestCodexFullWindowIsNotARefusal(t *testing.T) {
	full := func(extra ...string) http.Header {
		h := http.Header{}
		h.Set("x-codex-primary-used-percent", "100")
		h.Set("x-codex-primary-reset-after-seconds", "60")
		for i := 0; i < len(extra); i += 2 {
			h.Set(extra[i], extra[i+1])
		}
		return h
	}
	const credits = "x-codex-credits-has-credits"
	limitBody := []byte(`{"error":{"type":"usage_limit_reached"}}`)
	for _, tc := range []struct {
		name              string
		h                 http.Header
		body              []byte
		refused, rejected bool // the 429 is a refusal; the window without one is
	}{
		{"full", full(), nil, true, false},
		{"full, credits", full(credits, "True"), nil, false, false},
		{"full, credits, still refused", full(credits, "True"), limitBody, true, false},
		{"over the limit", full("x-codex-primary-over-limit", "true"), nil, true, true},
		{"over the limit, credits", full("x-codex-primary-over-limit", "true", credits, "true"), nil, false, false},
	} {
		if got := codexQuotaRefusal(tc.h, tc.body, 1000).refused; got != tc.refused {
			t.Errorf("%s: refusal = %v", tc.name, got)
		}
		if got := IsQuotaExhausted(QuotaFromCodexHeaders(emptyQuota(), tc.h, quotaRefusal{}, 1000), protocol.PoolFamilyOther, 1000); got != tc.rejected {
			t.Errorf("%s: exhausted after a served request = %v", tc.name, got)
		}
		if !IsQuotaExhausted(QuotaFromCodexHeaders(emptyQuota(), tc.h, quotaRefusal{refused: true}, 1000), protocol.PoolFamilyOther, 1000) {
			t.Errorf("%s: not exhausted after a refusal", tc.name)
		}
	}
	for usage, exhausted := range map[string]bool{
		`"credits":{"has_credits":true,"balance":"48700"},"rate_limit":{"allowed":false,`: false,
		`"credits":{"has_credits":false,"balance":"0"},"rate_limit":{"allowed":false,`:    true,
		`"rate_limit":{"allowed":true,`: false,
	} {
		q, _, ok := QuotaFromCodexUsage(emptyQuota(), []byte(`{`+usage+`"primary_window":{"used_percent":100,"reset_after_seconds":60}}}`), 1000)
		if !ok || IsQuotaExhausted(q, protocol.PoolFamilyOther, 1000) != exhausted {
			t.Errorf("%s: quota = %+v, want exhausted = %v", usage, q.LimitWindows, exhausted)
		}
	}
}

func TestGoverningWeeklyResetAtPrecedence(t *testing.T) {
	q := emptyQuota()
	if GoverningWeeklyResetAt(q, protocol.PoolFamilyOpus) != nil {
		t.Fatal("unknown reset must be nil")
	}
	q.LimitWindows = []protocol.PoolLimitWindow{{Slot: protocol.PoolSlotPrimary, WindowMinutes: intp(300), PoolFamilyQuota: protocol.PoolFamilyQuota{ResetAt: i64(1)}},
		{Slot: protocol.PoolSlotSecondary, WindowMinutes: intp(10080), PoolFamilyQuota: protocol.PoolFamilyQuota{ResetAt: i64(3)}}}
	if got := GoverningWeeklyResetAt(q, protocol.PoolFamilyOpus); *got != 3 {
		t.Fatalf("limit window = %d", *got)
	}
	q.SevenDayResetAt = i64(2)
	if got := GoverningWeeklyResetAt(q, protocol.PoolFamilyOpus); *got != 2 {
		t.Fatalf("seven day = %d", *got)
	}
	q.FamilyWeekly.Set(protocol.PoolFamilyOpus, &protocol.PoolFamilyQuota{ResetAt: i64(4)})
	if got := GoverningWeeklyResetAt(q, protocol.PoolFamilyOpus); *got != 4 {
		t.Fatalf("family = %d", *got)
	}
	if got := GoverningWeeklyResetAt(q, protocol.PoolFamilySonnet); *got != 2 {
		t.Fatalf("other family falls back to seven day = %d", *got)
	}
}

func TestAccountStatusAndBlockingReset(t *testing.T) {
	a := protocol.PoolAccount{Enabled: true}
	q := emptyQuota()
	if AccountStatus(a, q, 10) != protocol.PoolStatusReady {
		t.Fatal("ready")
	}
	q.FiveHourStatus, q.FiveHourResetAt = "rejected", i64(100)
	if AccountStatus(a, q, 10) != protocol.PoolStatusExhausted || AccountStatus(a, q, 100) != protocol.PoolStatusReady {
		t.Fatal("exhausted until reset")
	}
	if got := BlockingResetAt(q, protocol.PoolFamilyOther, 10); got == nil || *got != 100 {
		t.Fatalf("blocking reset = %v", got)
	}
	q.SevenDayUtilization = f64(0.99)
	if got := BlockingResetAt(q, protocol.PoolFamilyOther, 10); got == nil || *got != 100 {
		t.Fatalf("a window past the threshold but not refused must not block: %v", got)
	}
	q.SevenDayUtilization = f64(1)
	if BlockingResetAt(q, protocol.PoolFamilyOther, 10) != nil {
		t.Fatal("an exhausted window without reset makes the blocking reset unknown")
	}
	q.HeldUntil = i64(50)
	if AccountStatus(a, q, 10) != protocol.PoolStatusHeld {
		t.Fatal("held wins over exhausted")
	}
	q.Error = "boom"
	if AccountStatus(a, q, 10) != protocol.PoolStatusError {
		t.Fatal("error")
	}
	a.Enabled = false
	if AccountStatus(a, q, 10) != protocol.PoolStatusDisabled {
		t.Fatal("disabled")
	}
}

func TestEffectiveUtilizationTakesHighestActiveWindow(t *testing.T) {
	const now = 1000
	q := emptyQuota()
	if got := EffectiveUtilization(q, protocol.PoolFamilyOpus, now); got != 0 {
		t.Fatalf("unknown = %v, want 0", got)
	}
	q.FiveHourUtilization, q.FiveHourResetAt = f64(0.3), i64(now+1)
	q.SevenDayUtilization = f64(0.5)
	if got := EffectiveUtilization(q, protocol.PoolFamilyOpus, now); got != 0.5 {
		t.Fatalf("claude 5h/7d = %v, want 0.5", got)
	}
	q.FamilyWeekly.Set(protocol.PoolFamilyOpus, &protocol.PoolFamilyQuota{Utilization: f64(0.8), ResetAt: i64(now + 1)})
	if got := EffectiveUtilization(q, protocol.PoolFamilyOpus, now); got != 0.8 {
		t.Fatalf("opus family weekly = %v, want 0.8", got)
	}
	if got := EffectiveUtilization(q, protocol.PoolFamilySonnet, now); got != 0.5 {
		t.Fatalf("sonnet ignores opus family window = %v, want 0.5", got)
	}
	q.FamilyWeekly.Get(protocol.PoolFamilyOpus).ResetAt = i64(now)
	q.SevenDayResetAt = i64(now - 1)
	if got := EffectiveUtilization(q, protocol.PoolFamilyOpus, now); got != 0.3 {
		t.Fatalf("expired windows ignored = %v, want 0.3", got)
	}

	codex := emptyQuota()
	codex.LimitWindows = []protocol.PoolLimitWindow{
		{Slot: protocol.PoolSlotPrimary, PoolFamilyQuota: protocol.PoolFamilyQuota{Utilization: f64(0.2), ResetAt: i64(now + 1)}},
		{Slot: protocol.PoolSlotSecondary, PoolFamilyQuota: protocol.PoolFamilyQuota{Utilization: f64(0.7)}},
	}
	if got := EffectiveUtilization(codex, protocol.PoolFamilyOther, now); got != 0.7 {
		t.Fatalf("codex windows = %v, want 0.7", got)
	}
	codex.LimitWindows[1].ResetAt = i64(now)
	if got := EffectiveUtilization(codex, protocol.PoolFamilyOther, now); got != 0.2 {
		t.Fatalf("codex expired secondary = %v, want 0.2", got)
	}
}
