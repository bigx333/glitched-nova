package shell_test

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"math"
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
	"glitched-nova/internal/ui/usage"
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
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, float32(height))
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	settleFrame(tt)
	pal := new(theme.Palette)
	*pal = theme.DarkPalette(s.Color{})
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

const (
	claudeIcon = "Claude Code usage limits"
	codexIcon  = "Codex usage limits"
)

func usageIcon(tt *ui.Tester, label string) (ui.AccessInfo, ui.Rect, bool) {
	a, ok := tt.AccessByRole(ui.RoleButton, label)
	if !ok {
		return a, ui.Rect{}, false
	}
	r, _ := tt.Find(label)
	return a, r, true
}

func mustUsageIcon(t *testing.T, tt *ui.Tester, label string) (string, ui.Rect) {
	t.Helper()
	a, r, ok := usageIcon(tt, label)
	if !ok {
		t.Fatalf("%q ring button missing", label)
	}
	return a.Description, r
}

func remoteLimits(providerID string, session, weekly float64) protocol.ProviderRateLimits {
	rl := usageLimits(providerID, session, weekly)
	rl.HostID = "vps-1"
	return rl
}

var usageHosts = []protocol.Host{{ID: "vps-1", Name: "VPS", Kind: protocol.HostKindMachine}}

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
	if a, _, ok := usageIcon(tt, codexIcon); ok {
		t.Fatalf("usage icon must be hidden without limits; got %+v", a)
	}
	before := frames()
	advanceBounded(t, tt, 10*time.Minute)
	if frames() != before {
		t.Fatalf("hidden usage icons redrew %d times", frames()-before)
	}
}

func TestSidebarUsageRingPerProvider(t *testing.T) {
	_, tt, pal, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54), usageLimits("codex", 82, 10))
	claudeTip, claude := mustUsageIcon(t, tt, claudeIcon)
	codexTip, codex := mustUsageIcon(t, tt, codexIcon)
	if claudeTip != "Claude Code · 5h 58% left · 7d 46% left" || codexTip != "Codex · 5h 18% left · 7d 90% left" {
		t.Fatalf("tooltips %q, %q", claudeTip, codexTip)
	}
	if claude.W != 28 || claude.H != 28 || claude.Y != codex.Y || claude.X+claude.W > codex.X {
		t.Fatalf("Claude %+v and Codex %+v must be 28×28 side by side, local accounts sorted by provider", claude, codex)
	}
	green, amber, red := pal.Tone(theme.ToneSuccess).Solid, pal.Tone(theme.ToneWarning).Solid, pal.Tone(theme.ToneDanger).Solid
	if !iconHas(tt, claude, green) || iconHas(tt, claude, amber) || iconHas(tt, claude, red) {
		t.Fatalf("Claude at 42%%/54%% must be green only")
	}
	if !iconHas(tt, codex, amber) || iconHas(tt, codex, red) {
		t.Fatalf("Codex at 82%% must show amber, not red")
	}

	reached := usageLimits("claude", 100, 30)
	reached.Windows[0].Status = protocol.RateLimitStatusRejected
	_, tt, pal, _ = usageFooter(t, state.NavBottom, reached, usageLimits("codex", 82, 10))
	claudeTip, claude = mustUsageIcon(t, tt, claudeIcon)
	_, codex = mustUsageIcon(t, tt, codexIcon)
	if claudeTip != "Claude Code · 5h limit reached · 7d 70% left" || !iconHas(tt, claude, pal.Tone(theme.ToneDanger).Solid) {
		t.Fatalf("reached: tooltip %q red=%v", claudeTip, iconHas(tt, claude, pal.Tone(theme.ToneDanger).Solid))
	}
	if !iconHas(tt, codex, pal.Tone(theme.ToneWarning).Solid) || iconHas(tt, codex, pal.Tone(theme.ToneDanger).Solid) {
		t.Fatal("Codex stays amber beside a red Claude")
	}
	assertReactiveClean(t, tt)
}

