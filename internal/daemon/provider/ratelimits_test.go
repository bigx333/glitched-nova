package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/protocol"
)

func pct(t *testing.T, w protocol.RateLimitWindow) float64 {
	t.Helper()
	if w.UsedPercent == nil {
		t.Fatalf("window %s: UsedPercent nil", w.ID)
	}
	return *w.UsedPercent
}

func TestRateLimitFailureStartsWithFirstMissedProbe(t *testing.T) {
	now := time.Now()
	good := RateLimitUpdate{ProviderID: "claude", Windows: []protocol.RateLimitWindow{{ID: "five_hour"}}}
	rl := MergeRateLimits(protocol.ProviderRateLimits{}, good, now.Add(-5*time.Minute))
	fail := RateLimitUpdate{ProviderID: "claude", Probe: true, Unavailable: "HTTP 500"}
	rl = MergeRateLimits(rl, fail, now)
	fail.Unavailable = "HTTP 503"
	retry := now.Add(3 * time.Second)
	rl = MergeRateLimits(rl, fail, retry)
	if rl.UnavailableSince == nil || !rl.UnavailableSince.Equal(now) || !rl.ProbedAt.Equal(retry) || rl.Unavailable != fail.Unavailable {
		t.Fatalf("after two failures: %+v", rl)
	}
	rl = MergeRateLimits(rl, good, retry)
	if rl.UnavailableSince != nil || rl.Unavailable != "" {
		t.Fatalf("after live usage: %+v", rl)
	}
	rl = MergeRateLimits(rl, fail, retry)
	if rl.UnavailableSince == nil || !rl.UnavailableSince.Equal(retry) {
		t.Fatalf("after another failure: %+v", rl)
	}
}

func TestParseClaudeRateLimitEventFull(t *testing.T) {
	line := []byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","utilization":0.83,"resetsAt":1796983200,"overageStatus":"rejected","isUsingOverage":false},"uuid":"u1","session_id":"s1"}`)
	u, status, ok := parseClaudeRateLimitEvent(line)
	if !ok || status != "allowed_warning" {
		t.Fatalf("ok=%v status=%q", ok, status)
	}
	if len(u.Windows) != 1 {
		t.Fatalf("windows=%+v", u.Windows)
	}
	w := u.Windows[0]
	if w.ID != "seven_day" || w.Kind != protocol.RateLimitWeekly || w.WindowDurationMins != weekWindowMins {
		t.Fatalf("window=%+v", w)
	}
	if got := pct(t, w); got < 82.9 || got > 83.1 {
		t.Fatalf("utilization 0.83 should be 83%%, got %v", got)
	}
	if w.ResetsAt == nil || !w.ResetsAt.Equal(time.Unix(1796983200, 0)) {
		t.Fatalf("resetsAt=%v", w.ResetsAt)
	}
	if w.Status != "allowed_warning" {
		t.Fatalf("status=%q", w.Status)
	}
}

func TestParseClaudeRateLimitEventMissingFields(t *testing.T) {
	cases := map[string]struct {
		line   string
		ok     bool
		status string
	}{
		"status only":       {`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`, false, "allowed"},
		"legacy top status": {`{"type":"rate_limit_event","status":"rejected"}`, false, "rejected"},
		"empty":             {`{"type":"rate_limit_event"}`, false, ""},
		"unknown bucket":    {`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"weird","utilization":0.5}}`, false, "allowed"},
		"no utilization":    {`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1796482800}}`, true, "rejected"},
		"garbage":           {`not json`, false, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			u, status, ok := parseClaudeRateLimitEvent([]byte(tc.line))
			if ok != tc.ok || status != tc.status {
				t.Fatalf("ok=%v status=%q, want ok=%v status=%q", ok, status, tc.ok, tc.status)
			}
			if ok && u.Windows[0].UsedPercent != nil {
				t.Fatalf("missing utilization must stay nil (never 0%%), got %v", *u.Windows[0].UsedPercent)
			}
		})
	}
}

func TestParseClaudeRateLimitEventScopedAndOverage(t *testing.T) {
	u, _, ok := parseClaudeRateLimitEvent([]byte(`{"rate_limit_info":{"rateLimitType":"seven_day_opus","utilization":0.1}}`))
	if !ok || u.Windows[0].Scope != "Opus" || u.Windows[0].Label != "Weekly · Opus" {
		t.Fatalf("scoped: ok=%v %+v", ok, u.Windows)
	}
	u, _, ok = parseClaudeRateLimitEvent([]byte(`{"rate_limit_info":{"rateLimitType":"overage","utilization":0.5}}`))
	if !ok || u.Windows[0].Kind != protocol.RateLimitOther || u.Windows[0].Label != "Extra usage" {
		t.Fatalf("overage: ok=%v %+v", ok, u.Windows)
	}
}

