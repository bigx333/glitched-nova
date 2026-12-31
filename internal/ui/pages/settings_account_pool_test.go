package pages_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type poolCall struct {
	method string
	params any
}

type poolTestBackend struct {
	state.BaseBackend

	mu         sync.Mutex
	status     protocol.PoolStatus
	calls      []poolCall
	codexPolls []protocol.PoolCodexLoginPollResult
}

func (b *poolTestBackend) Call(_ context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, poolCall{method, params})
	write := func(v any) error {
		if result == nil {
			return nil
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, result)
	}
	acct := func(id string) *protocol.PoolAccountSummary {
		for i := range b.status.Accounts {
			if b.status.Accounts[i].ID == id {
				return &b.status.Accounts[i]
			}
		}
		return nil
	}
	switch method {
	case protocol.MethodPoolStatus:
		return write(b.status)
	case protocol.MethodPoolConfigSet:
		u := params.(protocol.PoolConfigUpdate)
		b.status.Config = b.status.Config.Apply(u)
		if u.ParentMode != nil && b.status.Parent != nil {
			b.status.Parent.Mode = *u.ParentMode
		}
		return write(b.status.Config)
	case protocol.MethodPoolRoutingSet:
		p := params.(protocol.PoolRoutingSetParams)
		if p.Provider == protocol.PoolProviderCodex {
			b.status.Routing.Codex = p.Enabled
		} else {
			b.status.Routing.Claude = p.Enabled
		}
		return write(b.status.Routing)
	case protocol.MethodPoolAccountEnable, protocol.MethodPoolAccountDisable:
		a := acct(params.(protocol.PoolAccountIDParams).ID)
		a.Enabled = method == protocol.MethodPoolAccountEnable
		if a.Enabled {
			a.Status = protocol.PoolStatusReady
		} else {
			a.Status = protocol.PoolStatusDisabled
		}
		return write(a)
	case protocol.MethodPoolAccountReorder:
		p := params.(protocol.PoolAccountReorderParams)
		for i, id := range p.AccountIDs {
			acct(id).Priority = i
		}
		return nil
	case protocol.MethodPoolAccountRemove:
		id := params.(protocol.PoolAccountIDParams).ID
		b.status.Accounts = slices.DeleteFunc(b.status.Accounts, func(a protocol.PoolAccountSummary) bool { return a.ID == id })
		return write(protocol.PoolAccountRemoveResult{Removed: true})
	case protocol.MethodPoolAccountAdd:
		p := params.(protocol.PoolAccountAddParams)
		a := protocol.PoolAccountSummary{PoolAccount: protocol.PoolAccount{ID: "new-key", Provider: p.Provider, Kind: protocol.PoolAccountKindAPIKey, Label: nonEmptyStr(p.Label, "API key"), Enabled: true, Priority: 9}, Status: protocol.PoolStatusReady}
		b.status.Accounts = append(b.status.Accounts, a)
		return write(protocol.PoolAccountAddResult{Account: a})
	case protocol.MethodPoolAccountRefreshUsage:
		return write(acct(params.(protocol.PoolAccountRefreshParams).ID))
	case protocol.MethodPoolLoginClaudeStart:
		return write(protocol.PoolClaudeLoginStartResult{SessionID: "claude-sess", AuthorizeURL: "https://claude.ai/oauth/authorize?code=true"})
	case protocol.MethodPoolLoginClaudeComplete:
		a := protocol.PoolAccountSummary{PoolAccount: protocol.PoolAccount{ID: "claude-new", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: "Fresh Claude", Enabled: true, Priority: 5}, Status: protocol.PoolStatusReady}
		b.status.Accounts = append(b.status.Accounts, a)
		return write(a)
	case protocol.MethodPoolLoginCodexStart:
		return write(protocol.PoolCodexLoginStartResult{SessionID: "codex-sess", VerificationURI: "https://auth.openai.com/codex/device", UserCode: "WXYZ-9876", ExpiresAt: time.Now().Add(15 * time.Minute).UnixMilli(), IntervalMS: 2000})
	case protocol.MethodPoolLoginCodexPoll:
		if len(b.codexPolls) == 0 {
			return write(protocol.PoolCodexLoginPollResult{Status: protocol.PoolLoginPending})
		}
		r := b.codexPolls[0]
		b.codexPolls = b.codexPolls[1:]
		if r.Account != nil {
			b.status.Accounts = append(b.status.Accounts, *r.Account)
		}
		return write(r)
	case protocol.MethodPoolLoginCodexCancel:
		return write(protocol.PoolCodexLoginCancelResult{Cancelled: true})
	}
	return nil
}

