package shell_test

import (
	"image/color"
	"strings"
	"testing"
	"time"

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
func usageFooter(t *testing.T, nav state.NavPosition, limits ...protocol.ProviderRateLimits) (*state.AppState, *ui.Tester, *theme.Palette, *int) {
	t.Helper()
	return usageFooterSized(t, 800, nil, nav, limits...)
}

func usageFooterSized(t *testing.T, height int, hosts []protocol.Host, nav state.NavPosition, limits ...protocol.ProviderRateLimits) (*state.AppState, *ui.Tester, *theme.Palette, *int) {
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
	frames := new(int)
	tt := ui.NewTester(func(c *ui.Context) {
		*frames++
		shell.RootView(c, st, shell.RouteRenderer{})
		*pal = theme.Current(c)
	}, 1280, height)
	tt.SetDark(true)
	tt.Frame()
	return st, tt, pal, frames
}

// advanceBounded advances the tester's clock by d and fails if that does not
// return within a wall-clock deadline: something repainting continuously
// would make Advance step through d at 60 Hz instead of hanging the package.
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
		t.Fatalf("Advance(%v) still running after 30s: something repaints or redraws continuously", d)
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

// iconHas reports whether the button paints a pixel close to want.
func iconHas(tt *ui.Tester, r ui.Rect, want ui.Color) bool {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	wr, wg, wb := want.R, want.G, want.B
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			px := img.RGBAAt(x, y)
			if near(px, wr, wg, wb) {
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
	before := *frames
	advanceBounded(t, tt, 10*time.Minute)
	if *frames != before {
		t.Fatalf("hidden usage button redrew %d times", *frames-before)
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

func TestSidebarUsageRedrawsWhenWindowResets(t *testing.T) {
	_, tt, _, frames := usageFooter(t, state.NavBottom, usageLimits("claude", 96, 54))
	if label, _ := usageButtonLabel(t, tt); label != "Usage: Claude Code 5h 96%" {
		t.Fatalf("before reset: %q", label)
	}
	// The session window resets: the next scheduled redraw drops it.
	t.Cleanup(shell.SetUsageNowForTest(usageNow.Add(3 * time.Hour)))
	before := *frames
	advanceBounded(t, tt, 61*time.Second)
	if *frames == before {
		t.Fatal("usage button must schedule a redraw")
	}
	if label, _ := usageButtonLabel(t, tt); label != "Usage: Claude Code 7d 54%" {
		t.Fatalf("after reset: %q", label)
	}
	before = *frames
	advanceBounded(t, tt, 60*time.Second)
	if n := *frames - before; n > 5 {
		t.Fatalf("usage button redrew %d times in a minute", n)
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
	tt.Frame()
	st.Sidebar.Open = true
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