func TestParseClaudeUsageResponse(t *testing.T) {
	raw := json.RawMessage(`{
		"session": {},
		"subscription_type": "max",
		"rate_limits_available": true,
		"rate_limits": {
			"five_hour": {"utilization": 54, "resets_at": "2026-12-05T14:39:00Z"},
			"seven_day": {"utilization": 250, "resets_at": "2026-12-11T08:59:00+00:00"},
			"seven_day_opus": {"utilization": null, "resets_at": null},
			"seven_day_sonnet": null,
			"model_scoped": [
				{"display_name": "Fable", "utilization": 73, "resets_at": "2026-12-11T08:59:00Z"},
				{"display_name": "Ghost", "utilization": null, "resets_at": null}
			],
			"extra_usage": {"is_enabled": true, "monthly_limit": 50000, "used_credits": 4631, "utilization": 9.26}
		}
	}`)
	u := parseClaudeUsageResponse(raw)
	if !u.Probe || !u.Replace || u.Unavailable != "" {
		t.Fatalf("flags: %+v", u)
	}
	if u.PlanLabel != "Claude Max" {
		t.Fatalf("plan=%q", u.PlanLabel)
	}
	ids := make([]string, len(u.Windows))
	for i, w := range u.Windows {
		ids[i] = w.ID
	}
	want := []string{"five_hour", "seven_day", "seven_day_fable", "monthly_spend"}
	if len(ids) != len(want) {
		t.Fatalf("ids=%v want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids=%v want %v", ids, want)
		}
	}
	for i, want := range []time.Time{
		time.Date(2026, 12, 5, 14, 39, 0, 0, time.UTC),
		time.Date(2026, 12, 11, 8, 59, 0, 0, time.UTC),
	} {
		if got := u.Windows[i].ResetsAt; got == nil || !got.Equal(want) {
			t.Fatalf("%s resetsAt=%v want %v", u.Windows[i].ID, got, want)
		}
	}
	if pct(t, u.Windows[0]) != 54 {
		t.Fatalf("five_hour=%v", pct(t, u.Windows[0]))
	}
	if pct(t, u.Windows[1]) != 100 {
		t.Fatalf("seven_day should clamp to 100, got %v", pct(t, u.Windows[1]))
	}
	if u.Windows[2].Scope != "Fable" {
		t.Fatalf("scoped=%+v", u.Windows[2])
	}
	if got := pct(t, u.Windows[3]); got < 9.2 || got > 9.3 {
		t.Fatalf("monthly spend=%v", got)
	}
}

func TestParseClaudeUsageResponseUnavailable(t *testing.T) {
	for name, raw := range map[string]string{
		"api key":       `{"session":{},"rate_limits_available":false,"rate_limits":null}`,
		"empty":         ``,
		"no windows":    `{"rate_limits_available":true,"rate_limits":{"five_hour":null}}`,
		"missing block": `{"subscription_type":"pro"}`,
	} {
		t.Run(name, func(t *testing.T) {
			u := parseClaudeUsageResponse(json.RawMessage(raw))
			if u.Unavailable == "" || len(u.Windows) != 0 || u.Replace {
				t.Fatalf("want unavailable without windows, got %+v", u)
			}
		})
	}
}

func TestParseCodexRateLimitsUpdated(t *testing.T) {
	params := json.RawMessage(`{"rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":97,"windowDurationMins":300,"resetsAt":1796482800},"secondary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":1796983200}}}`)
	u, ok := parseCodexRateLimitsUpdated(params)
	if !ok || u.PlanLabel != "ChatGPT Pro" || len(u.Windows) != 2 {
		t.Fatalf("ok=%v %+v", ok, u)
	}
	p, s := u.Windows[0], u.Windows[1]
	if p.ID != "primary" || p.Kind != protocol.RateLimitSession || pct(t, p) != 97 || p.Status != protocol.RateLimitStatusAllowed {
		t.Fatalf("primary=%+v", p)
	}
	if s.ID != "secondary" || s.Kind != protocol.RateLimitWeekly || s.ShortLabel() != "7d" {
		t.Fatalf("secondary=%+v", s)
	}
	if p.ResetsAt == nil || p.ResetsAt.Unix() != 1796482800 {
		t.Fatalf("resetsAt=%v", p.ResetsAt)
	}
}

func TestParseCodexRateLimitsUpdatedMissingFields(t *testing.T) {
	// Sparse update: only secondary, no duration, no reset, no plan.
	u, ok := parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"secondary":{"usedPercent":12}}}`))
	if !ok || len(u.Windows) != 1 || u.PlanLabel != "" {
		t.Fatalf("ok=%v %+v", ok, u)
	}
	if w := u.Windows[0]; w.ID != "secondary" || w.WindowDurationMins != weekWindowMins || w.ResetsAt != nil {
		t.Fatalf("window=%+v", w)
	}
	// Window without usedPercent keeps percent unknown.
	u, ok = parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"primary":{"resetsAt":1796482800}}}`))
	if !ok || u.Windows[0].UsedPercent != nil {
		t.Fatalf("ok=%v %+v", ok, u)
	}
	// Free plan without duration uses a monthly primary.
	u, _ = parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"planType":"free","primary":{"usedPercent":5}}}`))
	if u.Windows[0].Kind != protocol.RateLimitMonthly {
		t.Fatalf("free primary kind=%s", u.Windows[0].Kind)
	}
	// Model-specific limit never overwrites the main allowance.
	if _, ok := parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"limitId":"gpt-5-codex-mini","primary":{"usedPercent":99}}}`)); ok {
		t.Fatal("model-specific snapshot should be ignored")
	}
	for _, raw := range []string{`{}`, `{"rateLimits":null}`, `nope`} {
		if _, ok := parseCodexRateLimitsUpdated(json.RawMessage(raw)); ok {
			t.Fatalf("%s should not parse", raw)
		}
	}
}