func (b *poolTestBackend) callsFor(method string) []poolCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []poolCall
	for _, c := range b.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func nonEmptyStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func ptrF(v float64) *float64 { return &v }
func ptrI(v int) *int         { return &v }
func ptrMS(t time.Time) *int64 {
	ms := t.UnixMilli()
	return &ms
}

func seedPoolStatus(now time.Time) protocol.PoolStatus {
	cfg := protocol.DefaultPoolConfig()
	return protocol.PoolStatus{
		Route:               "local",
		Accepting:           true,
		EnabledAccountCount: 3,
		Routing:             protocol.PoolAvailability{Claude: true, Codex: false},
		Config:              cfg,
		Hosts:               []protocol.PoolHubTokenSummary{{HostID: "host-lap", HostName: "Laptop", MintedAt: now.Add(-48 * time.Hour).UnixMilli()}},
		Accounts: []protocol.PoolAccountSummary{
			{
				PoolAccount: protocol.PoolAccount{ID: "work", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: "Work", Email: "work@example.com", SubscriptionType: "max", Enabled: true, Priority: 0},
				PoolQuotaState: protocol.PoolQuotaState{
					FiveHourUtilization: ptrF(0.42), FiveHourResetAt: ptrMS(now.Add(2*time.Hour + 15*time.Minute)),
					SevenDayUtilization: ptrF(0.61), SevenDayResetAt: ptrMS(now.Add(4 * 24 * time.Hour)),
					FamilyWeekly: protocol.PoolFamilyWeekly{Opus: &protocol.PoolFamilyQuota{Utilization: ptrF(0.33), ResetAt: ptrMS(now.Add(3 * 24 * time.Hour)), Source: protocol.PoolQuotaSourceHeader}},
				},
				Status: protocol.PoolStatusReady,
			},
			{
				PoolAccount: protocol.PoolAccount{ID: "side", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: "Side", SubscriptionType: "pro", Enabled: true, Priority: 1},
				PoolQuotaState: protocol.PoolQuotaState{
					FiveHourUtilization: ptrF(1), FiveHourResetAt: ptrMS(now.Add(90 * time.Minute)),
				},
				Status: protocol.PoolStatusExhausted,
			},
			{
				PoolAccount: protocol.PoolAccount{ID: "ci-key", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindAPIKey, Label: "CI key", Enabled: false, Priority: 2},
				Status:      protocol.PoolStatusDisabled,
			},
			{
				PoolAccount: protocol.PoolAccount{ID: "cdx", Provider: protocol.PoolProviderCodex, Kind: protocol.PoolAccountKindOAuth, Label: "Codex Plus", SubscriptionType: "plus", Enabled: true, Priority: 0},
				PoolQuotaState: protocol.PoolQuotaState{
					LimitWindows: []protocol.PoolLimitWindow{
						{Slot: protocol.PoolSlotPrimary, WindowMinutes: ptrI(300), PoolFamilyQuota: protocol.PoolFamilyQuota{Utilization: ptrF(0.12), ResetAt: ptrMS(now.Add(time.Hour))}},
						{Slot: protocol.PoolSlotSecondary, WindowMinutes: ptrI(10080), PoolFamilyQuota: protocol.PoolFamilyQuota{Utilization: ptrF(0.77), ResetAt: ptrMS(now.Add(5 * 24 * time.Hour))}},
					},
				},
				Status: protocol.PoolStatusError,
			},
		},
	}
}

