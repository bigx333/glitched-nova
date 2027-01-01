package mobile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// usageHub answers what the hub knows about usage limits.
type usageHub struct {
	*mockMobileBackend
	list  []protocol.ProviderRateLimits
	err   error
	calls int
}

func (h *usageHub) Call(ctx context.Context, method string, params, result any) error {
	if method != protocol.MethodProviderRateLimits {
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	h.calls++
	if h.err != nil {
		return h.err
	}
	return copyJSON(protocol.ProviderRateLimitsResult{Providers: h.list}, result)
}

func usageOf(provider, hostID string, session, weekly float64) protocol.ProviderRateLimits {
	now := usageNow()
	short, long, seen := now.Add(2*time.Hour+13*time.Minute), now.Add(4*24*time.Hour), now.Add(-time.Minute)
	return protocol.ProviderRateLimits{
		ProviderID: provider, HostID: hostID, PlanLabel: "Max 20x", UpdatedAt: &seen,
		Windows: []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: &session, ResetsAt: &short},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly", WindowDurationMins: 10080, UsedPercent: &weekly, ResetsAt: &long},
		},
	}
}

// usageHosts are machines whose accounts usageOnAll reports with those of the hub.
var usageHosts = []protocol.Host{
	{ID: "vm-1", Name: "build-server-in-the-basement-of-the-office"}, {ID: "vm-2", Name: "gpu-node"}, {ID: "vm-3", Name: "laptop"},
}

func usageOnAll() []protocol.ProviderRateLimits {
	list := []protocol.ProviderRateLimits{usageOf("claude", "local", 42, 54), usageOf("codex", "local", 12, 30)}
	for _, h := range usageHosts {
		list = append(list, usageOf("claude", h.ID, 20, 97), usageOf("codex", h.ID, 5, 83))
	}
	return list
}

// usagePhone shows the Agents tab. wait lets time go by.
func usagePhone(t *testing.T, list ...protocol.ProviderRateLimits) (be *usageHub, st *state.AppState, sh *Shell, tt *ui.Tester, wait func(time.Duration)) {
	t.Helper()
	now := time.Now()
	usageNow = func() time.Time { return now }
	t.Cleanup(func() { usageNow = time.Now })
	st = seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	be = &usageHub{mockMobileBackend: st.Backend.(*mockMobileBackend), list: list}
	st.Backend = be
	for i := range st.Threads { // A spinner would redraw all the time.
		st.Threads[i].Status = protocol.ThreadStatusIdle
	}
	st.Hosts = append(st.Hosts, usageHosts...)
	sh = NewShell()
	sh.ActiveTab = TabAgents
	tt = newPhoneTester(t, st, sh)
	return be, st, sh, tt, func(d time.Duration) {
		now = now.Add(d)
		tt.Advance(d)
		tt.Frame()
	}
}

func tapUsage(t *testing.T, tt *ui.Tester) {
	t.Helper()
	r, ok := tt.Find("Usage limits")
	if !ok {
		t.Fatalf("no usage button; texts %q", tt.Texts())
	}
	tapRect(tt, r)
	tt.Advance(time.Second)
	tt.Frame()
}

func wantUsage(t *testing.T, tt *ui.Tester, when string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, w) }) {
			t.Errorf("%s: no %q in %q", when, w, tt.Texts())
		}
	}
}

func TestPhoneShowsUsageOfEachAccount(t *testing.T) {
	be, st, sh, tt, wait := usagePhone(t)
	st.SetRateLimits([]protocol.ProviderRateLimits{usageOf("claude", "local", 42, 54), usageOf("codex", "local", 12, 30)})
	be.list = st.RateLimitsForHost("local")
	st.ReloadRateLimits(usageNow())
	tt.Frame()
	before := be.calls
	wait(5 * time.Minute)
	if be.calls != before {
		t.Errorf("asked the hub %d times while the details don't show", be.calls-before)
	}
	if a, _ := tt.AccessByRole(ui.RoleButton, "Usage limits"); !strings.Contains(a.Description, "Claude Code") || !strings.Contains(a.Description, "Codex") {
		t.Errorf("the button says %q", a.Description)
	}

	tapUsage(t, tt)
	if be.calls != before+1 {
		t.Errorf("asked %d times as the details open", be.calls-before)
	}
	wantUsage(t, tt, "open", "Claude Code usage", "Codex usage", "42%", "54%", "12%", "30%", "Resets in 2 hr 8 min")
	wait(61 * time.Second)
	if be.calls != before+2 {
		t.Errorf("asked %d times after a minute", be.calls-before)
	}
	wantUsage(t, tt, "a minute later", "Resets in 2 hr 7 min")

	// Another hub has other accounts.
	st.HubSwitching = true
	before = be.calls
	st.ResetForHubSwitch()
	tt.Frame()
	if be.calls != before {
		t.Error("asked for usage before the switch was done")
	}
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	tt.Advance(time.Second)
	if _, open := tt.AccessByRole(ui.RoleHeading, "Usage limits"); open {
		t.Error("the details of the last hub still show")
	}
	tapUsage(t, tt)
	wantUsage(t, tt, "between hubs", "Usage limits appear when")
	be.list = []protocol.ProviderRateLimits{usageOf("codex", "local", 77, 8)}
	st.HubSwitching, st.Connection = false, state.ConnConnected
	st.Touch(state.DomainConnection)
	tt.Frame()
	tt.Frame()
	wantUsage(t, tt, "on the other hub", "Codex usage", "77%")
	if slices.Contains(tt.Texts(), "42%") {
		t.Error("the other hub shows the usage of the first")
	}

	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	before = be.calls
	wait(5 * time.Minute)
	if be.calls != before {
		t.Errorf("asked the hub %d times after the details closed", be.calls-before)
	}
	sh.ActiveTab = TabIssues
	sh.Sync()
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Usage limits"); ok {
		t.Error("the usage button is on another tab")
	}
}

