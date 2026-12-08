package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPoolMethodScopes(t *testing.T) {
	for _, m := range []string{MethodPoolStatus, MethodPoolConfigGet, MethodPoolAccountList, MethodPoolBypassGet} {
		if got := RequiredScope(m); got != ScopeAgent {
			t.Fatalf("RequiredScope(%s) = %v, want ScopeAgent", m, got)
		}
	}
	for _, m := range []string{
		MethodPoolConfigSet, MethodPoolAccountAdd, MethodPoolAccountRemove, MethodPoolAccountEnable,
		MethodPoolAccountDisable, MethodPoolAccountSetPriority, MethodPoolAccountReorder,
		MethodPoolAccountRefreshUsage, MethodPoolLoginClaudeStart, MethodPoolLoginClaudeComplete,
		MethodPoolLoginCodexStart, MethodPoolLoginCodexPoll, MethodPoolLoginCodexCancel,
		MethodPoolRoutingSet, MethodPoolBypassSet, MethodPoolTokenRotate,
	} {
		if got := RequiredScope(m); got != ScopeFull {
			t.Fatalf("RequiredScope(%s) = %v, want ScopeFull", m, got)
		}
	}
}

func TestPoolEnumsRejectUnknownValues(t *testing.T) {
	cases := []struct {
		name  string
		valid func(string) bool
		good  []string
	}{
		{"provider", func(v string) bool { return PoolProvider(v).Valid() }, []string{"claude", "codex"}},
		{"kind", func(v string) bool { return PoolAccountKind(v).Valid() }, []string{"oauth", "api-key"}},
		{"routing", func(v string) bool { return PoolRoutingMode(v).Valid() }, []string{"sequential", "weekly-reset"}},
		{"parent", func(v string) bool { return PoolParentMode(v).Valid() }, []string{"proxy", "isolate"}},
		{"status", func(v string) bool { return PoolAccountStatus(v).Valid() }, []string{"disabled", "ready", "held", "exhausted", "error"}},
		{"family", func(v string) bool { return PoolModelFamily(v).Valid() }, []string{"fable", "sonnet", "opus", "haiku", "other"}},
		{"slot", func(v string) bool { return PoolLimitWindowSlot(v).Valid() }, []string{"primary", "secondary"}},
		{"source", func(v string) bool { return PoolQuotaSource(v).Valid() }, []string{"header", "usage"}},
		{"sourceKind", func(v string) bool { return PoolAccountSourceKind(v).Valid() }, []string{"import", "api-key"}},
		{"poll", func(v string) bool { return PoolLoginPollStatus(v).Valid() }, []string{"pending", "complete", "error"}},
	}
	for _, c := range cases {
		for _, v := range c.good {
			if !c.valid(v) {
				t.Fatalf("%s: %q rejected", c.name, v)
			}
		}
		for _, v := range []string{"", "unknown", strings.ToUpper(c.good[0])} {
			if c.valid(v) {
				t.Fatalf("%s: %q accepted", c.name, v)
			}
		}
	}
}

func TestPoolFamilyWeeklyGetSet(t *testing.T) {
	var w PoolFamilyWeekly
	for i, f := range AllPoolModelFamilies() {
		w.Set(f, &PoolFamilyQuota{ObservedAt: int64(i + 1)})
	}
	for i, f := range AllPoolModelFamilies() {
		if q := w.Get(f); q == nil || q.ObservedAt != int64(i+1) {
			t.Fatalf("Get(%s) = %+v, want observedAt %d", f, q, i+1)
		}
	}
	if w.Opus.ObservedAt != 3 {
		t.Fatalf("Set(opus) wrote the wrong field: %+v", w)
	}
	w.Set("gpt", &PoolFamilyQuota{ObservedAt: 99})
	if w.Get("gpt") != nil {
		t.Fatal("unknown family returned a quota")
	}
	w.Set(PoolFamilyOpus, nil)
	if w.Get(PoolFamilyOpus) != nil {
		t.Fatal("Set(nil) did not clear opus")
	}
}

func TestPoolFamilyWeeklyJSONKeepsEveryKey(t *testing.T) {
	raw, err := json.Marshal(PoolFamilyWeekly{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"fable":null,"sonnet":null,"opus":null,"haiku":null,"other":null}`; got != want {
		t.Fatalf("empty FamilyWeekly JSON = %s, want %s", got, want)
	}
}

func TestPoolAccountSummaryJSONIsFlat(t *testing.T) {
	s := PoolAccountSummary{
		PoolAccount:    PoolAccount{ID: "a1", Provider: PoolProviderClaude, Kind: PoolAccountKindOAuth, Label: "L", Enabled: true, Priority: 2},
		PoolQuotaState: PoolQuotaState{LimitWindows: []PoolLimitWindow{{Slot: PoolSlotPrimary, PoolFamilyQuota: PoolFamilyQuota{ObservedAt: 1, Source: PoolQuotaSourceHeader}}}},
		InFlight:       1,
		Status:         PoolStatusReady,
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "provider", "label", "priority", "familyWeekly", "limitWindows", "inFlight", "status"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("summary JSON missing top-level %q: %s", key, raw)
		}
	}
	window := m["limitWindows"].([]any)[0].(map[string]any)
	if window["slot"] != "primary" || window["source"] != "header" {
		t.Fatalf("limit window JSON not flat: %v", window)
	}
}

func TestPoolConfigApplyAndValidate(t *testing.T) {
	def := DefaultPoolConfig()
	if err := def.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}
	if def.AnthropicUpstreamBaseURL != "https://api.anthropic.com" ||
		def.CodexUpstreamBaseURL != "https://chatgpt.com/backend-api/codex" ||
		def.SwitchThreshold != 0.98 || def.RoutingMode != PoolRoutingSequential || def.ParentMode != PoolParentProxy {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	url := "http://127.0.0.1:9000"
	parent := PoolParentIsolate
	got := def.Apply(PoolConfigUpdate{CodexUpstreamBaseURL: &url, ParentMode: &parent})
	want := def
	want.CodexUpstreamBaseURL = url
	want.ParentMode = PoolParentIsolate
	if got != want {
		t.Fatalf("Apply = %+v, want %+v", got, want)
	}
	if def.Apply(PoolConfigUpdate{}) != def {
		t.Fatal("empty update changed config")
	}

	one := 1.0
	if err := def.Apply(PoolConfigUpdate{SwitchThreshold: &one}).Validate(); err != nil {
		t.Fatalf("threshold 1 rejected: %v", err)
	}
	for name, cfg := range map[string]PoolConfig{
		"zero threshold":   func() PoolConfig { c := def; c.SwitchThreshold = 0; return c }(),
		"above one":        func() PoolConfig { c := def; c.SwitchThreshold = 1.01; return c }(),
		"relative url":     func() PoolConfig { c := def; c.AnthropicUpstreamBaseURL = "/v1"; return c }(),
		"ws url":           func() PoolConfig { c := def; c.CodexUpstreamBaseURL = "wss://x"; return c }(),
		"bad routing mode": func() PoolConfig { c := def; c.RoutingMode = "round-robin"; return c }(),
		"bad parent mode":  func() PoolConfig { c := def; c.ParentMode = ""; return c }(),
	} {
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: Validate accepted %+v", name, cfg)
		}
	}
}