type poolHarness struct {
	bk *poolTestBackend
	st *state.AppState
	tt *ui.Tester
}

func newPoolHarness(t *testing.T) *poolHarness {
	t.Helper()
	bk := &poolTestBackend{}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true},
		{ID: "codex", Name: "Codex", Available: true, Authenticated: true},
	})
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 4000)
	t.Cleanup(tt.Close)
	bk.status = seedPoolStatus(tt.Now())
	bk.status.Accounts[3].Error = "refresh token revoked"
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "accounts"})
	tt.Frame()
	return &poolHarness{bk: bk, st: st, tt: tt}
}

func (h *poolHarness) click(t *testing.T, label string) {
	t.Helper()
	if err := h.tt.Click(label); err != nil {
		t.Fatalf("click %q: %v", label, err)
	}
	h.tt.Frame()
}

func (h *poolHarness) wantText(t *testing.T, texts ...string) {
	t.Helper()
	for _, want := range texts {
		if !h.tt.HasText(want) {
			t.Fatalf("missing %q; texts=%q", want, h.tt.Texts())
		}
	}
}

func (h *poolHarness) hasTextPrefix(prefix string) bool {
	for _, txt := range h.tt.Texts() {
		if strings.HasPrefix(txt, prefix) {
			return true
		}
	}
	return false
}

func TestAccountPoolRendersAccountsQuotasAndProxiedBadge(t *testing.T) {
	h := newPoolHarness(t)
	if len(h.bk.callsFor(protocol.MethodPoolStatus)) == 0 {
		t.Fatal("page should load pool.status")
	}
	h.wantText(t,
		"Account pool", "Routing mode", "Sequential", "Weekly reset",
		"Claude accounts", "Codex accounts",
		"Work", "work@example.com", "Max", "Ready", "5H", "7D", "Opus 7D", "42%", "61%",
		"Side", "Pro",
		"CI key", "API key", "Disabled",
		"Codex Plus", "Plus", "Error", "refresh token revoked", "12%", "77%",
	)
	if !h.hasTextPrefix("Exhausted · resets in ") {
		t.Fatalf("exhausted account should show its reset; texts=%q", h.tt.Texts())
	}
	if !h.hasTextPrefix("Resets in 2 hr 15 min") {
		t.Fatalf("5H window should show its countdown; texts=%q", h.tt.Texts())
	}

	h.st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	h.tt.Frame()
	if n := strings.Count(strings.Join(h.tt.Texts(), "\n"), "Proxied"); n != 1 {
		t.Fatalf("want one Proxied badge (Claude routed, Codex not), got %d; texts=%q", n, h.tt.Texts())
	}
}

func TestAccountPoolFailedUsageRefresh(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Claude pool routing")
	h.wantText(t, "42%", "61%", "33%")
	now := h.tt.Now()
	a := &h.bk.status.Accounts[0]
	a.ObservedAt = ptrMS(now.Add(-5 * time.Minute))
	a.FiveHourResetAt = ptrMS(now.Add(3 * time.Second))
	a.UsageFailure = &protocol.PoolUsageFailure{Since: now.UnixMilli(), Reason: "Usage request failed (HTTP 500)."}
	h.click(t, "Refresh all")
	h.wantText(t, "42%", "61%", "33%", "HTTP 500", "Last seen 5 min ago")
	h.tt.Advance(3 * time.Second)
	h.tt.Frame()
	h.wantText(t, "61%", "33%")
	if h.tt.HasText("42%") {
		t.Fatal("5h percentage survived its reset during the grace period")
	}
	h.tt.Advance(7 * time.Second)
	h.tt.Frame()
	h.wantText(t, "work@example.com", "Last seen 5 min ago", "HTTP 500")
	if h.tt.HasText("42%") || h.tt.HasText("61%") || h.tt.HasText("33%") {
		t.Fatalf("old percentages in account pool: %q", h.tt.Texts())
	}
}