func TestSidebarUsageFableRingWithoutSessionLimit(t *testing.T) {
	claude := usageLimits("claude", 0, 54)
	r := usageNow.Add(3 * 24 * time.Hour)
	claude.Windows = []protocol.RateLimitWindow{
		claude.Windows[1],
		{ID: "seven_day_fable", Kind: protocol.RateLimitWeekly, Label: "Weekly (Fable)", Scope: "Fable", WindowDurationMins: 10080, UsedPercent: usagePct(73), ResetsAt: &r},
	}
	_, tt, pal, _ := usageFooter(t, state.NavBottom, claude)
	tip, btn := mustUsageIcon(t, tt, claudeIcon)
	if tip != "Claude Code · 7d 46% left · Fable 27% left" {
		t.Fatalf("tooltip %q", tip)
	}
	// Both arcs start at 12 o'clock; sample each 45° clockwise along it.
	l := usage.ComputeRingLayout(btn.W, 2)
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	arcPixel := func(radius float32) color.RGBA {
		d := radius * float32(math.Sqrt2/2)
		return img.RGBAAt(int((btn.X+btn.W/2+d)*scale), int((btn.Y+btn.H/2-d)*scale))
	}
	green := pal.Tone(theme.ToneSuccess).Solid
	if px := arcPixel(l.Radii[0]); !near(px, green.R, green.G, green.B) {
		t.Fatalf("7d ring %v, want green %v", px, green)
	}
	if px := arcPixel(l.Radii[1]); !near(px, pal.Complete.R, pal.Complete.G, pal.Complete.B) {
		t.Fatalf("Fable ring %v, want violet %v", px, pal.Complete)
	}
	if iconHas(tt, btn, pal.Tone(theme.ToneWarning).Solid) || iconHas(tt, btn, pal.Tone(theme.ToneDanger).Solid) {
		t.Fatal("Claude at 54%/73% must show no amber or red")
	}
	assertReactiveClean(t, tt)
}

func TestSidebarUsageRingsFollowTheme(t *testing.T) {
	_, tt, pal, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	_, r := mustUsageIcon(t, tt, claudeIcon)
	if !iconHas(tt, r, pal.Tone(theme.ToneSuccess).Solid) || !iconHas(tt, r, pal.Text) {
		t.Fatal("rings and mark must paint in the dark palette")
	}
	tt.SetDark(false)
	settleFrame(tt)
	light := theme.LightPalette(s.Color{})
	if !iconHas(tt, r, light.Tone(theme.ToneSuccess).Solid) || !iconHas(tt, r, light.Text) {
		t.Fatal("rings and mark must repaint in the light palette")
	}
	assertReactiveClean(t, tt)
}

func TestSidebarUsagePopoverPerProvider(t *testing.T) {
	st, tt, _, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54), usageLimits("codex", 12, 3))
	_, r := mustUsageIcon(t, tt, claudeIcon)
	if a, _, _ := usageIcon(tt, claudeIcon); a.Expanded {
		t.Fatalf("closed button: %+v", a)
	}
	if err := tt.Click(claudeIcon); err != nil {
		t.Fatal(err)
	}
	if a, _, _ := usageIcon(tt, claudeIcon); !a.Expanded {
		t.Fatalf("open button must report Expanded: %+v", a)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Refresh usage limits"); !ok {
		t.Fatal("Refresh button label")
	}
	if !tt.HasExactText("Claude Code usage") {
		t.Fatalf("Claude's popover header missing; texts=%q", tt.Texts())
	}
	for _, want := range []string{"Max", "Session (5h)", "Weekly", "42%", "54%", "Updated 1 min ago", "Usage settings", "Refresh"} {
		if !tt.HasText(want) {
			t.Fatalf("popover missing %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasExactText("Codex usage") {
		t.Fatal("Claude's popover must not list Codex")
	}
	resets := false
	for _, txt := range tt.Texts() {
		resets = resets || strings.HasPrefix(txt, "Resets in 2 hr 13 min · ")
	}
	if !resets {
		t.Fatalf("expected 'Resets in 2 hr 13 min · <clock>'; texts=%q", tt.Texts())
	}
	header, _ := tt.Find("Claude Code usage")
	if header.Y >= r.Y {
		t.Fatalf("popover must open above the icon: header y=%.0f icon y=%.0f", header.Y, r.Y)
	}

	if err := tt.Click(codexIcon); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasExactText("Codex usage") || !tt.HasText("12%") || tt.HasExactText("Claude Code usage") {
		t.Fatalf("Codex's popover must replace Claude's; texts=%q", tt.Texts())
	}
	if a, _, _ := usageIcon(tt, claudeIcon); a.Expanded {
		t.Fatal("Claude's button must collapse when Codex opens")
	}
	if err := tt.Click(codexIcon); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasExactText("Codex usage") {
		t.Fatal("clicking the open icon closes its popover")
	}

	if err := tt.Click(claudeIcon); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Usage settings"); err != nil {
		t.Fatal(err)
	}
	if rt := st.ActiveRoute(); rt.Kind != state.RouteSettings || rt.Section != "usage" {
		t.Fatalf("Usage settings opened %+v", rt)
	}
	if tt.HasExactText("Claude Code usage") {
		t.Fatal("popover closes on navigation")
	}
	assertReactiveClean(t, tt)
}

