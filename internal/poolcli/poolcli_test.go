package poolcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type call struct {
	method string
	params any
}

type fakeClient struct {
	mu    sync.Mutex
	calls []call

	status     *protocol.PoolStatus
	config     protocol.PoolConfig
	removed    bool
	pollQueue  []protocol.PoolCodexLoginPollResult
	pollErr    error
	onPoll     func()
	failMethod string
}

func newFake() *fakeClient {
	return &fakeClient{config: protocol.DefaultPoolConfig(), removed: true}
}

func (f *fakeClient) record(method string, params any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{method, params})
	if f.failMethod == method {
		return errors.New("boom")
	}
	return nil
}

func (f *fakeClient) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.method
	}
	return out
}

func (f *fakeClient) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func acct(id, label string) *protocol.PoolAccountSummary {
	return &protocol.PoolAccountSummary{PoolAccount: protocol.PoolAccount{ID: id, Label: label, Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Enabled: true, Priority: 3}, Status: protocol.PoolStatusReady}
}

func (f *fakeClient) PoolStatus(context.Context) (*protocol.PoolStatus, error) {
	if err := f.record("status", nil); err != nil {
		return nil, err
	}
	return f.status, nil
}
func (f *fakeClient) PoolConfigGet(context.Context) (*protocol.PoolConfig, error) {
	_ = f.record("config.get", nil)
	c := f.config
	return &c, nil
}
func (f *fakeClient) PoolConfigSet(_ context.Context, p protocol.PoolConfigUpdate) (*protocol.PoolConfig, error) {
	_ = f.record("config.set", p)
	c := f.config.Apply(p)
	return &c, nil
}
func (f *fakeClient) PoolAccountList(context.Context) (*protocol.PoolAccountListResult, error) {
	_ = f.record("account.list", nil)
	return &protocol.PoolAccountListResult{Accounts: []protocol.PoolAccountSummary{*acct("a1", "Work")}}, nil
}
func (f *fakeClient) PoolAccountAdd(_ context.Context, p protocol.PoolAccountAddParams) (*protocol.PoolAccountAddResult, error) {
	if err := f.record("account.add", p); err != nil {
		return nil, err
	}
	return &protocol.PoolAccountAddResult{Account: *acct("new", "Added")}, nil
}
func (f *fakeClient) PoolAccountRemove(_ context.Context, id string) (*protocol.PoolAccountRemoveResult, error) {
	_ = f.record("account.remove", id)
	return &protocol.PoolAccountRemoveResult{Removed: f.removed}, nil
}
func (f *fakeClient) PoolAccountEnable(_ context.Context, id string) (*protocol.PoolAccountSummary, error) {
	_ = f.record("account.enable", id)
	return acct(id, "x"), nil
}
func (f *fakeClient) PoolAccountDisable(_ context.Context, id string) (*protocol.PoolAccountSummary, error) {
	_ = f.record("account.disable", id)
	return acct(id, "x"), nil
}
func (f *fakeClient) PoolAccountSetPriority(_ context.Context, p protocol.PoolAccountSetPriorityParams) (*protocol.PoolAccountSummary, error) {
	_ = f.record("account.setPriority", p)
	a := acct(p.AccountID, "Work")
	a.Priority = p.Priority
	return a, nil
}
func (f *fakeClient) PoolAccountReorder(_ context.Context, p protocol.PoolAccountReorderParams) (*protocol.PoolAccountListResult, error) {
	_ = f.record("account.reorder", p)
	return &protocol.PoolAccountListResult{}, nil
}
func (f *fakeClient) PoolAccountRefreshUsage(_ context.Context, id string) (*protocol.PoolAccountSummary, error) {
	_ = f.record("account.refreshUsage", id)
	return acct(id, "x"), nil
}
func (f *fakeClient) PoolLoginClaudeStart(context.Context) (*protocol.PoolClaudeLoginStartResult, error) {
	_ = f.record("login.claudeStart", nil)
	return &protocol.PoolClaudeLoginStartResult{SessionID: "cs1", AuthorizeURL: "https://claude.example/authorize"}, nil
}
func (f *fakeClient) PoolLoginClaudeComplete(_ context.Context, p protocol.PoolClaudeLoginCompleteParams) (*protocol.PoolAccountSummary, error) {
	_ = f.record("login.claudeComplete", p)
	return acct("c1", "Claude Max"), nil
}
func (f *fakeClient) PoolLoginCodexStart(context.Context) (*protocol.PoolCodexLoginStartResult, error) {
	_ = f.record("login.codexStart", nil)
	return &protocol.PoolCodexLoginStartResult{SessionID: "xs1", VerificationURI: "https://auth.example/device", UserCode: "ABCD-1234", IntervalMS: 5000}, nil
}
func (f *fakeClient) PoolLoginCodexPoll(ctx context.Context, session string) (*protocol.PoolCodexLoginPollResult, error) {
	_ = f.record("login.codexPoll", session)
	if f.onPoll != nil {
		f.onPoll()
	}
	if f.pollErr != nil {
		return nil, f.pollErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pollQueue) == 0 {
		return &protocol.PoolCodexLoginPollResult{Status: protocol.PoolLoginPending}, nil
	}
	r := f.pollQueue[0]
	f.pollQueue = f.pollQueue[1:]
	return &r, nil
}
func (f *fakeClient) PoolLoginCodexCancel(ctx context.Context, session string) (*protocol.PoolCodexLoginCancelResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	_ = f.record("login.codexCancel", session)
	return &protocol.PoolCodexLoginCancelResult{Cancelled: true}, nil
}
func (f *fakeClient) PoolRoutingSet(_ context.Context, p protocol.PoolRoutingSetParams) (*protocol.PoolAvailability, error) {
	_ = f.record("routing.set", p)
	return &protocol.PoolAvailability{}, nil
}
func (f *fakeClient) PoolBypassSet(_ context.Context, p protocol.PoolBypassSetParams) (*protocol.PoolBypassStatus, error) {
	_ = f.record("bypass.set", p)
	return &protocol.PoolBypassStatus{ThreadID: p.ThreadID, Bypassed: p.Bypassed}, nil
}
func (f *fakeClient) PoolBypassGet(_ context.Context, id string) (*protocol.PoolBypassStatus, error) {
	_ = f.record("bypass.get", id)
	return &protocol.PoolBypassStatus{ThreadID: id}, nil
}
func (f *fakeClient) PoolTokenRotate(_ context.Context, host string) (*protocol.PoolHubTokenSummary, error) {
	_ = f.record("token.rotate", host)
	return &protocol.PoolHubTokenSummary{HostID: host, HostName: "Laptop"}, nil
}

