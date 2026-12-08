package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func ptr[T any](v T) *T { return &v }

func addPoolAccount(t *testing.T, s *Store, provider protocol.PoolProvider, label string, priority int) protocol.PoolAccount {
	t.Helper()
	a, err := s.InsertPoolAccount(context.Background(), protocol.PoolAccount{
		Provider: provider,
		Kind:     protocol.PoolAccountKindOAuth,
		Label:    label,
		Enabled:  true,
		Priority: priority,
	})
	if err != nil {
		t.Fatalf("InsertPoolAccount(%s): %v", label, err)
	}
	return a
}

func poolAccountIDs(t *testing.T, s *Store, provider protocol.PoolProvider) []string {
	t.Helper()
	all, err := s.ListPoolAccounts(context.Background())
	if err != nil {
		t.Fatalf("ListPoolAccounts: %v", err)
	}
	var ids []string
	for _, a := range all {
		if a.Provider == provider {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func TestPoolMigrationCreatesTables(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for _, table := range []string{"pool_accounts", "pool_quotas", "pool_affinity", "pool_active_account", "pool_thread_bypass"} {
		rows, err := s.ReadQuery(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table)
		if err != nil || len(rows.Values) != 1 {
			t.Fatalf("table %s missing: rows=%v err=%v", table, rows.Values, err)
		}
	}
	rows, err := s.ReadQuery(ctx, `SELECT name FROM schema_migrations WHERE version = 9`)
	if err != nil || len(rows.Values) != 1 || asString(rows.Values[0][0]) != "account_pool_tables" {
		t.Fatalf("migration 9 not recorded: rows=%v err=%v", rows.Values, err)
	}
}

func TestPoolAccountCRUD(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	if _, err := s.InsertPoolAccount(ctx, protocol.PoolAccount{Provider: "gemini", Kind: protocol.PoolAccountKindOAuth, Label: "x"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid provider err = %v, want ErrInvalidInput", err)
	}
	if _, err := s.InsertPoolAccount(ctx, protocol.PoolAccount{Provider: protocol.PoolProviderClaude, Kind: "token", Label: "x"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid kind err = %v, want ErrInvalidInput", err)
	}
	if _, err := s.InsertPoolAccount(ctx, protocol.PoolAccount{Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: " "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("blank label err = %v, want ErrInvalidInput", err)
	}

	in := protocol.PoolAccount{
		Provider:         protocol.PoolProviderCodex,
		Kind:             protocol.PoolAccountKindOAuth,
		Label:            "work",
		Email:            "dev@example.com",
		CodexAccountID:   "acct-1",
		SubscriptionType: "pro",
		RateLimitTier:    "tier-4",
		Enabled:          true,
		Priority:         3,
	}
	a, err := s.InsertPoolAccount(ctx, in)
	if err != nil {
		t.Fatalf("InsertPoolAccount: %v", err)
	}
	if a.ID == "" || a.CreatedAt == 0 {
		t.Fatalf("insert did not assign id/createdAt: %+v", a)
	}
	got, err := s.GetPoolAccount(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetPoolAccount: %v", err)
	}
	if !reflect.DeepEqual(got, a) {
		t.Fatalf("GetPoolAccount = %+v, want %+v", got, a)
	}
	if _, err := s.InsertPoolAccount(ctx, a); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate insert err = %v, want ErrAlreadyExists", err)
	}

	if got, err = s.SetPoolAccountEnabled(ctx, a.ID, false); err != nil || got.Enabled {
		t.Fatalf("SetPoolAccountEnabled = %+v, %v", got, err)
	}
	if got, err = s.SetPoolAccountPriority(ctx, a.ID, 7); err != nil || got.Priority != 7 {
		t.Fatalf("SetPoolAccountPriority = %+v, %v", got, err)
	}
	if got, err = s.SetPoolAccountSubscriptionType(ctx, a.ID, "max"); err != nil || got.SubscriptionType != "max" {
		t.Fatalf("SetPoolAccountSubscriptionType = %+v, %v", got, err)
	}
	const accountUUID = "3f1c0b52-6f4e-4d0b-9a59-0f0d0b2f8c11"
	if got, err = s.SetPoolAccountUUID(ctx, a.ID, accountUUID); err != nil || got.AccountUUID != accountUUID {
		t.Fatalf("SetPoolAccountUUID = %+v, %v", got, err)
	}
	if _, err := s.SetPoolAccountEnabled(ctx, "missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing err = %v, want ErrNotFound", err)
	}

	removed, err := s.DeletePoolAccount(ctx, a.ID)
	if err != nil || !removed {
		t.Fatalf("DeletePoolAccount = %v, %v", removed, err)
	}
	if _, err := s.GetPoolAccount(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete err = %v, want ErrNotFound", err)
	}
	if removed, err := s.DeletePoolAccount(ctx, a.ID); err != nil || removed {
		t.Fatalf("second DeletePoolAccount = %v, %v, want false", removed, err)
	}
}

func TestListPoolAccountsOrdersByProviderThenPriority(t *testing.T) {
	s := openTestStore(t)
	c2 := addPoolAccount(t, s, protocol.PoolProviderClaude, "c2", 2)
	x1 := addPoolAccount(t, s, protocol.PoolProviderCodex, "x1", 1)
	c1 := addPoolAccount(t, s, protocol.PoolProviderClaude, "c1", 1)

	all, err := s.ListPoolAccounts(context.Background())
	if err != nil {
		t.Fatalf("ListPoolAccounts: %v", err)
	}
	var got []string
	for _, a := range all {
		got = append(got, a.ID)
	}
	if want := []string{c1.ID, c2.ID, x1.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestDeletePoolAccountRemovesReferences(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	a := addPoolAccount(t, s, protocol.PoolProviderClaude, "a", 1)
	keep := addPoolAccount(t, s, protocol.PoolProviderCodex, "keep", 1)

	if err := s.UpsertPoolQuota(ctx, protocol.PoolQuota{AccountID: a.ID, PoolQuotaState: protocol.PoolQuotaState{Error: "boom"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolAffinityBinding(ctx, "conv-a", a.ID, 1000); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolAffinityBinding(ctx, "conv-keep", keep.ID, 1000); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, protocol.PoolProviderClaude, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, protocol.PoolProviderCodex, keep.ID); err != nil {
		t.Fatal(err)
	}

	if removed, err := s.DeletePoolAccount(ctx, a.ID); err != nil || !removed {
		t.Fatalf("DeletePoolAccount = %v, %v", removed, err)
	}

	quotas, err := s.ListPoolQuotas(ctx)
	if err != nil || len(quotas) != 0 {
		t.Fatalf("quotas after delete = %v, %v", quotas, err)
	}
	bindings, err := s.LoadPoolAffinityBindings(ctx, 0, 100)
	if err != nil || len(bindings) != 1 || bindings[0].Key != "conv-keep" {
		t.Fatalf("bindings after delete = %+v, %v", bindings, err)
	}
	active, err := s.LoadPoolActiveAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[protocol.PoolProvider]string{protocol.PoolProviderCodex: keep.ID}; !reflect.DeepEqual(active, want) {
		t.Fatalf("active after delete = %v, want %v", active, want)
	}
}

func TestRecordPoolAccountUsedThrottlesSameHost(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	a := addPoolAccount(t, s, protocol.PoolProviderClaude, "a", 1)

	steps := []struct {
		at      int64
		host    string
		changed bool
		wantAt  int64
	}{
		{at: 100_000, host: "h1", changed: true, wantAt: 100_000},  // first use
		{at: 130_000, host: "h1", changed: false, wantAt: 100_000}, // same host within 60s
		{at: 140_000, host: "h2", changed: true, wantAt: 140_000},  // host changed
		{at: 199_999, host: "h2", changed: false, wantAt: 140_000}, // 59.999s later
		{at: 200_000, host: "h2", changed: true, wantAt: 200_000},  // exactly 60s later
	}
	for i, step := range steps {
		changed, err := s.RecordPoolAccountUsed(ctx, a.ID, step.at, step.host)
		if err != nil || changed != step.changed {
			t.Fatalf("step %d: RecordPoolAccountUsed = %v, %v; want %v", i, changed, err, step.changed)
		}
		got, err := s.GetPoolAccount(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastUsedAt == nil || *got.LastUsedAt != step.wantAt {
			t.Fatalf("step %d: lastUsedAt = %v, want %d", i, got.LastUsedAt, step.wantAt)
		}
	}
	got, _ := s.GetPoolAccount(ctx, a.ID)
	if got.LastUsedHostID != "h2" {
		t.Fatalf("lastUsedHostId = %q, want h2", got.LastUsedHostID)
	}
	if changed, err := s.RecordPoolAccountUsed(ctx, "missing", 1, "h1"); err != nil || changed {
		t.Fatalf("missing account = %v, %v; want false, nil", changed, err)
	}
}

func TestReorderPoolAccounts(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	a := addPoolAccount(t, s, protocol.PoolProviderClaude, "a", 10)
	b := addPoolAccount(t, s, protocol.PoolProviderClaude, "b", 20)
	c := addPoolAccount(t, s, protocol.PoolProviderClaude, "c", 30)
	x := addPoolAccount(t, s, protocol.PoolProviderCodex, "x", 5)

	rejected := map[string][]string{
		"missing":        {a.ID, b.ID},
		"duplicate":      {a.ID, b.ID, b.ID},
		"duplicate+miss": {a.ID, a.ID, b.ID},
		"cross-provider": {a.ID, b.ID, c.ID, x.ID},
		"unknown":        {a.ID, b.ID, c.ID, "nope"},
		"empty":          {},
	}
	for name, ids := range rejected {
		if err := s.ReorderPoolAccounts(ctx, protocol.PoolProviderClaude, ids); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: err = %v, want ErrInvalidInput", name, err)
		}
		if got, want := poolAccountIDs(t, s, protocol.PoolProviderClaude), []string{a.ID, b.ID, c.ID}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: rejected reorder changed order to %v", name, got)
		}
	}
	if err := s.ReorderPoolAccounts(ctx, "gemini", nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid provider err = %v, want ErrInvalidInput", err)
	}

	if err := s.ReorderPoolAccounts(ctx, protocol.PoolProviderClaude, []string{c.ID, a.ID, b.ID}); err != nil {
		t.Fatalf("ReorderPoolAccounts: %v", err)
	}
	for id, want := range map[string]int{c.ID: 1, a.ID: 2, b.ID: 3, x.ID: 5} {
		got, err := s.GetPoolAccount(ctx, id)
		if err != nil || got.Priority != want {
			t.Fatalf("priority of %s = %d (%v), want %d", got.Label, got.Priority, err, want)
		}
	}
}

func TestPoolQuotaRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	const id = "acct-1"

	empty, err := s.GetPoolQuota(ctx, id)
	if err != nil {
		t.Fatalf("GetPoolQuota(empty): %v", err)
	}
	if empty.AccountID != id || empty.FiveHourUtilization != nil || empty.LimitWindows == nil || len(empty.LimitWindows) != 0 {
		t.Fatalf("empty quota = %+v", empty)
	}
	if raw, _ := json.Marshal(empty); !strings.Contains(string(raw), `"limitWindows":[]`) || !strings.Contains(string(raw), `"fable":null`) {
		t.Fatalf("empty quota JSON = %s", raw)
	}

	q := protocol.PoolQuota{AccountID: id, PoolQuotaState: protocol.PoolQuotaState{
		FiveHourUtilization: ptr(0.42),
		FiveHourResetAt:     ptr(int64(1_700_000_000_000)),
		FiveHourStatus:      "allowed",
		SevenDayUtilization: ptr(0.99),
		SevenDayResetAt:     ptr(int64(1_700_500_000_000)),
		SevenDayStatus:      "allowed_warning",
		RepresentativeClaim: "seven_day",
		LimitWindows: []protocol.PoolLimitWindow{
			{Slot: protocol.PoolSlotPrimary, WindowMinutes: ptr(300), PoolFamilyQuota: protocol.PoolFamilyQuota{
				Utilization: ptr(0.1), ResetAt: ptr(int64(5)), Status: "allowed", ObservedAt: 9, Source: protocol.PoolQuotaSourceHeader,
			}},
			{Slot: protocol.PoolSlotSecondary, PoolFamilyQuota: protocol.PoolFamilyQuota{ObservedAt: 9, Source: protocol.PoolQuotaSourceUsage}},
		},
		ObservedAt: ptr(int64(1_699_999_000_000)),
		HeldUntil:  ptr(int64(1_700_000_100_000)),
		Error:      "",
	}}
	q.FamilyWeekly.Set(protocol.PoolFamilyOpus, &protocol.PoolFamilyQuota{
		Utilization: ptr(1.0), ResetAt: ptr(int64(7)), Status: "rejected", ObservedAt: 8, Source: protocol.PoolQuotaSourceUsage,
	})
	q.FamilyWeekly.Set(protocol.PoolFamilyFable, &protocol.PoolFamilyQuota{ObservedAt: 8, Source: protocol.PoolQuotaSourceHeader})

	if err := s.UpsertPoolQuota(ctx, q); err != nil {
		t.Fatalf("UpsertPoolQuota: %v", err)
	}
	got, err := s.GetPoolQuota(ctx, id)
	if err != nil {
		t.Fatalf("GetPoolQuota: %v", err)
	}
	if !reflect.DeepEqual(got, q) {
		t.Fatalf("quota round trip:\n got  %+v\n want %+v", got, q)
	}

	// Upsert replaces every field, including clearing ones now nil.
	q2 := protocol.PoolQuota{AccountID: id, PoolQuotaState: protocol.PoolQuotaState{Error: "refresh failed"}}
	if err := s.UpsertPoolQuota(ctx, q2); err != nil {
		t.Fatalf("UpsertPoolQuota(replace): %v", err)
	}
	all, err := s.ListPoolQuotas(ctx)
	if err != nil {
		t.Fatalf("ListPoolQuotas: %v", err)
	}
	want := emptyPoolQuota(id)
	want.Error = "refresh failed"
	if len(all) != 1 || !reflect.DeepEqual(all[id], want) {
		t.Fatalf("ListPoolQuotas = %+v, want {%s: %+v}", all, id, want)
	}

	if err := s.UpsertPoolQuota(ctx, protocol.PoolQuota{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("upsert without account id err = %v, want ErrInvalidInput", err)
	}
	if err := s.DeletePoolQuota(ctx, id); err != nil {
		t.Fatalf("DeletePoolQuota: %v", err)
	}
	if got, _ := s.GetPoolQuota(ctx, id); !reflect.DeepEqual(got, emptyPoolQuota(id)) {
		t.Fatalf("quota after delete = %+v", got)
	}
}

func TestPoolAffinityPrunesStaleAndCapsNewest(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for _, b := range []PoolAffinityBinding{
		{Key: "stale", AccountID: "a", LastUsedAt: 100},
		{Key: "edge", AccountID: "a", LastUsedAt: 200},
		{Key: "k1", AccountID: "a", LastUsedAt: 300},
		{Key: "k2", AccountID: "b", LastUsedAt: 400},
		{Key: "k3", AccountID: "a", LastUsedAt: 500},
		{Key: "k4", AccountID: "b", LastUsedAt: 600},
	} {
		if err := s.UpsertPoolAffinityBinding(ctx, b.Key, b.AccountID, b.LastUsedAt); err != nil {
			t.Fatal(err)
		}
	}
	// Rebinding moves k1 to the newest slot and to account b.
	if err := s.UpsertPoolAffinityBinding(ctx, "k1", "b", 700); err != nil {
		t.Fatal(err)
	}

	got, err := s.LoadPoolAffinityBindings(ctx, 200, 3)
	if err != nil {
		t.Fatalf("LoadPoolAffinityBindings: %v", err)
	}
	want := []PoolAffinityBinding{
		{Key: "k3", AccountID: "a", LastUsedAt: 500},
		{Key: "k4", AccountID: "b", LastUsedAt: 600},
		{Key: "k1", AccountID: "b", LastUsedAt: 700},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bindings = %+v, want %+v", got, want)
	}
	// Pruning is persistent: a wider window does not bring k2 back.
	if again, _ := s.LoadPoolAffinityBindings(ctx, 0, 100); !reflect.DeepEqual(again, want) {
		t.Fatalf("bindings after reload = %+v, want %+v", again, want)
	}

	if err := s.DeletePoolAffinityBinding(ctx, "k3"); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.LoadPoolAffinityBindings(ctx, 0, 100); !reflect.DeepEqual(again, want[1:]) {
		t.Fatalf("bindings after delete = %+v, want %+v", again, want[1:])
	}
}

func TestPoolActiveAccounts(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if got, err := s.LoadPoolActiveAccounts(ctx); err != nil || len(got) != 0 {
		t.Fatalf("initial active = %v, %v", got, err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, protocol.PoolProviderClaude, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, protocol.PoolProviderCodex, "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, protocol.PoolProviderClaude, "b"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPoolActiveAccount(ctx, "gemini", "z"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid provider err = %v, want ErrInvalidInput", err)
	}
	got, err := s.LoadPoolActiveAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[protocol.PoolProvider]string{protocol.PoolProviderClaude: "b", protocol.PoolProviderCodex: "x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("active = %v, want %v", got, want)
	}
}

func TestPoolThreadBypass(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	check := func(want bool) {
		t.Helper()
		got, err := s.IsPoolThreadBypassed(ctx, "t1")
		if err != nil || got != want {
			t.Fatalf("IsPoolThreadBypassed = %v, %v; want %v", got, err, want)
		}
	}
	check(false)
	for _, step := range []bool{true, true, false, false, true} {
		if err := s.SetPoolThreadBypass(ctx, "t1", step); err != nil {
			t.Fatalf("SetPoolThreadBypass(%v): %v", step, err)
		}
		check(step)
	}
	if other, _ := s.IsPoolThreadBypassed(ctx, "t2"); other {
		t.Fatal("bypass leaked to another thread")
	}
	if err := s.SetPoolThreadBypass(ctx, "", true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty thread err = %v, want ErrInvalidInput", err)
	}
}

func TestPoolConfigDefaultsAndUpdates(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	cfg, err := s.GetPoolConfig(ctx)
	if err != nil || cfg != protocol.DefaultPoolConfig() {
		t.Fatalf("default config = %+v, %v", cfg, err)
	}

	mode := protocol.PoolRoutingWeeklyReset
	next, err := s.UpdatePoolConfig(ctx, protocol.PoolConfigUpdate{RoutingMode: &mode, SwitchThreshold: ptr(0.9)})
	if err != nil {
		t.Fatalf("UpdatePoolConfig: %v", err)
	}
	want := protocol.DefaultPoolConfig()
	want.RoutingMode = protocol.PoolRoutingWeeklyReset
	want.SwitchThreshold = 0.9
	if next != want {
		t.Fatalf("updated config = %+v, want %+v", next, want)
	}
	if cfg, err := s.GetPoolConfig(ctx); err != nil || cfg != want {
		t.Fatalf("reloaded config = %+v, %v; want %+v", cfg, err, want)
	}

	badMode := protocol.PoolRoutingMode("random")
	for name, u := range map[string]protocol.PoolConfigUpdate{
		"threshold zero": {SwitchThreshold: ptr(0.0)},
		"threshold > 1":  {SwitchThreshold: ptr(1.5)},
		"ftp url":        {AnthropicUpstreamBaseURL: ptr("ftp://example.com")},
		"routing mode":   {RoutingMode: &badMode},
	} {
		if _, err := s.UpdatePoolConfig(ctx, u); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	if cfg, _ := s.GetPoolConfig(ctx); cfg != want {
		t.Fatalf("rejected update changed config to %+v", cfg)
	}

	// A stored config missing newer keys reads them from the defaults.
	if err := s.SetSettingRaw(ctx, settingKeyPoolConfig, json.RawMessage(`{"switchThreshold":0.5}`)); err != nil {
		t.Fatal(err)
	}
	partial := protocol.DefaultPoolConfig()
	partial.SwitchThreshold = 0.5
	if cfg, err := s.GetPoolConfig(ctx); err != nil || cfg != partial {
		t.Fatalf("partial config = %+v, %v; want %+v", cfg, err, partial)
	}
}

func TestPoolProviderRoutingToggle(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for _, p := range []protocol.PoolProvider{protocol.PoolProviderClaude, protocol.PoolProviderCodex} {
		if on, err := s.IsPoolProviderRoutingEnabled(ctx, p); err != nil || !on {
			t.Fatalf("%s default = %v, %v; want true", p, on, err)
		}
	}
	if err := s.SetPoolProviderRoutingEnabled(ctx, protocol.PoolProviderCodex, false); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.IsPoolProviderRoutingEnabled(ctx, protocol.PoolProviderCodex); on {
		t.Fatal("codex routing still on after disable")
	}
	if on, _ := s.IsPoolProviderRoutingEnabled(ctx, protocol.PoolProviderClaude); !on {
		t.Fatal("disabling codex turned claude off")
	}
	if err := s.SetPoolProviderRoutingEnabled(ctx, protocol.PoolProviderCodex, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.IsPoolProviderRoutingEnabled(ctx, protocol.PoolProviderCodex); !on {
		t.Fatal("codex routing still off after enable")
	}
	if err := s.SetPoolProviderRoutingEnabled(ctx, "gemini", true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid provider err = %v, want ErrInvalidInput", err)
	}
}