func TestPhoneUsageStates(t *testing.T) {
	be, st, _, tt, wait := usagePhone(t)
	be.err = errors.New("the hub is busy")
	tapUsage(t, tt)
	wantUsage(t, tt, "failed", "Couldn't load usage limits")
	be.err = nil
	wait(state.RateLimitRetryInterval + time.Second)
	wantUsage(t, tt, "without an account", "No usage limits yet")

	be.list = usageOnAll()[:1]
	r, ok := tt.Find("Refresh usage limits")
	if !ok {
		t.Fatal("no refresh button")
	}
	tapRect(tt, r)
	tt.Frame()
	wantUsage(t, tt, "refreshed", "Claude Code usage", "42%")
	be.err = errors.New("the hub is busy")
	r, _ = tt.Find("Refresh usage limits")
	tapRect(tt, r)
	tt.Frame()
	wantUsage(t, tt, "refresh failed", "The last refresh failed", "42%")
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	wantUsage(t, tt, "offline", "These numbers may be old", "42%")
}

func TestPhoneUsageFitsNarrowScreens(t *testing.T) {
	for _, width := range []float32{320, 360, 390, 430} {
		_, st, _, tt, _ := usagePhone(t)
		st.ActiveHub.Name = "a-hub-with-a-rather-long-name"
		st.ApplyCLIUpdates(galCLIUpdates(), false)
		st.SetRateLimits(usageOnAll())
		tt.Resize(width, 640)
		tt.Frame()
		tt.Frame()
		btn, _ := tt.Find("Usage limits")
		title, _ := tt.Find("Agents")
		icon, ok := tt.Find("CLI updates icon")
		if !ok || btn.W < HitMin || btn.H < HitMin || btn.X < 0 || btn.X+btn.W > title.X || title.X+title.W > icon.X || title.W < 40 {
			t.Errorf("at %v: button %+v, title %+v, next %+v", width, btn, title, icon)
		}
		tapUsage(t, tt)
		name, _ := tt.Find("Claude Code usage · a-hub-with-a-rather-long-name")
		plan, _ := tt.Find("Max 20x")
		full := ui.ShapeText("Max 20x", style.Of(theme.Small.StyleAttr()), 0).Width
		if name.X < ScreenMargin || name.X+name.W > plan.X || plan.W < full || plan.X+plan.W > width-ScreenMargin {
			t.Errorf("at %v: name %+v, plan %+v", width, name, plan)
		}
	}
	// Codex's accounts have used more of their session and week, but Claude Code's
	// of one model's limit.
	all := []protocol.ProviderRateLimits{usageOf("claude", "local", 20, 5), usageOf("codex", "local", 79, 5), usageOf("claude", "vm-1", 50, 5), usageOf("codex", "vm-1", 81, 1)}
	fable := 98.0
	all[0].Windows = append(all[0].Windows, protocol.RateLimitWindow{ID: "seven_day_fable", Kind: protocol.RateLimitWeekly, Scope: "fable", UsedPercent: &fable, ResetsAt: all[0].Windows[1].ResetsAt})
	refused := slices.Clone(all)
	for _, i := range []int{1, 3} {
		refused[i].Windows = slices.Clone(refused[i].Windows)
		refused[i].Windows[0].Status = protocol.RateLimitStatusRejected
	}
	for _, c := range []struct {
		accounts  []protocol.ProviderRateLimits
		room      float32
		providers []string
		more      int
		fits      bool
	}{
		{all, 44, []string{"claude"}, 1, false},
		{refused, 44, []string{"codex"}, 1, false},
		{all, 64, []string{"claude"}, 1, true},
		{all, 66, []string{"claude", "codex"}, 0, true},
	} {
		shown, more, fits := usageInBar(usage.ByProvider(c.accounts), c.room)
		var providers []string
		for _, accounts := range shown {
			if len(accounts) != 2 {
				t.Errorf("in %v: %d accounts of %s", c.room, len(accounts), accounts[0].ProviderID)
			}
			providers = append(providers, accounts[0].ProviderID)
		}
		if !slices.Equal(providers, c.providers) || more != c.more || fits != c.fits {
			t.Errorf("in %v: %q and %d more (%v), want %q and %d", c.room, providers, more, fits, c.providers, c.more)
		}
	}
}