func TestParseCodexRateLimitsReachedMarksFullestWindow(t *testing.T) {
	u, _ := parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"rateLimitReachedType":"rate_limit_reached","primary":{"usedPercent":60},"secondary":{"usedPercent":99}}}`))
	if u.Windows[1].Status != protocol.RateLimitStatusRejected || u.Windows[0].Status == protocol.RateLimitStatusRejected {
		t.Fatalf("windows=%+v", u.Windows)
	}
	u, _ = parseCodexRateLimitsUpdated(json.RawMessage(`{"rateLimits":{"primary":{"usedPercent":100}}}`))
	// Without rateLimitReachedType, 100% alone is not a refusal.
	if u.Windows[0].Rejected() {
		t.Fatalf("100%% without a reached type must not be rejected: %+v", u.Windows[0])
	}
}

func TestParseCodexRateLimitsRead(t *testing.T) {
	u := parseCodexRateLimitsRead(json.RawMessage(`{"rateLimits":{"limitId":"other","primary":{"usedPercent":1}},"rateLimitsByLimitId":{"codex":{"planType":"plus","primary":{"usedPercent":30,"windowDurationMins":300}}}}`))
	if !u.Probe || !u.Replace || u.PlanLabel != "ChatGPT Plus" || len(u.Windows) != 1 || pct(t, u.Windows[0]) != 30 {
		t.Fatalf("%+v", u)
	}
	u = parseCodexRateLimitsRead(json.RawMessage(`{"rateLimits":{}}`))
	if u.Unavailable == "" || u.Replace {
		t.Fatalf("empty snapshot should be unavailable: %+v", u)
	}
	u = parseCodexRateLimitsRead(json.RawMessage(`[]`))
	if u.Unavailable == "" {
		t.Fatalf("bad json should be unavailable: %+v", u)
	}
}

func f64(v float64) *float64 { return &v }

func TestRateLimitStoreMergeNotifyAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rate-limits.json")
	st := NewRateLimitStore()
	st.SetPath(path)
	var pushes []protocol.ProviderRateLimits
	st.OnChange(func(rl protocol.ProviderRateLimits) { pushes = append(pushes, rl) })

	if _, ok := st.Get(ClaudeDriverID); ok {
		t.Fatal("empty store should have no claude entry")
	}
	// Future relative to the real clock: Get expires windows past their reset.
	reset := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", UsedPercent: f64(42), ResetsAt: &reset, WindowDurationMins: 300},
	}})
	// Partial update without percent keeps 42% but takes the new status.
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", Status: protocol.RateLimitStatusRejected},
	}})
	rl, _ := st.Get(ClaudeDriverID)
	w, _ := rl.Window("five_hour")
	if pct(t, w) != 42 || w.Status != protocol.RateLimitStatusRejected || w.ResetsAt == nil || w.Label != "Session (5h)" {
		t.Fatalf("merged window=%+v", w)
	}
	if rl.UpdatedAt == nil {
		t.Fatal("UpdatedAt should be set")
	}
	if len(pushes) != 2 {
		t.Fatalf("pushes=%d", len(pushes))
	}
	// An identical update is not pushed.
	if st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.01), Status: protocol.RateLimitStatusRejected}}}) {
		t.Fatal("unchanged update reported a change")
	}
	if len(pushes) != 2 {
		t.Fatalf("pushes after no-op=%d", len(pushes))
	}
	// Sub-threshold steps accumulate against the last pushed value.
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.04), Status: protocol.RateLimitStatusRejected}}})
	if !st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.08), Status: protocol.RateLimitStatusRejected}}}) {
		t.Fatal("drift past the threshold from the pushed value must push")
	}
	pushes = pushes[:2]

	// A failed probe keeps the last good windows and records the reason.
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Probe: true, Unavailable: "nope"})
	rl, _ = st.Get(ClaudeDriverID)
	if len(rl.Windows) != 1 || rl.Unavailable != "nope" || rl.ProbedAt == nil {
		t.Fatalf("after failed probe: %+v", rl)
	}
	// A full probe replaces the window set and clears Unavailable.
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Probe: true, Replace: true, PlanLabel: "Claude Max", Windows: []protocol.RateLimitWindow{
		{ID: "seven_day", Kind: protocol.RateLimitWeekly, UsedPercent: f64(18)},
		{ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: f64(43)},
	}})
	rl, _ = st.Get(ClaudeDriverID)
	if len(rl.Windows) != 2 || rl.Windows[0].ID != "five_hour" || rl.Unavailable != "" || rl.PlanLabel != "Claude Max" {
		t.Fatalf("after full probe: %+v", rl)
	}

	// Reload from disk: values come back stale.
	st2 := NewRateLimitStore()
	st2.SetPath(path)
	st2.Load()
	got, ok := st2.Get(ClaudeDriverID)
	if !ok || !got.Stale || len(got.Windows) != 2 || got.UpdatedAt == nil {
		t.Fatalf("reloaded=%+v ok=%v", got, ok)
	}
	if _, rejected := got.RejectedWindow(time.Now(), ""); rejected {
		t.Fatal("stale data must not report a limit hit")
	}
	// Fresh data clears stale and is pushed even when values match.
	var pushed bool
	st2.OnChange(func(protocol.ProviderRateLimits) { pushed = true })
	st2.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(43)}}})
	got, _ = st2.Get(ClaudeDriverID)
	if got.Stale || !pushed {
		t.Fatalf("stale=%v pushed=%v", got.Stale, pushed)
	}
}

func TestClaudeDiscoveryProbeReadsUsage(t *testing.T) {
	reg := NewRegistry(helperClaudeAdapter(t))
	if _, err := reg.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	// Discovery returns the models first; usage lands in the background.
	waitRateLimits(t, reg.RateLimits(), ClaudeDriverID, func(rl protocol.ProviderRateLimits) bool { return len(rl.Windows) == 2 })
	rl := reg.RateLimitSnapshot(ClaudeDriverID)
	if len(rl) != 1 || rl[0].PlanLabel != "Claude Max" || len(rl[0].Windows) != 2 {
		t.Fatalf("snapshot=%+v", rl)
	}
	if pct(t, rl[0].Windows[0]) != 42 || rl[0].Windows[0].ID != "five_hour" {
		t.Fatalf("five_hour=%+v", rl[0].Windows[0])
	}
}

func TestClaudeDiscoveryProbeUsageErrorIsBestEffort(t *testing.T) {
	a := helperClaudeAdapter(t)
	a.cfg.Env["HELPER_USAGE"] = "error"
	reg := NewRegistry(a)
	providers, err := reg.Refresh(context.Background())
	if err != nil || len(providers) != 1 || len(providers[0].Models) == 0 {
		t.Fatalf("models must survive a failed get_usage: %+v err=%v", providers, err)
	}
	waitRateLimits(t, reg.RateLimits(), ClaudeDriverID, func(rl protocol.ProviderRateLimits) bool { return rl.Unavailable != "" })
	rl := reg.RateLimitSnapshot(ClaudeDriverID)
	if len(rl) != 1 || rl[0].Unavailable == "" || len(rl[0].Windows) != 0 {
		t.Fatalf("snapshot=%+v", rl)
	}
}

func waitRateLimits(t *testing.T, st *RateLimitStore, id string, cond func(protocol.ProviderRateLimits) bool) protocol.ProviderRateLimits {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rl, ok := st.Get(id); ok && cond(rl) {
			return rl
		}
		time.Sleep(20 * time.Millisecond)
	}
	rl, _ := st.Get(id)
	t.Fatalf("timed out waiting for rate limits; last=%+v", rl)
	return rl
}

func TestClaudeLiveSessionProbeAndTurnEnd(t *testing.T) {
	a := helperClaudeAdapter(t)
	st := NewRateLimitStore()
	a.SetRateLimitStore(st)
	ctrl := NewTurnControl(context.Background())
	ctrl.SetKillGrace(100 * time.Millisecond)
	sess, err := a.StartSession(context.Background(), SessionRequest{ThreadID: "thr_rl", RunID: "run_rl"}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	go func() {
		for range sess.Events() {
		}
	}()
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "hello"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	// The turn-end probe asks the live session for usage.
	waitRateLimits(t, st, ClaudeDriverID, func(rl protocol.ProviderRateLimits) bool { return len(rl.Windows) == 2 })

	// An explicit probe reuses the live session (spawn=false).
	st2 := NewRateLimitStore()
	a.SetRateLimitStore(st2)
	if err := a.ProbeRateLimits(context.Background(), false); err != nil {
		t.Fatalf("ProbeRateLimits: %v", err)
	}
	if rl, ok := st2.Get(ClaudeDriverID); !ok || len(rl.Windows) != 2 {
		t.Fatalf("live probe=%+v ok=%v", rl, ok)
	}
}

func TestClaudeProbeWithoutSessionNeedsSpawn(t *testing.T) {
	a := helperClaudeAdapter(t)
	st := NewRateLimitStore()
	a.SetRateLimitStore(st)
	if err := a.ProbeRateLimits(context.Background(), false); err != nil {
		t.Fatalf("ProbeRateLimits: %v", err)
	}
	if _, ok := st.Get(ClaudeDriverID); ok {
		t.Fatal("no live session and spawn=false must not probe")
	}
	if err := a.ProbeRateLimits(context.Background(), true); err != nil {
		t.Fatalf("ProbeRateLimits spawn: %v", err)
	}
	if rl, ok := st.Get(ClaudeDriverID); !ok || len(rl.Windows) != 2 {
		t.Fatalf("spawned probe=%+v ok=%v", rl, ok)
	}
}

func TestCodexDiscoveryAndLiveProbe(t *testing.T) {
	a := helperCodexAdapter(t, "")
	reg := NewRegistry(a)
	if _, err := reg.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	waitRateLimits(t, reg.RateLimits(), CodexDriverID, func(rl protocol.ProviderRateLimits) bool { return len(rl.Windows) == 2 })
	rl := reg.RateLimitSnapshot(CodexDriverID)
	if len(rl) != 1 || rl[0].PlanLabel != "ChatGPT Plus" || len(rl[0].Windows) != 2 || pct(t, rl[0].Windows[0]) != 64 {
		t.Fatalf("snapshot=%+v", rl)
	}

	st := NewRateLimitStore()
	a.SetRateLimitStore(st)
	ctrl := NewTurnControl(context.Background())
	ctrl.SetKillGrace(100 * time.Millisecond)
	sess, err := a.StartSession(context.Background(), SessionRequest{ThreadID: "thr_rl", RunID: "run_rl"}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	if err := a.ProbeRateLimits(context.Background(), false); err != nil {
		t.Fatalf("ProbeRateLimits: %v", err)
	}
	if got, ok := st.Get(CodexDriverID); !ok || len(got.Windows) != 2 {
		t.Fatalf("live probe=%+v ok=%v", got, ok)
	}
}

func TestRegistryRefreshRateLimitsThrottlesSpawn(t *testing.T) {
	a := helperClaudeAdapter(t)
	reg := NewRegistry(a)
	// Not probed yet: never spawn for a CLI not known to be signed in.
	reg.RefreshRateLimits(context.Background(), "", true)
	if len(reg.RateLimitSnapshot("")) != 0 {
		t.Fatal("unprobed provider must not spawn a usage probe")
	}
	if _, err := reg.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRateLimits(t, reg.RateLimits(), ClaudeDriverID, func(rl protocol.ProviderRateLimits) bool { return len(rl.Windows) == 2 })
	// The discovery probe just read usage; a refresh right after must not
	// spawn again. Detect a spawn through a fresh store.
	st := NewRateLimitStore()
	a.SetRateLimitStore(st)
	allowRefresh := func() {
		reg.rlMu.Lock()
		delete(reg.rlRefresh, ClaudeDriverID)
		reg.rlMu.Unlock()
	}
	allowRefresh()
	reg.RefreshRateLimits(context.Background(), ClaudeDriverID, true)
	if _, ok := st.Get(ClaudeDriverID); ok {
		t.Fatal("refresh within the spawn interval must not spawn")
	}
	reg.rlMu.Lock()
	reg.rlSpawned[ClaudeDriverID] = time.Now().Add(-rateLimitSpawnMinInterval - time.Second)
	reg.rlMu.Unlock()
	// Within the refresh interval nothing probes, not even a spawn that is due.
	reg.RefreshRateLimits(context.Background(), ClaudeDriverID, true)
	if _, ok := st.Get(ClaudeDriverID); ok {
		t.Fatal("refresh within the refresh interval must not probe")
	}
	allowRefresh()
	reg.RefreshRateLimits(context.Background(), ClaudeDriverID, true)
	if _, ok := st.Get(ClaudeDriverID); !ok {
		t.Fatal("refresh after the interval should spawn a probe")
	}
}

func TestProbeClearsStaleRejection(t *testing.T) {
	st := NewRateLimitStore()
	reset := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	ev := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":%d}}`, reset.Unix())
	u, _, ok := parseClaudeRateLimitEvent([]byte(ev))
	if !ok {
		t.Fatal("parse rejected event")
	}
	st.Apply(u)
	if rl, _ := st.Get(ClaudeDriverID); !rl.Windows[0].Rejected() {
		t.Fatalf("setup: want rejected, got %+v", rl.Windows[0])
	}
	if !u.Rejected() {
		t.Fatal("a rejected update must say so, for the run that it ends")
	}

	// A probe still at 100% before the reset keeps the rejection.
	full := parseClaudeUsageResponse(json.RawMessage(fmt.Sprintf(`{"rate_limits":{"five_hour":{"utilization":100,"resets_at":%q}}}`, reset.Format(time.RFC3339))))
	st.Apply(full)
	if rl, _ := st.Get(ClaudeDriverID); !rl.Windows[0].Rejected() {
		t.Fatalf("probe at 100%% before the reset should keep the rejection: %+v", rl.Windows[0])
	}

	// After the window resets, a probe at 3% (no status) clears it.
	next := time.Now().Add(5 * time.Hour).UTC().Truncate(time.Second)
	probe := parseClaudeUsageResponse(json.RawMessage(fmt.Sprintf(`{"rate_limits":{"five_hour":{"utilization":3,"resets_at":%q}}}`, next.Format(time.RFC3339))))
	st.Apply(probe)
	rl, _ := st.Get(ClaudeDriverID)
	w, _ := rl.Window("five_hour")
	if w.Rejected() || pct(t, w) != 3 {
		t.Fatalf("probe at 3%% must clear the old rejection: %+v", w)
	}
	if _, rejected := rl.RejectedWindow(time.Now(), "claude-sonnet-5-5"); rejected {
		t.Fatal("no limit hit after the probe")
	}
}

