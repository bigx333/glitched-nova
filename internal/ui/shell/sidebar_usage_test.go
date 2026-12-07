package shell_test

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"os"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

var usageNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func usagePct(v float64) *float64 { return &v }

func usageLimits(providerID string, session, weekly float64) protocol.ProviderRateLimits {
	r1 := usageNow.Add(2*time.Hour + 13*time.Minute)
	r2 := usageNow.Add(4 * 24 * time.Hour)
	seen := usageNow.Add(-time.Minute)
	return protocol.ProviderRateLimits{
		ProviderID: providerID, HostID: "local", PlanLabel: "Max", UpdatedAt: &seen,
		Windows: []protocol.RateLimitWindow{
			{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: usagePct(session), ResetsAt: &r1},
			{ID: "seven_day", Kind: protocol.RateLimitWeekly, Label: "Weekly", WindowDurationMins: 10080, UsedPercent: usagePct(weekly), ResetsAt: &r2},
		},
	}
}

// usageFooter renders the shell in dark mode with limits and returns the
// tester, the palette in use and a frame counter.
func usageFooter(t *testing.T, nav state.NavPosition, limits ...protocol.ProviderRateLimits) (*state.AppState, *ui.Tester, *theme.Palette, func() int) {
	t.Helper()
	return usageFooterSized(t, 800, nil, nav, limits...)
}

func usageFooterSized(t *testing.T, height int, hosts []protocol.Host, nav state.NavPosition, limits ...protocol.ProviderRateLimits) (*state.AppState, *ui.Tester, *theme.Palette, func() int) {
	t.Helper()
	t.Cleanup(shell.SetUsageNowForTest(usageNow))
	st := seedTestState()
	st.Sidebar.Open = true
	st.Sidebar.Width = theme.SidebarDefaultWidth
	st.Sidebar.NavPosition = nav
	// No working thread: its spinner repaints at 60 Hz, and Tester.Advance
	// steps through every repaint, so a timer test would cost minutes.
	for i := range st.Threads {
		st.Threads[i].Status = protocol.ThreadStatusIdle
	}
	st.Hosts = hosts
	st.SetRateLimits(limits)
	pal := new(theme.Palette)
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
		*pal = theme.Current()
	}, 1280, float32(height))
	tt.SetDark(true)
	settleFrame(tt)
	frames := func() int { return tt.Stats().Frames }
	return st, tt, pal, frames
}

// settleFrame builds a frame and lets the color fades it started finish
// (controls fade their fills when the appearance or their state changes, as
// the tester's switch to dark does), so a frame count taken next measures
// only timer wakeups.
func settleFrame(tt *ui.Tester) {
	tt.Frame()
	tt.Advance(theme.MotionSlow)
}

// advanceBounded advances the tester's clock by d and fails if that does not
// return within a wall-clock deadline: something repainting continuously
// would make Advance step through d at 60 Hz instead of hanging the package.
// On a timeout it reports at once, then waits for Advance to finish so it
// never runs into the test's cleanup.
func advanceBounded(t *testing.T, tt *ui.Tester, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tt.Advance(d)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		msg := fmt.Sprintf("%s: Advance(%v) still running after 30s: something repaints or redraws continuously", t.Name(), d)
		fmt.Fprintln(os.Stderr, msg)
		<-done
		t.Fatal(msg)
	}
}

// usageButton finds the footer usage button and returns its tooltip.
func usageButton(tt *ui.Tester) (ui.AccessInfo, bool) {
	return tt.AccessByRole(ui.RoleButton, "Usage limits")
}

func usageButtonLabel(t *testing.T, tt *ui.Tester) (string, ui.Rect) {
	t.Helper()
	a, ok := usageButton(tt)
	if !ok {
		t.Fatal("usage button missing")
	}
	r, _ := tt.Find("Usage limits")
	return a.Description, r
}

// iconHas reports whether the button paints a pixel tinted with want
// (accounting for antialiased alpha blending over the button's background).
func iconHas(tt *ui.Tester, r ui.Rect, want s.Color) bool {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	x0, y0 := int(r.X*scale), int(r.Y*scale)
	x1, y1 := int((r.X+r.W)*scale), int((r.Y+r.H)*scale)
	bg := img.RGBAAt(x0, y0)
	dr := float64(want.R) - float64(bg.R)
	dg := float64(want.G) - float64(bg.G)
	db := float64(want.B) - float64(bg.B)
	denom := dr*dr + dg*dg + db*db
	if denom < 1 {
		return false
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			px := img.RGBAAt(x, y)
			pr := float64(px.R) - float64(bg.R)
			pg := float64(px.G) - float64(bg.G)
			pb := float64(px.B) - float64(bg.B)
			t := (pr*dr + pg*dg + pb*db) / denom
			if t < 0.35 || t > 1.15 {
				continue
			}
			er := uint8(max(0, min(255, int(float64(bg.R)+t*dr+0.5))))
			eg := uint8(max(0, min(255, int(float64(bg.G)+t*dg+0.5))))
			eb := uint8(max(0, min(255, int(float64(bg.B)+t*db+0.5))))
			if near(px, er, eg, eb) {
				return true
			}
		}
	}
	return false
}

