package accountpool

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/protocol"
)

const (
	usageUser = "11111111-1111-4111-8111-111111111111"
	usageOrg  = "22222222-2222-4222-8222-222222222222"
)

// usageUpstream answers usage and profile requests with what the test sets.
type usageUpstream struct {
	status          atomic.Int64
	usage, profile  atomic.Value
	asked, profiles atomic.Int64
}

func newUsageUpstream(t *testing.T) (*usageUpstream, func(*ServiceOptions)) {
	up := &usageUpstream{}
	up.status.Store(200)
	up.usage.Store(`{"five_hour":{"utilization":42,"resets_at":"2027-01-15T10:00:00Z"},"seven_day":{"utilization":7},"seven_day_opus":{"utilization":61}}`)
	up.profile.Store(`{"account":{"uuid":"` + usageUser + `"},"organization":{"uuid":"` + usageOrg + `"}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/profile" {
			up.profiles.Add(1)
			_, _ = io.WriteString(w, up.profile.Load().(string))
			return
		}
		up.asked.Add(1)
		w.WriteHeader(int(up.status.Load()))
		_, _ = io.WriteString(w, up.usage.Load().(string))
	}))
	t.Cleanup(srv.Close)
	return up, func(o *ServiceOptions) { o.ClaudeUsageURL, o.ClaudeProfileURL = srv.URL+"/usage", srv.URL+"/profile" }
}

func usageFixture(t *testing.T, tweak func(*ServiceOptions)) *fixture {
	t.Helper()
	return newFixture(t, func(w http.ResponseWriter, _ *http.Request, _ string) { writeJSON(w, 200, nil, map[string]string{}) }, tweak)
}

func (f *fixture) limits(provider string) []protocol.ProviderRateLimits {
	f.t.Helper()
	list, err := f.svc.UsageLimits(f.ctx, provider)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func TestUsageLimitsOfAPooledClaudeAccount(t *testing.T) {
	up, tweak := newUsageUpstream(t)
	f := usageFixture(t, tweak)
	id := f.addOAuth(protocol.PoolProviderClaude, "token").ID

	list := f.limits("claude")
	if len(list) != 1 || len(list[0].Windows) != 3 || list[0].Unavailable != "" || list[0].UpdatedAt == nil {
		t.Fatalf("limits = %+v", list)
	}
	rl := list[0]
	session, _ := rl.Window("five_hour")
	opus, _ := rl.Window("seven_day_opus")
	if *session.UsedPercent != 42 || session.ResetsAt == nil || session.Label != "Session (5h)" || *opus.UsedPercent != 61 || opus.Scope != "Opus" {
		t.Errorf("windows = %+v", rl.Windows)
	}
	// The same login in the CLI has the same key, before the pool served anything.
	own := ClaudeLoginKey([]byte(`{"oauthAccount":{"accountUuid":"` + usageUser + `","organizationUuid":"` + usageOrg + `"}}`))
	if own == "" || rl.AccountKey != own {
		t.Errorf("key %q, want %q", rl.AccountKey, own)
	}
	if rl.PoolAccountID != id || rl.AccountNumber != 1 || rl.AccountName != "token" {
		t.Errorf("identity = %+v", rl)
	}
	// Known once, the profile isn't asked for again, nor the usage at each look.
	asked := up.asked.Load()
	f.svc.RefreshLimits(f.ctx, "")
	if up.asked.Load() != asked {
		t.Error("asked for the usage twice within a minute")
	}
	f.now.Add(limitsRefreshIntervalMS + 1)
	f.svc.RefreshLimits(f.ctx, "codex")
	if up.asked.Load() != asked {
		t.Error("asked for the usage of another provider")
	}
	f.svc.RefreshLimits(f.ctx, "")
	if up.asked.Load() != asked+1 || up.profiles.Load() != 1 {
		t.Errorf("asked %d times more, and %d times for the profile", up.asked.Load()-asked, up.profiles.Load())
	}

	if _, err := f.svc.SetRouting(f.ctx, protocol.PoolProviderClaude, false); err != nil {
		t.Fatal(err)
	}
	if list := f.limits(""); len(list) != 0 {
		t.Errorf("not routed: %+v", list)
	}
	if _, err := f.svc.SetRouting(f.ctx, protocol.PoolProviderClaude, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.DisableAccount(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	if list := f.limits(""); len(list) != 0 {
		t.Errorf("turned off: %+v", list)
	}
}

func TestUsageLimitsSayWhyTheyAreNotKnown(t *testing.T) {
	up, tweak := newUsageUpstream(t)
	f := usageFixture(t, tweak)
	up.status.Store(403)
	id := f.addOAuth(protocol.PoolProviderClaude, "token").ID
	why := func(want string) {
		t.Helper()
		list := f.limits("claude")
		if len(list) != 1 || !strings.Contains(list[0].Unavailable, want) {
			t.Errorf("limits = %+v, want one that says %q", list, want)
		}
	}
	refresh := func(status int64, usage string) {
		up.status.Store(status)
		up.usage.Store(usage)
		f.now.Add(usageRefreshIntervalMS)
		f.svc.RefreshLimits(f.ctx, "")
	}
	why("refused to show this account's usage (HTTP 403)")
	refresh(200, `{"new_shape":true}`)
	why("Update Nova")
	refresh(500, ``)
	why("HTTP 500")
	refresh(429, ``)
	why("too often")
	asked := up.asked.Load()
	f.now.Add(2 * limitsRefreshIntervalMS)
	f.svc.RefreshLimits(f.ctx, "")
	if up.asked.Load() != asked {
		t.Error("asked again right after being asked not to")
	}
	refresh(200, `{"five_hour":{"utilization":3}}`)
	if list := f.limits("claude"); list[0].Unavailable != "" || len(list[0].Windows) != 1 {
		t.Errorf("after it worked: %+v", list)
	}
	// A failure keeps what is known, until an answer to a request tells more.
	refresh(500, ``)
	if list := f.limits("claude"); list[0].Unavailable == "" || len(list[0].Windows) != 1 {
		t.Errorf("after another failure: %+v", list)
	}
	f.now.Add(1)
	f.svc.hub.updateQuota(f.ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
		return QuotaFromClaudeHeaders(q, http.Header{"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.5"}}, protocol.PoolFamilyOpus, f.now.Load())
	})
	if list := f.limits("claude"); list[0].Unavailable != "" {
		t.Errorf("after a request told the usage: %+v", list)
	}
	refresh(500, "")
	if rl := f.limits("claude")[0]; rl.UnavailableSince == nil || rl.UnavailableSince.UnixMilli() != f.now.Load() {
		t.Errorf("first failure after fresh headers: %+v", rl)
	}
	f.svc.hub.markError(f.ctx, id, "OAuth refresh failed with HTTP 400.")
	why("no longer accepts this account's login")
}

func TestAutomaticUsageRefreshAnnouncesPoolChanges(t *testing.T) {
	up, tweak := newUsageUpstream(t)
	var changes atomic.Int64
	f := usageFixture(t, func(o *ServiceOptions) {
		tweak(o)
		// The server sends TableAccountPool on this callback, even for
		// accounts that provider.rateLimits doesn't list.
		o.OnChange = func() { changes.Add(1) }
	})
	id := f.addOAuth(protocol.PoolProviderClaude, "token").ID
	for _, routed := range []bool{true, false} {
		if _, err := f.svc.SetRouting(f.ctx, protocol.PoolProviderClaude, routed); err != nil {
			t.Fatal(err)
		}
		poll := func(code, wantChanges int64) {
			t.Helper()
			changes.Store(0)
			up.status.Store(code)
			f.now.Add(usageRefreshIntervalMS)
			f.svc.hub.refreshUsage(f.ctx, "", false) // same call as the five-minute ticker
			if got := changes.Load(); got != wantChanges {
				t.Errorf("routing %t, HTTP %d: got %d pool changes, want %d", routed, code, got, wantChanges)
			}
			status, err := f.svc.Status(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if failure := status.Accounts[0].UsageFailure; (failure != nil) != (code != 200) {
				t.Errorf("routing %t, HTTP %d: unexpected pool status %+v", routed, code, failure)
			}
		}
		poll(500, 1)
		poll(500, 0) // the same failure doesn't change the row
		poll(503, 1) // a different reason does
		poll(200, 1)
		poll(200, 0)

		// Fresh response headers can also clear a failure ahead of the next poll.
		poll(500, 1)
		changes.Store(0)
		f.now.Add(1)
		f.svc.hub.updateQuota(f.ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
			return QuotaFromClaudeHeaders(q, http.Header{"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.5"}}, protocol.PoolFamilyOpus, f.now.Load())
		})
		if changes.Load() != 1 {
			t.Errorf("routing %t: fresh usage headers did not announce recovery", routed)
		}
	}
}

func TestUsageFailureSurvivesRoutingOff(t *testing.T) {
	up, tweak := newUsageUpstream(t)
	f := usageFixture(t, tweak)
	id := f.addOAuth(protocol.PoolProviderClaude, "token").ID
	seen := f.now.Load()
	refresh := func(status int64) {
		t.Helper()
		up.status.Store(status)
		if _, err := f.svc.RefreshUsage(f.ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	first := f.now.Add(usageRefreshIntervalMS)
	refresh(500)
	if rl := f.limits("claude")[0]; rl.UnavailableSince == nil || rl.UnavailableSince.UnixMilli() != first || !strings.Contains(rl.Unavailable, "HTTP 500") {
		t.Fatalf("first failure: %+v", rl)
	}
	if _, err := f.svc.SetRouting(f.ctx, protocol.PoolProviderClaude, false); err != nil {
		t.Fatal(err)
	}
	f.now.Add(2000)
	refresh(503)
	status, err := f.svc.Status(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := status.Accounts[0]
	if len(f.limits("claude")) != 0 || a.UsageFailure == nil || a.UsageFailure.Since != first || !strings.Contains(a.UsageFailure.Reason, "HTTP 503") {
		t.Errorf("failure with routing off: %+v", a.UsageFailure)
	}
	if a.ObservedAt == nil || *a.ObservedAt != seen || a.Error != "" || a.Status != protocol.PoolStatusReady {
		t.Errorf("failed refresh changed quota or routing status: %+v", a)
	}
	refresh(200)
	if status, err := f.svc.Status(f.ctx); err != nil || status.Accounts[0].UsageFailure != nil {
		t.Fatalf("after recovery: %+v, %v", status.Accounts, err)
	}
}

// Older apps keep the last entry of a provider.
func TestUsageLimitsEndWithTheAccountInUse(t *testing.T) {
	up, tweak := newUsageUpstream(t)
	f := usageFixture(t, tweak)
	up.profile.Store(`{}`)
	first, second := f.addOAuth(protocol.PoolProviderClaude, "one").ID, f.addOAuth(protocol.PoolProviderClaude, "two").ID
	f.addAccounts(protocol.PoolProviderClaude, "sk-key")
	if _, err := f.st.RecordPoolAccountUsed(f.ctx, first, f.now.Load(), testHost); err != nil {
		t.Fatal(err)
	}
	list := f.limits("")
	if len(list) != 3 || list[0].AccountNumber != 3 || list[1].PoolAccountID != second || list[2].PoolAccountID != first {
		t.Fatalf("limits = %+v", list)
	}
	if !strings.Contains(list[0].Unavailable, "billed by use") {
		t.Errorf("API key: %+v", list[0])
	}
	if list[2].AccountKey != "" {
		t.Errorf("key %q of an account that isn't identified", list[2].AccountKey)
	}
}