func TestPartialUpdateAfterResetClearsRejection(t *testing.T) {
	st := NewRateLimitStore()
	clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return clock }
	reset := clock.Add(time.Hour)
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", UsedPercent: f64(100), ResetsAt: &reset, Status: protocol.RateLimitStatusRejected},
	}})
	clock = reset.Add(time.Minute)
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour"}}})
	st.now = func() time.Time { return reset.Add(-time.Minute) } // read the raw merged status
	rl, _ := st.Get(ClaudeDriverID)
	if rl.Windows[0].Rejected() {
		t.Fatalf("a rejection past its reset must not be inherited: %+v", rl.Windows[0])
	}
}

func TestStoreExpiresWindowsPastReset(t *testing.T) {
	st := NewRateLimitStore()
	clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return clock }
	reset := clock.Add(time.Hour)
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{
		{ID: "five_hour", UsedPercent: f64(100), ResetsAt: &reset, Status: protocol.RateLimitStatusRejected},
	}})
	clock = reset
	for _, rl := range append(st.Snapshot(), func() protocol.ProviderRateLimits { rl, _ := st.Get(ClaudeDriverID); return rl }()) {
		w := rl.Windows[0]
		if w.UsedPercent != nil || w.Rejected() {
			t.Fatalf("a window past its reset must not serve its old usage: %+v", w)
		}
	}
}