func near(px color.RGBA, r, g, b uint8) bool {
	d := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	return d(px.R, r) < 24 && d(px.G, g) < 24 && d(px.B, b) < 24
}

func TestSidebarUsageHiddenWithoutLimits(t *testing.T) {
	// Codex reports no windows yet: still nothing to show.
	_, tt, _, frames := usageFooter(t, state.NavBottom, protocol.ProviderRateLimits{ProviderID: "codex", HostID: "local"})
	if a, ok := usageButton(tt); ok {
		t.Fatalf("usage button must be hidden without limits; got %+v", a)
	}
	before := frames()
	advanceBounded(t, tt, 10*time.Minute)
	if frames() != before {
		t.Fatalf("hidden usage button redrew %d times", frames()-before)
	}
}

func TestSidebarUsageNormalSitsAfterDrive(t *testing.T) {
	_, tt, pal, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	label, r := usageButtonLabel(t, tt)
	if label != "Usage: Claude Code 7d 54%" {
		t.Fatalf("tooltip %q", label)
	}
	drive, ok := tt.Find("Drive")
	if !ok {
		t.Fatal("Drive button missing")
	}
	settings, _ := tt.Find("Settings (⌘,)")
	if !(r.X > drive.X && r.X < drive.X+drive.W+8 && r.X+r.W <= settings.X) {
		t.Fatalf("usage button %+v must sit right after Drive %+v and before Settings %+v", r, drive, settings)
	}
	if iconHas(tt, r, pal.Amber) || iconHas(tt, r, pal.Red) {
		t.Fatal("normal usage must not be coloured")
	}
}

func TestSidebarUsageWarningAndReachedColours(t *testing.T) {
	_, tt, pal, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 20, 30), usageLimits("codex", 82, 10))
	label, r := usageButtonLabel(t, tt)
	if label != "Usage: Codex 5h 82%" || !iconHas(tt, r, pal.Amber) || iconHas(tt, r, pal.Red) {
		t.Fatalf("warning: label %q amber=%v red=%v", label, iconHas(tt, r, pal.Amber), iconHas(tt, r, pal.Red))
	}

	reached := usageLimits("claude", 100, 30)
	reached.Windows[0].Status = protocol.RateLimitStatusRejected
	_, tt, pal, _ = usageFooter(t, state.NavBottom, reached, usageLimits("codex", 82, 10))
	label, r = usageButtonLabel(t, tt)
	if label != "Usage: Claude Code 5h limit reached" || !iconHas(tt, r, pal.Red) {
		t.Fatalf("reached: label %q red=%v", label, iconHas(tt, r, pal.Red))
	}
}

func TestSidebarUsagePopoverListsProviders(t *testing.T) {
	st, tt, _, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54), usageLimits("codex", 12, 3))
	_, r := usageButtonLabel(t, tt)
	if a, _ := usageButton(tt); a.Expanded || a.Name == a.Description {
		t.Fatalf("closed button: %+v", a)
	}
	if err := tt.Click("Usage limits"); err != nil {
		t.Fatal(err)
	}
	if a, _ := usageButton(tt); !a.Expanded {
		t.Fatalf("open button must report Expanded: %+v", a)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Refresh usage limits"); !ok {
		t.Fatal("Refresh button label")
	}
	for _, want := range []string{"Claude Code usage", "Codex usage", "Max", "Session (5h)", "Weekly", "42%", "54%", "12%", "Updated 1 min ago", "Usage settings", "Refresh"} {
		if !tt.HasText(want) {
			t.Fatalf("popover missing %q; texts=%q", want, tt.Texts())
		}
	}
	resets := false
	for _, txt := range tt.Texts() {
		resets = resets || strings.HasPrefix(txt, "Resets in 2 hr 13 min · ")
	}
	if !resets {
		t.Fatalf("expected 'Resets in 2 hr 13 min · <clock>'; texts=%q", tt.Texts())
	}
	claude, _ := tt.Find("Claude Code usage")
	if claude.Y >= r.Y {
		t.Fatalf("popover must open above the footer: header y=%.0f button y=%.0f", claude.Y, r.Y)
	}
	if err := tt.Click("Usage settings"); err != nil {
		t.Fatal(err)
	}
	if rt := st.ActiveRoute(); rt.Kind != state.RouteSettings || rt.Section != "usage" {
		t.Fatalf("Usage settings opened %+v", rt)
	}
	if tt.HasText("Claude Code usage") {
		t.Fatal("popover closes on navigation")
	}
	assertReactiveClean(t, tt)
}