// A hub that can't say isn't asked again by each reply that says so.
func TestPhoneUsageAcceptsARefusal(t *testing.T) {
	be, st, _, tt, wait := usagePhone(t)
	be.err = protocol.NewRPCError(protocol.ErrCodeUnsupported, "no usage here", false)
	tapUsage(t, tt)
	for range 5 {
		st.Notify() // As after a reply in the app.
		tt.Frame()
	}
	wait(5 * time.Minute)
	if be.calls != 1 {
		t.Errorf("asked %d times", be.calls)
	}
	wantUsage(t, tt, "refused", "Couldn't load usage limits")
	be.err, be.list = errors.New("timed out"), usageOnAll()[:1]
	r, _ := tt.Find("Refresh usage limits")
	tapRect(tt, r)
	tt.Frame()
	be.err = nil
	wait(state.RateLimitRetryInterval + time.Second)
	wantUsage(t, tt, "after a failure that passes", "42%")
}

// pooledUsage has two Claude accounts of the hub's pool, one that has to be
// signed in to again, and the Codex login of the hub's CLI.
func pooledUsage() []protocol.ProviderRateLimits {
	one, two := usageOf("claude", "local", 42, 54), usageOf("claude", "local", 12, 30)
	one.PoolAccountID, one.AccountKey, one.AccountName, one.AccountNumber = "p1", "a", "work@example.com", 1
	two.PoolAccountID, two.AccountKey, two.AccountName, two.AccountNumber = "p2", "b", "home@example.com", 2
	two.Windows, two.UpdatedAt, two.Unavailable = nil, nil, "Anthropic no longer accepts this account's login. Sign in to it again in Settings → Account pool."
	return []protocol.ProviderRateLimits{one, two, usageOf("codex", "local", 12, 30)}
}

// The phone lists the accounts of the hub's pool like the desktop.
func TestPhoneShowsPooledAccounts(t *testing.T) {
	list := pooledUsage()
	_, st, _, tt, _ := usagePhone(t, list...)
	st.ReloadRateLimits(usageNow())
	tt.Frame()
	// One ring icon for both Claude Code accounts, and the unknown one doesn't count.
	a, _ := tt.AccessByRole(ui.RoleButton, "Usage limits")
	if want := "Claude Code · 2 accounts, 1 not known · 5h 58% left · 7d 46% left\nCodex · Prod VPS · 5h 88% left · 7d 70% left"; a.Description != want {
		t.Errorf("the button says %q, want %q", a.Description, want)
	}
	if r, _ := tt.Find("Usage limits"); r.W != 2*usageRingSize+usageRingGap+2*usageBtnPad {
		t.Errorf("the button is %v wide, want two icons", r.W)
	}
	tapUsage(t, tt)
	wantUsage(t, tt, "open", "Account 1 · work@example.com", "42%", "Account 2 · home@example.com", list[1].Unavailable)
}

// The accounts of a provider are together, wherever they are signed in.
func TestPhoneUsageListsAccountsByProvider(t *testing.T) {
	_, st, _, tt, _ := usagePhone(t, usageOf("claude", "local", 1, 1), usageOf("codex", "local", 1, 1), usageOf("claude", "vm-2", 1, 1))
	st.ReloadRateLimits(usageNow())
	tt.Frame()
	tapUsage(t, tt)
	var titles []string
	for _, text := range tt.Texts() {
		if name, _, ok := strings.Cut(text, " usage · "); ok {
			titles = append(titles, name)
		}
	}
	if !slices.Equal(titles, []string{"Claude Code", "Claude Code", "Codex"}) {
		t.Errorf("the list has %q", titles)
	}
}

func TestPhoneUsageAfterFailedRefresh(t *testing.T) {
	be, st, _, tt, wait := usagePhone(t)
	rl := pooledUsage()[0]
	seen := usageNow().Add(-5 * time.Minute)
	rl.UpdatedAt = &seen
	be.list = []protocol.ProviderRateLimits{rl}
	st.ReloadRateLimits(usageNow())
	tt.Frame()
	tapUsage(t, tt)
	wantUsage(t, tt, "before failure", "42%", "54%")

	failed := usageNow()
	be.list[0].Unavailable = "Usage request failed (HTTP 500)."
	be.list[0].UnavailableSince = &failed
	st.ReloadRateLimits(usageNow())
	tt.Frame()
	wantUsage(t, tt, "brief failure", "42%", "54%", "HTTP 500")
	wait(10 * time.Second)
	wantUsage(t, tt, "still unavailable", rl.AccountName, "Last seen 5 min ago", "HTTP 500")
	if tt.HasText("42%") || tt.HasText("54%") {
		t.Errorf("old percentages in sheet %q", tt.Texts())
	}
}