func TestClaudeOverageIsNotARefusal(t *testing.T) {
	for _, line := range []string{
		`{"rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"isUsingOverage":true}}`,
		`{"rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"overageStatus":"allowed"}}`,
	} {
		u, status, ok := parseClaudeRateLimitEvent([]byte(line))
		if !ok || status != "rejected" {
			t.Fatalf("parse %s: ok=%v status=%q", line, ok, status)
		}
		if w := u.Windows[0]; w.Rejected() || w.Status != protocol.RateLimitStatusWarning {
			t.Fatalf("overage in use must be a warning, not a refusal: %+v", w)
		}
	}
	u, _, _ := parseClaudeRateLimitEvent([]byte(`{"rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"overageStatus":"rejected"}}`))
	if !u.Windows[0].Rejected() {
		t.Fatalf("exhausted overage is a refusal: %+v", u.Windows[0])
	}
}

func TestExhaustedMonthlySpendIsNotARefusal(t *testing.T) {
	u := parseClaudeUsageResponse(json.RawMessage(`{"rate_limits":{"five_hour":{"utilization":10},"extra_usage":{"is_enabled":true,"monthly_limit":5000,"used_credits":5000}}}`))
	w, ok := u.Windows[len(u.Windows)-1], false
	for _, x := range u.Windows {
		if x.ID == "monthly_spend" {
			w, ok = x, true
		}
	}
	if !ok || pct(t, w) != 100 || w.Rejected() {
		t.Fatalf("monthly_spend at 100%% must not be a rejection: %+v ok=%v", w, ok)
	}
}