func TestAccountPoolSwitchesRoutingMode(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Weekly reset")
	calls := h.bk.callsFor(protocol.MethodPoolConfigSet)
	if len(calls) != 1 {
		t.Fatalf("config.set calls = %d", len(calls))
	}
	u := calls[0].params.(protocol.PoolConfigUpdate)
	if u.RoutingMode == nil || *u.RoutingMode != protocol.PoolRoutingWeeklyReset {
		t.Fatalf("update = %+v", u)
	}
	if h.st.PoolStatus.Config.RoutingMode != protocol.PoolRoutingWeeklyReset {
		t.Fatalf("state not refreshed: %s", h.st.PoolStatus.Config.RoutingMode)
	}
	h.click(t, "Sequential")
	calls = h.bk.callsFor(protocol.MethodPoolConfigSet)
	if len(calls) != 2 || *calls[1].params.(protocol.PoolConfigUpdate).RoutingMode != protocol.PoolRoutingSequential {
		t.Fatalf("calls = %+v", calls)
	}
	h.click(t, "Load balance")
	calls = h.bk.callsFor(protocol.MethodPoolConfigSet)
	if len(calls) != 3 || *calls[2].params.(protocol.PoolConfigUpdate).RoutingMode != protocol.PoolRoutingLoadBalance {
		t.Fatalf("calls = %+v", calls)
	}
	if h.st.PoolStatus.Config.RoutingMode != protocol.PoolRoutingLoadBalance {
		t.Fatalf("state not refreshed: %s", h.st.PoolStatus.Config.RoutingMode)
	}
}

func TestAccountPoolTogglesProviderRouting(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Codex pool routing")
	calls := h.bk.callsFor(protocol.MethodPoolRoutingSet)
	if len(calls) != 1 {
		t.Fatalf("routing.set calls = %d", len(calls))
	}
	if p := calls[0].params.(protocol.PoolRoutingSetParams); p.Provider != protocol.PoolProviderCodex || !p.Enabled {
		t.Fatalf("params = %+v", p)
	}
	if !h.st.IsProviderPooled("codex") {
		t.Fatal("codex should be pooled after enabling routing")
	}
	h.click(t, "Claude pool routing")
	if p := h.bk.callsFor(protocol.MethodPoolRoutingSet)[1].params.(protocol.PoolRoutingSetParams); p.Provider != protocol.PoolProviderClaude || p.Enabled {
		t.Fatalf("params = %+v", p)
	}
}

func TestAccountPoolAccountActions(t *testing.T) {
	h := newPoolHarness(t)

	h.click(t, "Disable Work")
	if c := h.bk.callsFor(protocol.MethodPoolAccountDisable); len(c) != 1 || c[0].params.(protocol.PoolAccountIDParams).ID != "work" {
		t.Fatalf("disable calls = %+v", c)
	}
	h.click(t, "Enable Work")
	if c := h.bk.callsFor(protocol.MethodPoolAccountEnable); len(c) != 1 || c[0].params.(protocol.PoolAccountIDParams).ID != "work" {
		t.Fatalf("enable calls = %+v", c)
	}

	h.click(t, "Move Work down")
	reorders := h.bk.callsFor(protocol.MethodPoolAccountReorder)
	if len(reorders) != 1 {
		t.Fatalf("reorder calls = %d", len(reorders))
	}
	p := reorders[0].params.(protocol.PoolAccountReorderParams)
	if p.Provider != protocol.PoolProviderClaude || strings.Join(p.AccountIDs, ",") != "side,work,ci-key" {
		t.Fatalf("reorder params = %+v", p)
	}
	h.click(t, "Move Work up")
	p = h.bk.callsFor(protocol.MethodPoolAccountReorder)[1].params.(protocol.PoolAccountReorderParams)
	if strings.Join(p.AccountIDs, ",") != "work,side,ci-key" {
		t.Fatalf("reorder params = %+v", p)
	}

	h.click(t, "Refresh Side usage")
	if c := h.bk.callsFor(protocol.MethodPoolAccountRefreshUsage); len(c) != 1 || c[0].params.(protocol.PoolAccountRefreshParams).ID != "side" {
		t.Fatalf("refresh calls = %+v", c)
	}

	h.click(t, "Remove Side")
	if len(h.bk.callsFor(protocol.MethodPoolAccountRemove)) != 0 {
		t.Fatal("remove must wait for confirmation")
	}
	h.click(t, "Confirm remove Side")
	if c := h.bk.callsFor(protocol.MethodPoolAccountRemove); len(c) != 1 || c[0].params.(protocol.PoolAccountIDParams).ID != "side" {
		t.Fatalf("remove calls = %+v", c)
	}
	h.tt.Frame()
	if h.tt.HasText("Remove Side") {
		t.Fatalf("removed account still shown; texts=%q", h.tt.Texts())
	}
}