func TestSidebarUsageTopNavSitsBeforeSettings(t *testing.T) {
	_, tt, _, _ := usageFooter(t, state.NavTop, usageLimits("claude", 42, 54))
	if !tt.HasText("Local Workspace") {
		t.Fatalf("expected top-nav footer; texts=%q", tt.Texts())
	}
	_, r := usageButtonLabel(t, tt)
	settings, _ := tt.Find("Settings (⌘,)")
	if r.Y != settings.Y || r.X+r.W > settings.X {
		t.Fatalf("usage button %+v must sit before Settings %+v", r, settings)
	}
}

// The closed icon rebuilds only when what it shows can change on its own: at
// a window reset (or a rejection's expiry), not on a countdown or poll tick.
func TestSidebarUsageClosedIconWakesOnlyAtReset(t *testing.T) {
	soon := usageLimits("claude", 96, 54)
	resetAt := usageNow.Add(30 * time.Second)
	soon.Windows[0].ResetsAt = &resetAt
	_, tt, _, frames := usageFooter(t, state.NavBottom, soon)
	if label, _ := usageButtonLabel(t, tt); label != "Usage: Claude Code 5h 96%" {
		t.Fatalf("before reset: %q", label)
	}
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(31 * time.Second)))
	before := frames()
	advanceBounded(t, tt, 31*time.Second)
	if n := frames() - before; n != 1 {
		t.Fatalf("want one rebuild at the reset 30s out, got %d", n)
	}
	if label, _ := usageButtonLabel(t, tt); label != "Usage: Claude Code 7d 54%" {
		t.Fatalf("after reset: %q", label)
	}
	// The next reset is days away: nothing to wake for.
	before = frames()
	advanceBounded(t, tt, 10*time.Minute)
	if n := frames() - before; n != 0 {
		t.Fatalf("closed icon rebuilt %d times with no reset due", n)
	}
}

// The open popover shows countdowns, so it keeps the minute cadence.
func TestSidebarUsagePopoverRedrawsEachMinute(t *testing.T) {
	_, tt, _, frames := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	if err := tt.Click("Usage limits"); err != nil {
		t.Fatal(err)
	}
	settleFrame(tt)
	before := frames()
	advanceBounded(t, tt, 61*time.Second)
	if n := frames() - before; n == 0 || n > 5 {
		t.Fatalf("open popover rebuilt %d times in a minute, want 1-5", n)
	}
}

func TestSidebarUsagePopoverDoesNotReopen(t *testing.T) {
	st, tt, _, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	open := func() {
		t.Helper()
		if err := tt.Click("Usage limits"); err != nil {
			t.Fatal(err)
		}
		if !tt.HasText("Claude Code usage") {
			t.Fatal("popover did not open")
		}
	}
	open()
	st.Sidebar.Open = false
	st.Touch(state.DomainSidebar)
	tt.Frame()
	st.Sidebar.Open = true
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if tt.HasText("Claude Code usage") {
		t.Fatal("popover reopened after toggling the sidebar")
	}
	open()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	st.Navigate(state.Route{Kind: state.RouteThreads})
	tt.Frame()
	if tt.HasText("Claude Code usage") {
		t.Fatal("popover reopened after a trip to Settings")
	}
}