func TestLiveEventClearsUnavailable(t *testing.T) {
	st := NewRateLimitStore()
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Probe: true, Unavailable: "probe failed"})
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(12)}}})
	if rl, _ := st.Get(ClaudeDriverID); rl.Unavailable != "" {
		t.Fatalf("a good live event must clear Unavailable: %+v", rl)
	}
}

func TestStorePublishesLatestLast(t *testing.T) {
	st := NewRateLimitStore()
	st.SetPath(filepath.Join(t.TempDir(), "rl.json"))
	var mu sync.Mutex
	var last protocol.ProviderRateLimits
	st.OnChange(func(rl protocol.ProviderRateLimits) {
		mu.Lock()
		last = rl
		mu.Unlock()
	})
	var wg sync.WaitGroup
	for i := 1; i <= 64; i++ {
		wg.Add(1)
		go func(v float64) {
			defer wg.Done()
			st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(v)}}})
		}(float64(i))
	}
	wg.Wait()
	got, _ := st.Get(ClaudeDriverID)
	mu.Lock()
	defer mu.Unlock()
	if pct(t, last.Windows[0]) != pct(t, got.Windows[0]) {
		t.Fatalf("last push %v%% != stored %v%%", pct(t, last.Windows[0]), pct(t, got.Windows[0]))
	}
	reloaded := NewRateLimitStore()
	reloaded.SetPath(st.path)
	reloaded.Load()
	if rl, _ := reloaded.Get(ClaudeDriverID); pct(t, rl.Windows[0]) != pct(t, got.Windows[0]) {
		t.Fatalf("persisted %v%% != stored %v%%", pct(t, rl.Windows[0]), pct(t, got.Windows[0]))
	}
}

// Usage is attributed to the account that produced it: the pool's for a
// pooled session's turns, the CLI's own login for the rest.
func TestRateLimitsNameTheirAccount(t *testing.T) {
	codexHome, claudeHome := t.TempDir(), t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"dev@example.com"}`))
	write(filepath.Join(codexHome, "auth.json"), `{"tokens":{"account_id":"acc-1","id_token":"h.`+claims+`.s"}}`)
	write(filepath.Join(claudeHome, ".claude.json"), `{"oauthAccount":{"accountUuid":"u-1","organizationUuid":"o-1"}}`)
	for _, key := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		t.Setenv(key, "")
	}

	st := NewRateLimitStore()
	st.SetPooledAccounts(func(providerID, sessionID string) string {
		if sessionID != "sess-1" {
			return ""
		}
		return "pool-" + providerID
	})
	codex := NewCodexAdapter(CodexConfig{Env: map[string]string{"CODEX_HOME": codexHome}})
	claude := NewClaudeAdapter(ClaudeConfig{Env: map[string]string{"CLAUDE_CONFIG_DIR": claudeHome}})
	codex.SetRateLimitStore(st)
	claude.SetRateLimitStore(st)
	codexLogin, claudeLogin := codex.loginAccountKey(), claude.loginAccountKey(nil)
	if codexLogin == "" || claudeLogin == "" || codexLogin == claudeLogin {
		t.Fatalf("login keys %q, %q", codexLogin, claudeLogin)
	}

	pooled := map[string]string{accountpool.ParentURLEnv: "http://127.0.0.1:1/api/pool"}
	for _, tc := range []struct {
		name, session string
		env           map[string]string
		codex, claude string
	}{
		{"own login", "sess-1", nil, codexLogin, claudeLogin},
		{"pooled", "sess-1", pooled, "pool-codex", "pool-claude"},
		{"pooled, account not known", "sess-2", pooled, "", ""},
	} {
		cx := &codexSession{events: make(chan AgentEvent, 1), adapter: codex, providerSessionID: tc.session, req: SessionRequest{Env: tc.env}}
		cx.handleNotification("account/rateLimits/updated", json.RawMessage(`{"rateLimits":{"primary":{"usedPercent":64,"windowDurationMins":300}}}`), nil)
		if rl, _ := st.Get(CodexDriverID); len(rl.Windows) != 1 || rl.AccountKey != tc.codex {
			t.Errorf("%s: codex usage = %+v, want account %q", tc.name, rl, tc.codex)
		}
		cl := &claudeSession{events: make(chan AgentEvent, 1), adapter: claude, providerSessionID: tc.session, req: SessionRequest{Env: tc.env}}
		cl.handleLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","utilization":0.4}}`))
		if rl, _ := st.Get(ClaudeDriverID); len(rl.Windows) != 1 || rl.AccountKey != tc.claude {
			t.Errorf("%s: claude usage = %+v, want account %q", tc.name, rl, tc.claude)
		}
	}
}