type harness struct {
	fake   *fakeClient
	stdout bytes.Buffer
	stderr bytes.Buffer
	stdin  string
	dialed struct {
		dataDir string
		dev     bool
		n       int
	}
	release int
}

func (h *harness) run(t *testing.T, args ...string) error {
	t.Helper()
	return h.runCtx(context.Background(), args...)
}

func (h *harness) runCtx(ctx context.Context, args ...string) error {
	h.stdout.Reset()
	h.stderr.Reset()
	return Run(ctx, "nova", args, Env{
		Stdin:  strings.NewReader(h.stdin),
		Stdout: &h.stdout,
		Stderr: &h.stderr,
		Dial: func(_ context.Context, dataDir string, dev bool) (Client, func(), error) {
			h.dialed.dataDir, h.dialed.dev = dataDir, dev
			h.dialed.n++
			return h.fake, func() { h.release++ }, nil
		},
		PollInterval: time.Millisecond,
	})
}

func newHarness() *harness { return &harness{fake: newFake()} }

func TestGlobalFlagsAnywhere(t *testing.T) {
	h := newHarness()
	if err := h.run(t, "account", "--data-dir", "/tmp/nova", "list", "--dev"); err != nil {
		t.Fatal(err)
	}
	if h.dialed.dataDir != "/tmp/nova" || !h.dialed.dev {
		t.Fatalf("dial = %+v", h.dialed)
	}
	if h.release != 1 {
		t.Fatalf("release called %d times", h.release)
	}
	if !strings.Contains(h.stdout.String(), "Work") {
		t.Fatalf("list output = %q", h.stdout.String())
	}
}