func TestSidebarUsagePopoverClosesWhenAccountGoes(t *testing.T) {
	st, tt, _, _ := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54), usageLimits("codex", 12, 3))
	if err := tt.Click(codexIcon); err != nil {
		t.Fatal(err)
	}
	delete(st.RateLimits, state.RateLimitKey("local", "codex"))
	st.Touch(state.DomainData)
	tt.Frame()
	if _, _, ok := usageIcon(tt, codexIcon); ok || tt.HasExactText("Codex usage") {
		t.Fatal("Codex's icon and popover must go with its limits")
	}
	if _, _, ok := usageIcon(tt, claudeIcon); !ok {
		t.Fatal("Claude's icon stays")
	}
}

func TestSidebarUsageTopNavSitsBeforeSettings(t *testing.T) {
	_, tt, _, _ := usageFooterSized(t, 800, usageHosts, state.NavTop, usageLimits("claude", 42, 54), usageLimits("codex", 12, 3), remoteLimits("claude", 5, 6), remoteLimits("codex", 7, 8))
	if !tt.HasText("Local Workspace") {
		t.Fatalf("expected top-nav footer; texts=%q", tt.Texts())
	}
	settings, _ := tt.Find("Settings (⌘,)")
	prevRight := float32(0)
	for _, label := range []string{claudeIcon, codexIcon, "Claude Code · VPS usage limits", "Codex · VPS usage limits"} {
		_, r := mustUsageIcon(t, tt, label)
		if r.Y+r.H/2 != settings.Y+settings.H/2 || r.X+r.W > settings.X || r.X < prevRight {
			t.Fatalf("%q %+v must sit in order on the footer row before Settings %+v", label, r, settings)
		}
		prevRight = r.X + r.W
	}
	if settings.X+settings.W > theme.SidebarDefaultWidth {
		t.Fatalf("Settings clips past %dpx: %+v", int(theme.SidebarDefaultWidth), settings)
	}
}

func TestSidebarUsageTopNavManyAccountsMoveToStripWithoutClippingSettings(t *testing.T) {
	hosts := []protocol.Host{
		{ID: "vps-1", Name: "VPS 1", Kind: protocol.HostKindMachine},
		{ID: "vps-2", Name: "VPS 2", Kind: protocol.HostKindMachine},
		{ID: "vps-3", Name: "VPS 3", Kind: protocol.HostKindMachine},
	}
	var all []protocol.ProviderRateLimits
	all = append(all, usageLimits("claude", 42, 54), usageLimits("codex", 12, 3))
	for _, h := range hosts {
		for _, pid := range []string{"claude", "codex"} {
			rl := usageLimits(pid, 15, 25)
			rl.HostID = h.ID
			all = append(all, rl)
		}
	}
	wantLabels := []string{
		claudeIcon, codexIcon,
		"Claude Code · VPS 1 usage limits", "Codex · VPS 1 usage limits",
		"Claude Code · VPS 2 usage limits", "Codex · VPS 2 usage limits",
		"Claude Code · VPS 3 usage limits", "Codex · VPS 3 usage limits",
	}
	for _, width := range []float32{theme.SidebarDefaultWidth, theme.SidebarMinWidth} {
		st, tt, _, _ := usageFooterSized(t, 800, hosts, state.NavTop, all...)
		st.Sidebar.Width = width
		st.Touch(state.DomainSidebar)
		settleFrame(tt)
		settings, ok := tt.Find("Settings (⌘,)")
		if !ok {
			t.Fatal("Settings button missing")
		}
		if settings.X+settings.W > width {
			t.Fatalf("width %v: Settings clips past sidebar: %+v", width, settings)
		}
		for _, label := range wantLabels {
			_, r := mustUsageIcon(t, tt, label)
			if r.Y+r.H > settings.Y || r.X < 0 || r.X+r.W > width {
				t.Fatalf("width %v: %q %+v must sit inside the strip above Settings %+v", width, label, r, settings)
			}
		}
		assertReactiveClean(t, tt)
	}
}