func TestAccountPoolAddsAPIKey(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Add API key")
	if err := h.tt.Focus("Anthropic API key"); err != nil {
		t.Fatal(err)
	}
	h.tt.Type("sk-ant-test-123")
	if err := h.tt.Focus("API key label"); err != nil {
		t.Fatal(err)
	}
	h.tt.Type("Team key")
	h.click(t, "Save API key")
	c := h.bk.callsFor(protocol.MethodPoolAccountAdd)
	if len(c) != 1 {
		t.Fatalf("add calls = %d", len(c))
	}
	p := c[0].params.(protocol.PoolAccountAddParams)
	if p.Provider != protocol.PoolProviderClaude || p.SourceKind != protocol.PoolAccountSourceAPIKey || p.APIKey != "sk-ant-test-123" || p.Label != "Team key" {
		t.Fatalf("params = %+v", p)
	}
	h.tt.Frame()
	if h.tt.HasText("Add an Anthropic API key") {
		t.Fatal("API key panel should close after saving")
	}
	h.wantText(t, "Team key")
}

func TestAccountPoolClaudeOAuthFlow(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Sign in to Claude")
	if len(h.bk.callsFor(protocol.MethodPoolLoginClaudeStart)) != 1 {
		t.Fatal("claudeStart not called")
	}
	h.wantText(t, "https://claude.ai/oauth/authorize?code=true", "Open browser", "Copy URL")
	if err := h.tt.Focus("Claude authorization code"); err != nil {
		t.Fatal(err)
	}
	h.tt.Type("abc123#state")
	h.click(t, "Complete")
	c := h.bk.callsFor(protocol.MethodPoolLoginClaudeComplete)
	if len(c) != 1 {
		t.Fatalf("claudeComplete calls = %d", len(c))
	}
	if p := c[0].params.(protocol.PoolClaudeLoginCompleteParams); p.SessionID != "claude-sess" || p.Pasted != "abc123#state" {
		t.Fatalf("params = %+v", p)
	}
	h.tt.Frame()
	if h.tt.HasText("https://claude.ai/oauth/authorize?code=true") {
		t.Fatal("OAuth panel should close after completing")
	}
	h.wantText(t, "Fresh Claude")
}

func TestAccountPoolCodexDeviceLoginPollsUntilComplete(t *testing.T) {
	h := newPoolHarness(t)
	h.bk.codexPolls = []protocol.PoolCodexLoginPollResult{
		{Status: protocol.PoolLoginPending},
		{Status: protocol.PoolLoginComplete, Account: &protocol.PoolAccountSummary{
			PoolAccount: protocol.PoolAccount{ID: "cdx-new", Provider: protocol.PoolProviderCodex, Kind: protocol.PoolAccountKindOAuth, Label: "Codex Pro", Enabled: true, Priority: 3},
			Status:      protocol.PoolStatusReady,
		}},
	}
	h.click(t, "Sign in to Codex")
	h.wantText(t, "WXYZ-9876", "Copy code", "Open verification page")
	if !h.hasTextPrefix("Waiting for authorization · expires in ") {
		t.Fatalf("missing expiry countdown; texts=%q", h.tt.Texts())
	}
	for i := 0; i < 6 && len(h.bk.callsFor(protocol.MethodPoolLoginCodexPoll)) < 2; i++ {
		h.tt.Advance(time.Second)
	}
	if n := len(h.bk.callsFor(protocol.MethodPoolLoginCodexPoll)); n != 2 {
		t.Fatalf("codexPoll calls = %d, want 2", n)
	}
	h.tt.Frame()
	if h.tt.HasText("WXYZ-9876") {
		t.Fatal("device login panel should close on completion")
	}
	h.wantText(t, "Codex Pro")
	polls := len(h.bk.callsFor(protocol.MethodPoolLoginCodexPoll))
	h.tt.Advance(5 * time.Second)
	if len(h.bk.callsFor(protocol.MethodPoolLoginCodexPoll)) != polls {
		t.Fatal("polling must stop after completion")
	}
}