func TestHelpNeedsNoDaemon(t *testing.T) {
	h := newHarness()
	if err := h.run(t, "account", "add", "--help"); err != nil {
		t.Fatal(err)
	}
	if h.dialed.n != 0 {
		t.Fatal("help dialed the daemon")
	}
	if !strings.Contains(h.stdout.String(), "pool account add --provider") {
		t.Fatalf("help = %q", h.stdout.String())
	}
	if err := h.run(t, "--help"); err != nil || !strings.Contains(h.stdout.String(), "pool token rotate") {
		t.Fatalf("top help err=%v out=%q", err, h.stdout.String())
	}
}

func TestUsageErrorsNeedNoDaemon(t *testing.T) {
	cases := [][]string{
		{},
		{"nope"},
		{"account", "remove"},
		{"account", "priority", "a1"},
		{"account", "reorder", "claude"},
		{"status", "extra"},
		{"status", "--provider", "claude"},
		{"account", "list", "--bogus"},
		{"routing", "claude", "--session", "x"},
	}
	for _, args := range cases {
		h := newHarness()
		if err := h.run(t, args...); err == nil {
			t.Errorf("%v: want error", args)
		}
		if h.dialed.n != 0 {
			t.Errorf("%v: dialed the daemon", args)
		}
	}
}

func TestStatusTextAndJSON(t *testing.T) {
	h := newHarness()
	util := 0.42
	reset := int64(1_765_000_000_000)
	a := acct("a1", "Work")
	a.FiveHourUtilization = &util
	a.FiveHourResetAt = &reset
	a.FamilyWeekly.Opus = &protocol.PoolFamilyQuota{Utilization: &util, Source: protocol.PoolQuotaSourceHeader}
	h.fake.status = &protocol.PoolStatus{
		Route: "local", Accepting: true, EnabledAccountCount: 1,
		Routing:  protocol.PoolAvailability{Claude: true},
		Config:   protocol.PoolConfig{RoutingMode: protocol.PoolRoutingWeeklyReset},
		Hosts:    []protocol.PoolHubTokenSummary{{HostID: "h1", HostName: "Laptop", MintedAt: reset}},
		Accounts: []protocol.PoolAccountSummary{*a},
		Parent:   &protocol.PoolParentStatus{BaseURL: "http://parent", Mode: protocol.PoolParentProxy},
	}
	if err := h.run(t, "status"); err != nil {
		t.Fatal(err)
	}
	out := h.stdout.String()
	for _, want := range []string{"Routing mode: weekly-reset", "claude=on codex=off", "Laptop", "42%", "OPUS", "Parent: http://parent"} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
	if err := h.run(t, "status", "--json"); err != nil {
		t.Fatal(err)
	}
	var got protocol.PoolStatus
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, h.stdout.String())
	}
	if got.Route != "local" || len(got.Accounts) != 1 {
		t.Fatalf("decoded = %+v", got)
	}
}