func TestCodexAccountFollowsTheSessionsHome(t *testing.T) {
	login := func(id string) string {
		dir := t.TempDir()
		claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"dev@example.com"}`))
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{"account_id":"`+id+`","id_token":"h.`+claims+`.s"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a := NewCodexAdapter(CodexConfig{Env: map[string]string{"CODEX_HOME": login("one")}})
	s := &codexSession{adapter: a, req: SessionRequest{Env: map[string]string{"CODEX_HOME": login("two")}}}
	if got := s.accountKey(); got == "" || got == a.loginAccountKey() {
		t.Fatalf("session account %q, want the login in the session's own CODEX_HOME", got)
	}
}

func TestRateLimitStoreAccountSwitchDropsOldWindows(t *testing.T) {
	st := NewRateLimitStore()
	window := func(id string, used float64) []protocol.RateLimitWindow {
		return []protocol.RateLimitWindow{{ID: id, UsedPercent: &used}}
	}
	st.Apply(RateLimitUpdate{ProviderID: "claude", AccountKey: "a", PlanLabel: "Max", Windows: window("five_hour", 90)})
	// A failed probe says nothing about the account.
	st.Apply(RateLimitUpdate{ProviderID: "claude", Probe: true, Unavailable: "no usage"})
	if rl, _ := st.Get("claude"); rl.AccountKey != "a" || len(rl.Windows) != 1 {
		t.Fatalf("after a failed probe: %+v", rl)
	}
	st.Apply(RateLimitUpdate{ProviderID: "claude", AccountKey: "a", Windows: window("seven_day", 20)})
	if rl, _ := st.Get("claude"); len(rl.Windows) != 2 {
		t.Fatalf("same account merges: %+v", rl)
	}
	st.Apply(RateLimitUpdate{ProviderID: "claude", AccountKey: "b", Windows: window("seven_day", 3)})
	rl, _ := st.Get("claude")
	if rl.AccountKey != "b" || rl.PlanLabel != "" || len(rl.Windows) != 1 || rl.Windows[0].ID != "seven_day" {
		t.Fatalf("another account's windows and plan must go: %+v", rl)
	}
	st.Apply(RateLimitUpdate{ProviderID: "claude", AccountKey: "c", Probe: true, Unavailable: "no usage"})
	if rl, _ := st.Get("claude"); rl.AccountKey != "c" || len(rl.Windows) != 0 || rl.UpdatedAt != nil {
		t.Fatalf("after a failed probe of another login: %+v", rl)
	}
	// Nor may they come back through an unknown account.
	st.Apply(RateLimitUpdate{ProviderID: "claude", Windows: window("five_hour", 40)})
	st.Apply(RateLimitUpdate{ProviderID: "claude", AccountKey: "a", Windows: window("seven_day", 21)})
	if rl, _ := st.Get("claude"); rl.AccountKey != "a" || len(rl.Windows) != 1 {
		t.Fatalf("after an unknown account: %+v", rl)
	}
}

// With a login token, get_usage says that there are no limits, but each turn
// reports them.
func TestClaudeEventReportsAllWindows(t *testing.T) {
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798695990,"rateLimitType":"five_hour","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1798695990,"status":"allowed"},"seven_day":{"utilization":0.2,"resetsAt":1798695990,"status":"allowed"}}}}`
	u, _, ok := parseClaudeRateLimitEvent([]byte(line))
	if !ok || len(u.Windows) != 2 || u.Windows[0].ID != "five_hour" || pct(t, u.Windows[0]) != 42 || pct(t, u.Windows[1]) != 20 || u.Windows[1].ResetsAt == nil {
		t.Fatalf("windows = %+v", u.Windows)
	}
}

func TestClaudeSessionsThatCannotTellTheUsage(t *testing.T) {
	for _, key := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		t.Setenv(key, "")
	}
	a := NewClaudeAdapter(ClaudeConfig{})
	a.SetRateLimitStore(NewRateLimitStore())
	session := func(env map[string]string) *claudeSession {
		return &claudeSession{adapter: a, req: SessionRequest{Env: env}, done: make(chan struct{})}
	}
	pooled := session(map[string]string{accountpool.ParentURLEnv: "http://127.0.0.1:1/api/pool", "ANTHROPIC_AUTH_TOKEN": "t"})
	token := session(map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"})
	own := session(nil)
	a.rateLimits.addSession(pooled, pooled.done)
	a.rateLimits.addSession(token, token.done)
	if s, ok := a.rateLimits.pick(); ok {
		t.Errorf("asks %+v", s.req.Env)
	}
	a.rateLimits.addSession(own, own.done)
	if s, _ := a.rateLimits.pick(); s != own {
		t.Error("doesn't ask the session with a login of its own")
	}
}