func TestSidebarUsagePopoverFitsShortWindow(t *testing.T) {
	claude := usageLimits("claude", 42, 54)
	r3 := usageNow.Add(3 * 24 * time.Hour)
	claude.Windows = append(claude.Windows, protocol.RateLimitWindow{ID: "seven_day_opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus", WindowDurationMins: 10080, UsedPercent: usagePct(20), ResetsAt: &r3})
	remote := usageLimits("claude", 5, 6)
	remote.HostID = "vps-1"
	remoteCodex := usageLimits("codex", 7, 8)
	remoteCodex.HostID = "vps-1"
	hosts := []protocol.Host{{ID: "vps-1", Name: "VPS", Kind: protocol.HostKindMachine}}
	st, tt, _, _ := usageFooterSized(t, 600, hosts, state.NavBottom, claude, usageLimits("codex", 12, 3), remote, remoteCodex)
	_, btn := usageButtonLabel(t, tt)
	if err := tt.Click("Usage limits"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{"Claude Code usage", "Codex usage"} {
		if !tt.HasText(want) {
			t.Fatalf("popover missing %q; texts=%q", want, tt.Texts())
		}
	}
	top, _ := tt.Find("Claude Code usage")
	settings, ok := tt.Find("Usage settings")
	if !ok || top.Y < 0 || settings.Y < top.Y || settings.Y+settings.H > btn.Y {
		t.Fatalf("popover must fit above the button %+v: first header %+v, Usage settings %+v", btn, top, settings)
	}
	if err := tt.Click("Usage settings"); err != nil {
		t.Fatal(err)
	}
	if rt := st.ActiveRoute(); rt.Kind != state.RouteSettings || rt.Section != "usage" {
		t.Fatalf("Usage settings unreachable at 600px: route %+v", rt)
	}
}

func TestSidebarUsageDoesNotShiftFooterIcons(t *testing.T) {
	labels := []string{"Threads", "Issues", "Pull requests", "Automations", "Drive", "Settings (⌘,)"}
	rects := func(tt *ui.Tester) []ui.Rect {
		out := make([]ui.Rect, len(labels))
		for i, l := range labels {
			r, ok := tt.Find(l)
			if !ok {
				t.Fatalf("%q missing", l)
			}
			out[i] = r
		}
		return out
	}
	_, hidden, _, _ := usageFooter(t, state.NavBottom)
	_, shown, _, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	if _, ok := usageButton(shown); !ok {
		t.Fatal("usage button missing")
	}
	a, b := rects(hidden), rects(shown)
	for i := range labels {
		if a[i] != b[i] {
			t.Fatalf("%q moved when the usage button appeared: %+v -> %+v", labels[i], a[i], b[i])
		}
	}
}

// usageBackend answers provider.rateLimits, failing while fail is set.
type usageBackend struct {
	state.BaseBackend
	fail   bool
	limits []protocol.ProviderRateLimits
	calls  int
}

func (b *usageBackend) Call(_ context.Context, method string, _ any, result any) error {
	if method != protocol.MethodProviderRateLimits {
		return state.ErrBackendUnavailable
	}
	b.calls++
	if b.fail {
		return errors.New("provider.rateLimits: boom")
	}
	result.(*protocol.ProviderRateLimitsResult).Providers = b.limits
	return nil
}

// When hydration's load failed, the hidden icon retries after the back-off
// and appears; once a load succeeded, the hidden icon does nothing.
func TestSidebarUsageRetriesFailedLoad(t *testing.T) {
	st, tt, _, frames := usageFooter(t, state.NavBottom)
	b := &usageBackend{fail: true}
	st.Backend = b
	st.ReloadRateLimits(usageNow) // hydration's load fails
	tt.Frame()
	if _, ok := usageButton(tt); ok || b.calls != 1 {
		t.Fatalf("failed load: button shown=%v calls=%d", ok, b.calls)
	}
	b.fail = false
	b.limits = []protocol.ProviderRateLimits{usageLimits("claude", 42, 54)}
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(state.RateLimitRetryInterval + time.Second)))
	advanceBounded(t, tt, state.RateLimitRetryInterval+time.Second)
	if _, ok := usageButton(tt); !ok || b.calls != 2 {
		t.Fatalf("hidden icon must retry after the back-off and appear: calls=%d", b.calls)
	}

	// A successful but empty load: nothing to retry, nothing to wake for.
	st, tt, _, frames = usageFooter(t, state.NavBottom)
	b = &usageBackend{}
	st.Backend = b
	st.ReloadRateLimits(usageNow)
	settleFrame(tt)
	calls, before := b.calls, frames()
	advanceBounded(t, tt, 10*time.Minute)
	if b.calls != calls || frames() != before {
		t.Fatalf("after an empty load the hidden icon polled %d and rebuilt %d times", b.calls-calls, frames()-before)
	}
}

// While disconnected, a failed load is not retried by the sidebar (polls are
// refused anyway): no rebuilds, no calls. The reconnect's hydration loads.
func TestSidebarUsageNoRetryWhileDisconnected(t *testing.T) {
	st, tt, _, frames := usageFooter(t, state.NavBottom)
	b := &usageBackend{fail: true}
	st.Backend = b
	st.ReloadRateLimits(usageNow)
	st.Connection = state.ConnDisconnected
	st.Touch(state.DomainConnection)
	settleFrame(tt)
	calls, before := b.calls, frames()
	advanceBounded(t, tt, 10*time.Minute)
	if b.calls != calls || frames() != before {
		t.Fatalf("disconnected: %d calls and %d rebuilds in 10 min, want 0 and 0", b.calls-calls, frames()-before)
	}

	b.fail = false
	b.limits = []protocol.ProviderRateLimits{usageLimits("claude", 42, 54)}
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	st.ReloadRateLimits(usageNow) // the reconnect's hydration
	tt.Frame()
	if _, ok := usageButton(tt); !ok {
		t.Fatal("the reconnect's load must show the icon")
	}
}