func TestAccountAdd(t *testing.T) {
	t.Run("api key with label and priority", func(t *testing.T) {
		h := newHarness()
		if err := h.run(t, "account", "add", "--provider", "claude", "--api-key", "sk-ant-1", "--label", "Laptop", "--priority=-2"); err != nil {
			t.Fatal(err)
		}
		p := h.fake.last().params.(protocol.PoolAccountAddParams)
		if p.Provider != protocol.PoolProviderClaude || p.SourceKind != protocol.PoolAccountSourceAPIKey || p.APIKey != "sk-ant-1" || p.Label != "Laptop" || p.Priority == nil || *p.Priority != -2 {
			t.Fatalf("params = %+v", p)
		}
		if !strings.Contains(h.stdout.String(), "Added Added (new).") {
			t.Fatalf("out = %q", h.stdout.String())
		}
	})
	t.Run("api key from stdin", func(t *testing.T) {
		h := newHarness()
		h.stdin = "  sk-ant-secret\n"
		if err := h.run(t, "account", "add", "--provider", "claude", "--api-key-stdin", "--json"); err != nil {
			t.Fatal(err)
		}
		p := h.fake.last().params.(protocol.PoolAccountAddParams)
		if p.SourceKind != protocol.PoolAccountSourceAPIKey || p.APIKey != "sk-ant-secret" || p.Priority != nil {
			t.Fatalf("params = %+v", p)
		}
		if strings.Contains(h.stdout.String(), "sk-ant-secret") {
			t.Fatal("output leaked the API key")
		}
		var res struct {
			OK      bool                        `json:"ok"`
			Account protocol.PoolAccountSummary `json:"account"`
		}
		if err := json.Unmarshal(h.stdout.Bytes(), &res); err != nil || !res.OK || res.Account.ID != "new" {
			t.Fatalf("json = %q err=%v", h.stdout.String(), err)
		}
	})
	t.Run("claude login prints next step", func(t *testing.T) {
		h := newHarness()
		if err := h.run(t, "account", "add", "--provider", "claude", "--login"); err != nil {
			t.Fatal(err)
		}
		out := h.stdout.String()
		if !strings.Contains(out, "https://claude.example/authorize") || !strings.Contains(out, "nova pool account login-complete --session cs1 --code-stdin") {
			t.Fatalf("out = %q", out)
		}
	})
	t.Run("codex login prints device code", func(t *testing.T) {
		h := newHarness()
		if err := h.run(t, "account", "add", "--provider", "codex", "--login"); err != nil {
			t.Fatal(err)
		}
		out := h.stdout.String()
		if !strings.Contains(out, "ABCD-1234") || !strings.Contains(out, "login-poll --session xs1") {
			t.Fatalf("out = %q", out)
		}
	})
	rejects := [][]string{
		{"account", "add", "--login"},
		{"account", "add", "--provider", "gemini", "--login"},
		{"account", "add", "--provider", "claude", "--import"},
		{"account", "add", "--provider", "claude"},
		{"account", "add", "--provider", "claude", "--api-key", "k", "--login"},
		{"account", "add", "--provider", "codex", "--api-key", "k"},
		{"account", "add", "--provider", "claude", "--login", "--label", "x"},
		{"account", "add", "--provider", "claude", "--api-key", "k", "--priority", "high"},
	}
	for _, args := range rejects {
		h := newHarness()
		if err := h.run(t, args...); err == nil {
			t.Errorf("%v: want error", args)
		}
		for _, m := range h.fake.methods() {
			if m == "account.add" {
				t.Errorf("%v: called account.add", args)
			}
		}
	}
}

func TestLoginComplete(t *testing.T) {
	h := newHarness()
	h.stdin = "code#state\n"
	if err := h.run(t, "account", "login-complete", "--session", "cs1", "--code-stdin"); err != nil {
		t.Fatal(err)
	}
	p := h.fake.last().params.(protocol.PoolClaudeLoginCompleteParams)
	if p.SessionID != "cs1" || p.Pasted != "code#state" {
		t.Fatalf("params = %+v", p)
	}
	if err := h.run(t, "account", "login-complete", "--session", "cs1"); err == nil {
		t.Fatal("missing code: want error")
	}
	if err := h.run(t, "account", "login-complete", "--code", "x"); err == nil {
		t.Fatal("missing session: want error")
	}
}

func TestLoginPollCompletes(t *testing.T) {
	h := newHarness()
	h.fake.pollQueue = []protocol.PoolCodexLoginPollResult{
		{Status: protocol.PoolLoginPending},
		{Status: protocol.PoolLoginComplete, Account: acct("x1", "Codex Pro")},
	}
	if err := h.run(t, "account", "login-poll", "--session", "xs1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.Join(h.fake.methods(), ","), "login.codexPoll"); got != 2 {
		t.Fatalf("polls = %d", got)
	}
	if !strings.Contains(h.stdout.String(), "Added Codex Pro (x1).") {
		t.Fatalf("out = %q", h.stdout.String())
	}
}

func TestLoginPollError(t *testing.T) {
	h := newHarness()
	h.fake.pollQueue = []protocol.PoolCodexLoginPollResult{{Status: protocol.PoolLoginError, Message: "expired"}}
	err := h.run(t, "account", "login-poll", "--session", "xs1")
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("err = %v", err)
	}
	for _, m := range h.fake.methods() {
		if m == "login.codexCancel" {
			t.Fatal("cancelled a session the daemon already failed")
		}
	}
}