func TestSidebarUsageClosedIconWakesOnlyAtReset(t *testing.T) {
	soon := usageLimits("claude", 96, 54)
	resetAt := usageNow.Add(30 * time.Second)
	soon.Windows[0].ResetsAt = &resetAt
	_, tt, _, frames := usageFooter(t, state.NavBottom, soon)
	if tip, _ := mustUsageIcon(t, tt, claudeIcon); tip != "Claude Code · 5h 4% left · 7d 46% left" {
		t.Fatalf("before reset: %q", tip)
	}
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(31 * time.Second)))
	before := frames()
	advanceBounded(t, tt, 31*time.Second)
	if n := frames() - before; n != 1 {
		t.Fatalf("want one rebuild at the reset 30s out, got %d", n)
	}
	if tip, _ := mustUsageIcon(t, tt, claudeIcon); tip != "Claude Code · 5h — · 7d 46% left" {
		t.Fatalf("after reset: %q", tip)
	}
	// The next reset is days away: nothing to wake for.
	before = frames()
	advanceBounded(t, tt, 10*time.Minute)
	if n := frames() - before; n != 0 {
		t.Fatalf("closed icon rebuilt %d times with no reset due", n)
	}
}

func TestSidebarUsageFailedRefreshExpiresWithoutAnotherPoll(t *testing.T) {
	rl := usageLimits("claude", 37, 71)
	seen := usageNow.Add(-5 * time.Minute)
	rl.UpdatedAt = &seen
	rl.Unavailable = "Usage request failed (HTTP 500)."
	rl.UnavailableSince = &usageNow
	reset := usageNow.Add(4 * time.Second)
	rl.Windows[0].ResetsAt = &reset
	st, tt, _, _ := usageFooter(t, state.NavBottom, rl)
	check := func(want string) {
		t.Helper()
		if tip, _ := mustUsageIcon(t, tt, claudeIcon); tip != want {
			t.Fatalf("tooltip %q, want %q", tip, want)
		}
	}
	check("Claude Code · 5h 63% left · 7d 29% left")
	t.Cleanup(shell.SetUsageNowForTest(reset))
	advanceBounded(t, tt, 4*time.Second)
	check("Claude Code · 5h — · 7d 29% left")
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(10 * time.Second)))
	advanceBounded(t, tt, 6*time.Second)
	check("Claude Code · 5h — · 7d —")

	st.UpsertRateLimits(usageLimits("claude", 1, 72))
	settleFrame(tt)
	check("Claude Code · 5h 99% left · 7d 28% left")
}

