package protocol

import (
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

func TestRejectedIsStatusDriven(t *testing.T) {
	if (RateLimitWindow{UsedPercent: f64(100), Status: RateLimitStatusAllowed}).Rejected() {
		t.Fatal("100% while allowed (extra usage) must not be rejected")
	}
	if (RateLimitWindow{UsedPercent: f64(100)}).Rejected() {
		t.Fatal("100% without a status must not be rejected")
	}
	if !(RateLimitWindow{UsedPercent: f64(40), Status: "Rejected"}).Rejected() {
		t.Fatal("a rejected status must be rejected")
	}
}

func TestAppliesToModel(t *testing.T) {
	for _, tc := range []struct {
		scope, model string
		want         bool
	}{
		{"", "", true},
		{"", "claude-sonnet-5-5", true},
		{"Opus", "claude-opus-5-5", true},
		{"Opus", "opus", true},
		{"Opus", "claude-sonnet-5-5", false},
		{"Opus", "", false},
		{"Claude Opus 4", "claude-opus-4-1", true},
		{"Claude Opus 4", "claude-sonnet-4", false},
		{"Sonnet", "Claude-Sonnet-5-5", true},
	} {
		w := RateLimitWindow{Scope: tc.scope}
		if got := w.AppliesToModel(tc.model); got != tc.want {
			t.Errorf("scope=%q model=%q got %v want %v", tc.scope, tc.model, got, tc.want)
		}
	}
}

func TestRejectedWindow(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	past, soon, later := now.Add(-time.Minute), now.Add(time.Hour), now.Add(48*time.Hour)
	fresh := now.Add(-30 * time.Second)
	rl := ProviderRateLimits{UpdatedAt: &fresh, Windows: []RateLimitWindow{
		{ID: "past", Status: RateLimitStatusRejected, ResetsAt: &past},
		{ID: "soon", Status: RateLimitStatusRejected, ResetsAt: &soon},
		{ID: "full", UsedPercent: f64(100), ResetsAt: &later},
		{ID: "seven_day_opus", Scope: "Opus", Status: RateLimitStatusRejected, ResetsAt: &later},
	}}
	if w, ok := rl.RejectedWindow(now, "claude-sonnet-5-5"); !ok || w.ID != "soon" {
		t.Fatalf("sonnet: want soon, got %+v ok=%v", w, ok)
	}
	if w, ok := rl.RejectedWindow(now, "claude-opus-5-5"); !ok || w.ID != "seven_day_opus" {
		t.Fatalf("opus: want the later-resetting Opus window, got %+v ok=%v", w, ok)
	}

	// Only the Opus window is rejected: Sonnet threads are unaffected.
	opusOnly := ProviderRateLimits{UpdatedAt: &fresh, Windows: rl.Windows[3:]}
	if _, ok := opusOnly.RejectedWindow(now, "claude-sonnet-5-5"); ok {
		t.Fatal("an Opus-scoped limit must not flag a Sonnet thread")
	}

	// Stale values never report a limit hit.
	rl.Stale = true
	if _, ok := rl.RejectedWindow(now, "claude-opus-5-5"); ok {
		t.Fatal("stale data must not report a limit hit")
	}
}

func TestRejectedWindowWithoutResetExpires(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-time.Minute)
	rl := ProviderRateLimits{UpdatedAt: &seen, Windows: []RateLimitWindow{{ID: "five_hour", Status: RateLimitStatusRejected}}}
	if _, ok := rl.RejectedWindow(now, ""); !ok {
		t.Fatal("a just-reported rejection without a reset should count")
	}
	if _, ok := rl.RejectedWindow(now.Add(RateLimitRejectedNoResetTTL), ""); ok {
		t.Fatal("a rejection without a reset must expire once no newer update confirms it")
	}
	rl.UpdatedAt = nil
	if _, ok := rl.RejectedWindow(now, ""); ok {
		t.Fatal("a rejection with no update time must not persist")
	}
}

func TestIsUsageLimitError(t *testing.T) {
	for msg, want := range map[string]bool{
		"Claude AI usage limit reached|1765000000": true,
		"You've hit your limit · resets 3pm":       true,
		"You've hit your session limit":            true,
		"codex: usageLimitExceeded":                true,
		"usage_limit_exceeded":                     true,
		"429 rate limit exceeded":                  true,
		"rate_limit_error":                         true,
		"tool crashed: exit status 2":              false,
		"context limit exceeded":                   false,
		"output token limit reached":               false,
		"failed to generate: limit exceeded":       false,
		"operation limit reached":                  false,
		"prompt is too long: context limit":        false,
		"":                                         false,
	} {
		if got := IsUsageLimitError(msg); got != want {
			t.Errorf("IsUsageLimitError(%q)=%v want %v", msg, got, want)
		}
	}
}