func TestLoginPollCancelsOnContextEnd(t *testing.T) {
	h := newHarness()
	ctx, cancel := context.WithCancel(context.Background())
	polls := 0
	h.fake.onPoll = func() {
		polls++
		if polls == 2 {
			cancel()
		}
	}
	err := h.runCtx(ctx, "account", "login-poll", "--session", "xs1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	c := h.fake.last()
	if c.method != "login.codexCancel" || c.params != "xs1" {
		t.Fatalf("last call = %+v", c)
	}
}

func TestAccountCommands(t *testing.T) {
	cases := []struct {
		args   []string
		method string
		params any
		out    string
	}{
		{[]string{"account", "remove", "a1"}, "account.remove", "a1", "Removed a1."},
		{[]string{"account", "rm", "a1"}, "account.remove", "a1", "Removed a1."},
		{[]string{"account", "enable", "a1"}, "account.enable", "a1", "Enabled a1."},
		{[]string{"account", "disable", "a1"}, "account.disable", "a1", "Disabled a1."},
		{[]string{"account", "priority", "a1", "-5"}, "account.setPriority", protocol.PoolAccountSetPriorityParams{AccountID: "a1", Priority: -5}, "Set Work priority to -5."},
		{[]string{"account", "refresh", "a1"}, "account.refreshUsage", "a1", "Refreshed usage for a1."},
		{[]string{"routing", "codex"}, "routing.set", protocol.PoolRoutingSetParams{Provider: protocol.PoolProviderCodex, Enabled: true}, "Enabled codex pool routing."},
		{[]string{"routing", "claude", "--off"}, "routing.set", protocol.PoolRoutingSetParams{Provider: protocol.PoolProviderClaude, Enabled: false}, "Disabled claude pool routing."},
		{[]string{"bypass", "t1"}, "bypass.set", protocol.PoolBypassSetParams{ThreadID: "t1", Bypassed: true}, "Enabled pool bypass for t1."},
		{[]string{"bypass", "t1", "--off"}, "bypass.set", protocol.PoolBypassSetParams{ThreadID: "t1", Bypassed: false}, "Disabled pool bypass for t1."},
		{[]string{"token", "rotate"}, "token.rotate", "local", "Rotated the pool token for Laptop."},
		{[]string{"token", "rotate", "h2"}, "token.rotate", "h2", "Rotated the pool token for Laptop."},
	}
	for _, tc := range cases {
		h := newHarness()
		if err := h.run(t, tc.args...); err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		c := h.fake.last()
		if c.method != tc.method || !equalJSON(c.params, tc.params) {
			t.Errorf("%v: call = %s %+v, want %s %+v", tc.args, c.method, c.params, tc.method, tc.params)
		}
		if !strings.Contains(h.stdout.String(), tc.out) {
			t.Errorf("%v: out = %q, want %q", tc.args, h.stdout.String(), tc.out)
		}
	}
}

func TestReorder(t *testing.T) {
	h := newHarness()
	if err := h.run(t, "account", "reorder", "claude", "b", "a", "--json"); err != nil {
		t.Fatal(err)
	}
	p := h.fake.last().params.(protocol.PoolAccountReorderParams)
	if p.Provider != protocol.PoolProviderClaude || strings.Join(p.AccountIDs, ",") != "b,a" {
		t.Fatalf("params = %+v", p)
	}
	if !strings.Contains(h.stdout.String(), `"accountIds"`) {
		t.Fatalf("out = %q", h.stdout.String())
	}
	if err := h.run(t, "account", "reorder", "openai", "a"); err == nil {
		t.Fatal("bad provider: want error")
	}
}

func TestRemoveMissingAccountFails(t *testing.T) {
	h := newHarness()
	h.fake.removed = false
	if err := h.run(t, "account", "remove", "zz"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v", err)
	}
}

func TestRoutingRejectsOnAndOff(t *testing.T) {
	h := newHarness()
	if err := h.run(t, "routing", "claude", "--on", "--off"); err == nil {
		t.Fatal("want error")
	}
}

func TestConfig(t *testing.T) {
	h := newHarness()
	if err := h.run(t, "config"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.stdout.String(), "routingMode: sequential") {
		t.Fatalf("out = %q", h.stdout.String())
	}
	if err := h.run(t, "config", "set", "routingMode", "weekly-reset"); err != nil {
		t.Fatal(err)
	}
	u := h.fake.last().params.(protocol.PoolConfigUpdate)
	if u.RoutingMode == nil || *u.RoutingMode != protocol.PoolRoutingWeeklyReset {
		t.Fatalf("update = %+v", u)
	}
	if !strings.Contains(h.stdout.String(), "routingMode: weekly-reset") {
		t.Fatalf("out = %q", h.stdout.String())
	}
	if err := h.run(t, "config", "set", "routingMode", "load-balance"); err != nil {
		t.Fatal(err)
	}
	u = h.fake.last().params.(protocol.PoolConfigUpdate)
	if u.RoutingMode == nil || *u.RoutingMode != protocol.PoolRoutingLoadBalance {
		t.Fatalf("update = %+v", u)
	}
}

func TestParseConfigUpdate(t *testing.T) {
	good := map[[2]string]func(protocol.PoolConfigUpdate) bool{
		{"switchThreshold", "0.9"}: func(u protocol.PoolConfigUpdate) bool { return u.SwitchThreshold != nil && *u.SwitchThreshold == 0.9 },
		{"parentMode", "isolate"}: func(u protocol.PoolConfigUpdate) bool {
			return u.ParentMode != nil && *u.ParentMode == protocol.PoolParentIsolate
		},
		{"anthropicUpstreamBaseUrl", "https://a"}: func(u protocol.PoolConfigUpdate) bool {
			return u.AnthropicUpstreamBaseURL != nil && *u.AnthropicUpstreamBaseURL == "https://a"
		},
		{"codexUpstreamBaseUrl", " https://c "}: func(u protocol.PoolConfigUpdate) bool {
			return u.CodexUpstreamBaseURL != nil && *u.CodexUpstreamBaseURL == "https://c"
		},
		{"routingMode", "sequential"}: func(u protocol.PoolConfigUpdate) bool {
			return u.RoutingMode != nil && *u.RoutingMode == protocol.PoolRoutingSequential
		},
	}
	for in, ok := range good {
		u, err := parseConfigUpdate(in[0], in[1])
		if err != nil || !ok(u) {
			t.Errorf("%v: update=%+v err=%v", in, u, err)
		}
	}
	for _, in := range [][2]string{{"switchThreshold", "0"}, {"switchThreshold", "1.5"}, {"switchThreshold", "x"}, {"routingMode", "random"}, {"parentMode", "x"}, {"nope", "1"}} {
		if _, err := parseConfigUpdate(in[0], in[1]); err == nil {
			t.Errorf("%v: want error", in)
		}
	}
}

func TestDaemonErrorPropagates(t *testing.T) {
	h := newHarness()
	h.fake.failMethod = "status"
	if err := h.run(t, "status"); err == nil || err.Error() != "boom" {
		t.Fatalf("err = %v", err)
	}
}

func TestFormatAccountsEmptyAndWindows(t *testing.T) {
	if got := formatAccounts(nil); got != "No accounts configured.\n" {
		t.Fatalf("empty = %q", got)
	}
	u := 0.1
	m := 300
	w := 10080
	a := acct("x", "Codex")
	a.LimitWindows = []protocol.PoolLimitWindow{
		{Slot: protocol.PoolSlotPrimary, WindowMinutes: &m, PoolFamilyQuota: protocol.PoolFamilyQuota{Utilization: &u}},
		{Slot: protocol.PoolSlotSecondary, WindowMinutes: &w},
	}
	a.Status = protocol.PoolStatusError
	a.Error = "token revoked"
	out := formatAccounts([]protocol.PoolAccountSummary{*a})
	for _, want := range []string{"5h=10% -", "7d=- -", "error: token revoked"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestReadSecretRespectsContextCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	h := newHarness()
	err := Run(ctx, "nova", []string{"account", "add", "--provider", "claude", "--api-key-stdin"}, Env{
		Stdin:  pr,
		Stdout: &h.stdout,
		Stderr: &h.stderr,
		Dial: func(context.Context, string, bool) (Client, func(), error) {
			return h.fake, func() {}, nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func equalJSON(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}