// The open popover shows countdowns, so it keeps the minute cadence.
func TestSidebarUsagePopoverRedrawsEachMinute(t *testing.T) {
	_, tt, _, frames := usageFooter(t, state.NavBottom, usageLimits("claude", 42, 54))
	if err := tt.Click(claudeIcon); err != nil {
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
		if err := tt.Click(claudeIcon); err != nil {
			t.Fatal(err)
		}
		if !tt.HasExactText("Claude Code usage") {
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
	if tt.HasExactText("Claude Code usage") {
		t.Fatal("popover reopened after toggling the sidebar")
	}
	open()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	st.Navigate(state.Route{Kind: state.RouteThreads})
	tt.Frame()
	if tt.HasExactText("Claude Code usage") {
		t.Fatal("popover reopened after a trip to Settings")
	}
}

func TestSidebarUsagePopoverFitsShortWindow(t *testing.T) {
	claude := usageLimits("claude", 42, 54)
	r3 := usageNow.Add(3 * 24 * time.Hour)
	claude.Windows = append(claude.Windows,
		protocol.RateLimitWindow{ID: "seven_day_opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus", WindowDurationMins: 10080, UsedPercent: usagePct(20), ResetsAt: &r3},
		protocol.RateLimitWindow{ID: "seven_day_sonnet", Kind: protocol.RateLimitWeekly, Label: "Weekly (Sonnet)", Scope: "Sonnet", WindowDurationMins: 10080, UsedPercent: usagePct(30), ResetsAt: &r3},
		protocol.RateLimitWindow{ID: "monthly", Kind: protocol.RateLimitMonthly, Label: "Monthly extra usage", WindowDurationMins: 43200, UsedPercent: usagePct(10), ResetsAt: &r3},
	)
	st, tt, _, _ := usageFooterSized(t, 600, usageHosts, state.NavBottom, claude, usageLimits("codex", 12, 3), remoteLimits("claude", 5, 6), remoteLimits("codex", 7, 8))
	_, btn := mustUsageIcon(t, tt, claudeIcon)
	if err := tt.Click(claudeIcon); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	top, _ := tt.Find("Claude Code usage")
	settings, ok := tt.Find("Usage settings")
	if !ok || top.Y < 0 || settings.Y < top.Y || settings.Y+settings.H > btn.Y {
		t.Fatalf("popover must fit above the icon %+v: header %+v, Usage settings %+v", btn, top, settings)
	}
	if err := tt.Click("Usage settings"); err != nil {
		t.Fatal(err)
	}
	if rt := st.ActiveRoute(); rt.Kind != state.RouteSettings || rt.Section != "usage" {
		t.Fatalf("Usage settings unreachable at 600px: route %+v", rt)
	}
}

func TestSidebarUsageStripDoesNotShiftFooterIcons(t *testing.T) {
	labels := []string{"Threads", "Issues", "Pull requests", "Automations", "Drive", "Settings (⌘,)"}
	all := []protocol.ProviderRateLimits{usageLimits("claude", 42, 54), usageLimits("codex", 12, 3), remoteLimits("claude", 5, 6), remoteLimits("codex", 7, 8)}
	icons := []string{claudeIcon, codexIcon, "Claude Code · VPS usage limits", "Codex · VPS usage limits"}
	for _, width := range []float32{theme.SidebarDefaultWidth, theme.SidebarMinWidth} {
		var base []ui.Rect
		for n := 0; n <= len(all); n++ {
			st, tt, _, _ := usageFooterSized(t, 800, usageHosts, state.NavBottom, all[:n]...)
			st.Sidebar.Width = width
			st.Touch(state.DomainSidebar)
			settleFrame(tt)
			rects := make([]ui.Rect, len(labels))
			for i, l := range labels {
				r, ok := tt.Find(l)
				if !ok {
					t.Fatalf("%q missing", l)
				}
				rects[i] = r
			}
			if right := rects[len(rects)-1].X + rects[len(rects)-1].W; right > width {
				t.Fatalf("width %v, %d accounts: Settings clips at %.1f", width, n, right)
			}
			if n == 0 {
				base = rects
				continue
			}
			for i := range labels {
				if rects[i] != base[i] {
					t.Fatalf("width %v: %q moved with %d accounts: %+v -> %+v", width, labels[i], n, base[i], rects[i])
				}
			}
			for _, label := range icons[:n] {
				_, r := mustUsageIcon(t, tt, label)
				if r.Y+r.H > rects[0].Y || r.X < 0 || r.X+r.W > width {
					t.Fatalf("width %v: %q %+v must sit in the sidebar above the footer %+v", width, label, r, rects[0])
				}
			}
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
	if _, _, ok := usageIcon(tt, claudeIcon); ok || b.calls != 1 {
		t.Fatalf("failed load: button shown=%v calls=%d", ok, b.calls)
	}
	b.fail = false
	b.limits = []protocol.ProviderRateLimits{usageLimits("claude", 42, 54)}
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(state.RateLimitRetryInterval + time.Second)))
	advanceBounded(t, tt, state.RateLimitRetryInterval+time.Second)
	if _, _, ok := usageIcon(tt, claudeIcon); !ok || b.calls != 2 {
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
	if _, _, ok := usageIcon(tt, claudeIcon); !ok {
		t.Fatal("the reconnect's load must show the icon")
	}
}

func TestSidebarUsageOneIconPerAccount(t *testing.T) {
	const remoteIcon = "Codex · VPS usage limits"
	local, remote := usageLimits("codex", 10, 5), remoteLimits("codex", 77, 17)
	older := usageNow.Add(-time.Hour)
	local.UpdatedAt = &older

	// The sandbox runs on the hub's account.
	local.AccountKey, remote.AccountKey = "a", "a"
	st, tt, _, _ := usageFooterSized(t, 800, usageHosts, state.NavBottom, local, remote)
	if tip, _ := mustUsageIcon(t, tt, codexIcon); tip != "Codex · 5h 23% left · 7d 83% left" {
		t.Errorf("tooltip %q, want the most recent usage", tip)
	}
	if _, _, ok := usageIcon(tt, remoteIcon); ok {
		t.Error("the same account has a second icon")
	}

	// It switches to another account.
	remote.AccountKey = "b"
	st.UpsertRateLimits(remote)
	settleFrame(tt)
	if tip, _ := mustUsageIcon(t, tt, codexIcon); tip != "Codex · 5h 90% left · 7d 95% left" {
		t.Errorf("tooltip %q, want the hub's account", tip)
	}
	mustUsageIcon(t, tt, remoteIcon)
}

// The hub can run on another machine than the app. Its account is then named
// after the hub, and a sandbox using that account still adds no icon.
func TestSidebarUsageOnRemoteHubNamesTheHub(t *testing.T) {
	const hubIcon = "Codex · prod-hub usage limits"
	hub, sandbox := usageLimits("codex", 10, 5), remoteLimits("codex", 77, 17)
	hub.AccountKey, sandbox.AccountKey = "a", "a"
	older := usageNow.Add(-time.Hour)
	hub.UpdatedAt = &older
	hosts := append([]protocol.Host{{ID: "local", Name: "ip-10-0-0-1", Kind: protocol.HostKindLocal, IsLocal: true}}, usageHosts...)
	st, tt, _, _ := usageFooterSized(t, 800, hosts, state.NavBottom, hub, sandbox)
	st.ActiveHub = state.HubProfileView{ID: "hub-1", Name: "prod-hub", Kind: "remote"}
	st.Touch(state.DomainData)

	// Live updates of the hub's own usage must land on the same entry.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaProviderRateLimits, RateLimits: &hub}})
	settleFrame(tt)
	if tip, _ := mustUsageIcon(t, tt, hubIcon); tip != "Codex · prod-hub · 5h 23% left · 7d 83% left" {
		t.Errorf("tooltip %q, want the hub's name and the latest usage", tip)
	}
	for _, label := range []string{codexIcon, "Codex · VPS usage limits"} {
		if _, _, ok := usageIcon(tt, label); ok {
			t.Errorf("extra icon %q", label)
		}
	}

	sandbox.AccountKey = "b"
	st.UpsertRateLimits(sandbox)
	settleFrame(tt)
	mustUsageIcon(t, tt, hubIcon)
	mustUsageIcon(t, tt, "Codex · VPS usage limits")
}

// A pooled Claude login keeps its icon when its usage can't be read, and the
// details say why. Two accounts of a provider are told apart.
func TestSidebarUsageShowsEveryPooledAccount(t *testing.T) {
	pooled := func(id, name string, number int) protocol.ProviderRateLimits {
		rl := usageLimits("claude", 42, 7)
		rl.PoolAccountID, rl.AccountKey, rl.AccountName, rl.AccountNumber = id, id, name, number
		return rl
	}
	one, two := pooled("p1", "work@example.com", 1), pooled("p2", "home@example.com", 2)
	one.Windows, one.UpdatedAt, one.Unavailable = nil, nil, "Anthropic refused to show this account's usage (HTTP 403). Sign in to it again in Settings → Account pool."
	st, tt, pal, _ := usageFooter(t, state.NavBottom, one)
	const first, second = "Claude Code · work@example.com usage limits", "Claude Code · home@example.com usage limits"
	tip, r := mustUsageIcon(t, tt, first)
	if tip != "Claude Code · work@example.com · usage not known" {
		t.Errorf("tooltip %q", tip)
	}
	if badge := (ui.Rect{X: r.X + r.W - 10, Y: r.Y + r.H - 10, W: 8, H: 8}); iconHas(tt, badge, pal.Text) {
		t.Error("the only account has a number")
	}
	if err := tt.Click(first); err != nil {
		t.Fatal(err)
	}
	settleFrame(tt)
	for _, want := range []string{"Claude Code usage", "work@example.com", one.Unavailable} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	st.UpsertRateLimits(two)
	settleFrame(tt)
	mustUsageIcon(t, tt, second)
	if !tt.HasText("Account 1 · work@example.com") {
		t.Errorf("the open details don't say which account: %q", tt.Texts())
	}
}
