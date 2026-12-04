package provider

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func pct(t *testing.T, w protocol.RateLimitWindow) float64 {
	t.Helper()
	if w.UsedPercent == nil {
		t.Fatalf("window %s: UsedPercent nil", w.ID)
	}
	return *w.UsedPercent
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
	if !u.Windows[0].Rejected() {
		t.Fatalf("100%% should be rejected: %+v", u.Windows[0])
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
	reset := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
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
	if st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.01)}}}) {
		t.Fatal("unchanged update reported a change")
	}
	if len(pushes) != 2 {
		t.Fatalf("pushes after no-op=%d", len(pushes))
	}
	// Sub-threshold steps accumulate against the last pushed value.
	st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.04)}}})
	if !st.Apply(RateLimitUpdate{ProviderID: ClaudeDriverID, Windows: []protocol.RateLimitWindow{{ID: "five_hour", UsedPercent: f64(42.08)}}}) {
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
	if _, rejected := got.RejectedWindow(time.Now()); rejected {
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

func TestProviderRateLimitsRejectedWindow(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	past, soon, later := now.Add(-time.Minute), now.Add(time.Hour), now.Add(48*time.Hour)
	rl := protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{
		{ID: "a", UsedPercent: f64(100), ResetsAt: &past},
		{ID: "b", Status: "rejected", ResetsAt: &soon},
		{ID: "c", UsedPercent: f64(100), ResetsAt: &later},
		{ID: "d", UsedPercent: f64(80)},
	}}
	w, ok := rl.RejectedWindow(now)
	if !ok || w.ID != "c" {
		t.Fatalf("want latest-resetting rejected window c, got %+v ok=%v", w, ok)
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
	reg.RefreshRateLimits(context.Background(), ClaudeDriverID, true)
	if _, ok := st.Get(ClaudeDriverID); ok {
		t.Fatal("refresh within the spawn interval must not spawn")
	}
	reg.rlMu.Lock()
	reg.rlSpawned[ClaudeDriverID] = time.Now().Add(-rateLimitSpawnMinInterval - time.Second)
	reg.rlMu.Unlock()
	reg.RefreshRateLimits(context.Background(), ClaudeDriverID, true)
	if _, ok := st.Get(ClaudeDriverID); !ok {
		t.Fatal("refresh after the interval should spawn a probe")
	}
}