// The CLI's own login and the sessions of the account pool are two accounts.
func TestStoreKeepsPooledUsageApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rl.json")
	st := NewRateLimitStore()
	st.SetPath(path)
	window := func(used float64) []protocol.RateLimitWindow {
		return []protocol.RateLimitWindow{{ID: "primary", UsedPercent: &used}}
	}
	st.Apply(RateLimitUpdate{ProviderID: "codex", AccountKey: "own", Windows: window(10)})
	st.Apply(RateLimitUpdate{ProviderID: "codex", AccountKey: "pool", Pooled: true, Windows: window(70)})
	check := func(st *RateLimitStore) {
		t.Helper()
		if all := st.Snapshot(); len(all) != 2 || all[0].AccountKey != "own" || all[1].AccountKey != "pool" || !all[1].Pooled {
			t.Errorf("snapshot = %+v", all)
		}
		if rl, _ := st.Get("codex"); rl.AccountKey != "pool" {
			t.Errorf("latest = %+v", rl)
		}
	}
	check(st)
	loaded := NewRateLimitStore()
	loaded.SetPath(path)
	loaded.Load()
	check(loaded)
}

func TestSnapshotLeavesOutASignedOutLogin(t *testing.T) {
	r := NewRegistry()
	used := 10.0
	for _, pooled := range []bool{false, true} {
		r.rateLimits.Apply(RateLimitUpdate{ProviderID: "codex", Pooled: pooled, Windows: []protocol.RateLimitWindow{{ID: "primary", UsedPercent: &used}}})
	}
	for _, tc := range []struct {
		out  string
		want int
	}{{"Not logged in", 1}, {"", 2}, {"network error", 2}, {"Logged in using ChatGPT", 2}} {
		info := protocol.ProviderInfo{ID: "codex"}
		parseCodexLoginStatus([]byte(tc.out), &info)
		r.probes["codex"] = info
		if got := r.RateLimitSnapshot(""); len(got) != tc.want {
			t.Errorf("%q: %+v, want %d", tc.out, got, tc.want)
		}
	}
	info := protocol.ProviderInfo{}
	parseClaudeAuthStatus([]byte(`{"loggedIn": false, "authMethod": "none"}`), &info)
	if !info.SignedOut || info.Authenticated {
		t.Errorf("claude: %+v", info)
	}
}

// The CLI can get another login while the hub is off.
func TestSnapshotDropsSavedUsageOfAnotherLogin(t *testing.T) {
	r := NewRegistry()
	r.Register(failingProber{MockAdapter: NewMockAdapter()})
	r.probes[MockDriverID] = protocol.ProviderInfo{Available: true, Authenticated: true}
	windows := []protocol.RateLimitWindow{{ID: "five_hour"}}
	for key, want := range map[string]int{"key": 1, "other": 0, "": 0} {
		r.rateLimits.byID[limitsKey{providerID: MockDriverID}] = protocol.ProviderRateLimits{ProviderID: MockDriverID, AccountKey: key, Windows: windows, Stale: true}
		if got := r.RateLimitSnapshot(""); len(got) != 1 || got[0].AccountKey != "key" || len(got[0].Windows) != want {
			t.Errorf("saved for %q: %+v", key, got)
		}
	}
}

type failingProber struct {
	*MockAdapter
	err error
}

func (p failingProber) loginKey() string { return "key" }

// A login has its entry before it told any usage, on every host.
func TestSnapshotListsALoginWithoutUsage(t *testing.T) {
	r := NewRegistry()
	r.Register(failingProber{MockAdapter: NewMockAdapter()})
	r.rateLimits.Apply(RateLimitUpdate{ProviderID: MockDriverID, Pooled: true})
	for _, tc := range []struct {
		info protocol.ProviderInfo
		want bool
	}{
		{protocol.ProviderInfo{Available: true, Authenticated: true}, true},
		{protocol.ProviderInfo{Available: true, SignedOut: true}, false},
		{protocol.ProviderInfo{Available: true}, false},
	} {
		r.probes[MockDriverID] = tc.info
		got := r.RateLimitSnapshot(MockDriverID)
		if listed := len(got) == 2 && !got[0].Pooled && got[0].AccountKey == "key" && got[0].Unavailable != ""; listed != tc.want {
			t.Errorf("%+v: %+v, want the login listed: %v", tc.info, got, tc.want)
		}
	}
}

func (p failingProber) ProbeRateLimits(context.Context, bool) error { return p.err }

func TestRefreshRecordsAFailedProbe(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{{context.DeadlineExceeded, true}, {context.Canceled, false}, {ErrSessionClosed, false}} {
		r := NewRegistry()
		r.Register(failingProber{NewMockAdapter(), tc.err})
		r.RefreshRateLimits(context.Background(), "", true)
		if rl, _ := r.RateLimits().Get(MockDriverID); (rl.Unavailable != "" && rl.AccountKey == "key") != tc.want {
			t.Errorf("%v: %+v", tc.err, rl)
		}
	}
}