func TestAccountPoolCodexDeviceLoginCancel(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Sign in to Codex")
	h.click(t, "Cancel Codex sign-in")
	c := h.bk.callsFor(protocol.MethodPoolLoginCodexCancel)
	if len(c) != 1 || c[0].params.(protocol.PoolCodexLoginCancelParams).SessionID != "codex-sess" {
		t.Fatalf("cancel calls = %+v", c)
	}
	if h.tt.HasText("WXYZ-9876") {
		t.Fatal("panel should close on cancel")
	}
	h.tt.Advance(5 * time.Second)
	if n := len(h.bk.callsFor(protocol.MethodPoolLoginCodexPoll)); n != 0 {
		t.Fatalf("cancelled login polled %d times", n)
	}
}

func TestAccountPoolAdvancedSettings(t *testing.T) {
	h := newPoolHarness(t)
	h.click(t, "Show advanced pool settings")
	h.wantText(t, "Quota switch threshold", "Upstream base URLs", "Machine tokens", "Laptop")
	if err := h.tt.Focus("Switch threshold value"); err != nil {
		t.Fatal(err)
	}
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("0.9")
	h.click(t, "Save threshold")
	c := h.bk.callsFor(protocol.MethodPoolConfigSet)
	if len(c) != 1 {
		t.Fatalf("config.set calls = %d", len(c))
	}
	if u := c[0].params.(protocol.PoolConfigUpdate); u.SwitchThreshold == nil || *u.SwitchThreshold != 0.9 {
		t.Fatalf("update = %+v", u)
	}
	h.click(t, "Rotate token for Laptop")
	if r := h.bk.callsFor(protocol.MethodPoolTokenRotate); len(r) != 1 || r[0].params.(protocol.PoolTokenRotateParams).HostID != "host-lap" {
		t.Fatalf("rotate calls = %+v", r)
	}
}

func TestAccountPoolParentModeToggle(t *testing.T) {
	bk := &poolTestBackend{status: seedPoolStatus(time.Now())}
	bk.status.Accounts = nil
	bk.status.Routing = protocol.PoolAvailability{Claude: true, Codex: true}
	bk.status.Parent = &protocol.PoolParentStatus{BaseURL: "http://parent.local:28480", Mode: protocol.PoolParentProxy, Availability: protocol.PoolAvailability{Claude: true}}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	tt := ui.NewTester(func() { shell.RootView(st, newTestPages().RouteRenderer()) }, 1440, 4000)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "accounts"})
	tt.Frame()
	if !tt.HasText("Parent pool detected") {
		t.Fatalf("missing parent banner; texts=%q", tt.Texts())
	}
	if !st.IsProviderPooled("claude") || st.IsProviderPooled("codex") {
		t.Fatal("parent proxy should pool Claude only")
	}
	if err := tt.Click("Isolate"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	c := bk.callsFor(protocol.MethodPoolConfigSet)
	if len(c) != 1 || c[0].params.(protocol.PoolConfigUpdate).ParentMode == nil || *c[0].params.(protocol.PoolConfigUpdate).ParentMode != protocol.PoolParentIsolate {
		t.Fatalf("config.set calls = %+v", c)
	}
	if st.IsProviderPooled("claude") {
		t.Fatal("isolate with no accounts should not pool Claude")
	}
}
