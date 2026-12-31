package shell_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type glitchedShellMockBackend struct {
	state.BaseBackend
	mu            sync.Mutex
	threadUpdates []protocol.ThreadUpdateParams
	prefsSaved    []protocol.AppPreferences
	cliCalls      []protocol.ProviderUpdateCLIParams
	cliHandler    func(p protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error)
}

func (m *glitchedShellMockBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.threadUpdates = append(m.threadUpdates, p)
	th := protocol.Thread{ID: p.ID}
	if p.Disposition != nil {
		th.Disposition = *p.Disposition
	}
	if p.SnoozedUntil != nil {
		u := *p.SnoozedUntil
		th.SnoozedUntil = &u
	}
	if p.ClearSnooze {
		th.SnoozedUntil = nil
	}
	return th, nil
}

func (m *glitchedShellMockBackend) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prefsSaved = append(m.prefsSaved, prefs)
	return prefs, nil
}

func (m *glitchedShellMockBackend) UpdateProviderCLI(_ context.Context, p protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
	m.mu.Lock()
	m.cliCalls = append(m.cliCalls, p)
	h := m.cliHandler
	m.mu.Unlock()
	if h != nil {
		return h(p)
	}
	return &protocol.ProviderUpdateCLIResult{
		Status: protocol.CLIUpdateStatus{
			HostID:    p.HostID,
			Provider:  p.Provider,
			Installed: "1.2.0",
			Latest:    "1.2.0",
			Available: false,
		},
	}, nil
}

func TestSidebarActivityModeBucketingAndCaptainsUntouched(t *testing.T) {
	mb := &glitchedShellMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova"},
	}

	var tt *ui.Tester
	tt = ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	now := time.Unix(1_000_000, 0)
	past := now.Add(-15 * time.Minute)
	future45m := now.Add(45 * time.Minute)

	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
	}
	st.Threads = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
		{ID: "th-open", ProjectID: "proj-1", ProviderID: "claude", Title: "Review auth tokens", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "th-woke", ProjectID: "proj-1", ProviderID: "codex", Title: "Woke from nap", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &past, UpdatedAt: now},
		{ID: "th-work", ProjectID: "proj-1", ProviderID: "claude", Title: "Build wind shader", Status: protocol.ThreadStatusWorking, UpdatedAt: now},
		{ID: "th-wait", ProjectID: "proj-1", ProviderID: "gemini", Title: "Approve deploy", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: now},
		{ID: "th-snooze", ProjectID: "proj-1", ProviderID: "claude", Title: "Later refactor", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &future45m, UpdatedAt: now},
		{ID: "th-settled", ProjectID: "proj-1", ProviderID: "codex", Title: "Shipped patch", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSettled, Settled: true, UpdatedAt: now},
		{ID: "th-archived", ProjectID: "proj-1", Title: "Archived ghost", Archived: true, UpdatedAt: now},
	}
	st.Touch(state.DomainThreads)
	tt.Frame()

	// Switch to Activity mode via sidebar display options popover menu.
	if err := tt.Click("Sidebar display options"); err != nil {
		t.Fatalf("click Sidebar display options failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Activity"); err != nil {
		t.Fatalf("choose Activity mode failed: %v", err)
	}
	if st.Sidebar.Mode != state.SidebarModeActivity {
		t.Fatalf("Sidebar.Mode = %q, want %q", st.Sidebar.Mode, state.SidebarModeActivity)
	}
	if st.Preferences.SidebarLayout != string(state.SidebarModeActivity) {
		t.Fatalf("Preferences.SidebarLayout = %q, want %q", st.Preferences.SidebarLayout, state.SidebarModeActivity)
	}

	// Captains section must remain separate and visible at the top.
	if !tt.HasText("Captains") || !tt.HasText("Release Captain") {
		t.Fatalf("expected Captains section untouched in Activity mode; texts=%q", tt.Texts())
	}

	// Inbox shows open idle threads + expired snooze threads.
	if !tt.HasText("Inbox") || !tt.HasText("Review auth tokens") || !tt.HasText("Woke from nap") {
		t.Fatalf("expected Inbox with open and expired-snooze threads; texts=%q", tt.Texts())
	}

	// Working is expanded by default and shows running + waiting/approval threads.
	if !tt.HasText("Working") || !tt.HasText("Build wind shader") || !tt.HasText("Approve deploy") {
		t.Fatalf("expected Working section expanded by default; texts=%q", tt.Texts())
	}

	// Archived threads never appear.
	if tt.HasText("Archived ghost") {
		t.Fatal("archived thread must not appear in Activity mode")
	}

	// Snoozed and Settled headers appear, but are COLLAPSED by default.
	if !tt.HasText("Snoozed") || !tt.HasText("Settled") {
		t.Fatalf("expected Snoozed and Settled headers visible; texts=%q", tt.Texts())
	}
	if tt.HasText("Later refactor") {
		t.Fatal("expected Snoozed section collapsed by default")
	}
	if tt.HasText("Shipped patch") {
		t.Fatal("expected Settled section collapsed by default")
	}

	// Expand Snoozed -> reveals snoozed thread + remaining duration label ("45m", deterministic 24h a day).
	if err := tt.Click("Snoozed"); err != nil {
		t.Fatalf("click Snoozed header failed: %v", err)
	}
	if !tt.HasText("Later refactor") || !tt.HasText("45m") {
		t.Fatalf("expected snoozed thread and '45m' label after expanding Snoozed; texts=%q", tt.Texts())
	}

	// Expand Settled -> reveals settled thread.
	if err := tt.Click("Settled"); err != nil {
		t.Fatalf("click Settled header failed: %v", err)
	}
	if !tt.HasText("Shipped patch") {
		t.Fatalf("expected settled thread after expanding Settled; texts=%q", tt.Texts())
	}

	// Collapse Working -> hides working threads cleanly.
	if err := tt.Click("Working"); err != nil {
		t.Fatalf("click Working header failed: %v", err)
	}
	if tt.HasText("Build wind shader") {
		t.Fatal("expected Working threads hidden after collapsing Working")
	}
}

func TestSidebarActivityInboxZeroEmptyMessage(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Sidebar.Mode = state.SidebarModeActivity
	// The geometry below assumes the pages sit in the bottom bar.
	st.Sidebar.NavPosition = state.NavBottom
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Ops Captain", Status: protocol.ThreadStatusIdle},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-done", Title: "Already done", Disposition: protocol.DispositionSettled, Settled: true},
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	if !tt.HasText("Captains") || !tt.HasText("Ops Captain") {
		t.Fatalf("expected Captains untouched even at inbox zero; texts=%q", tt.Texts())
	}
	if !tt.HasText("Inbox") || !tt.HasText("Inbox zero. Nothing needs you.") {
		t.Fatalf("expected exact empty inbox text 'Inbox zero. Nothing needs you.'; texts=%q", tt.Texts())
	}
	if !tt.HasText("Settled") {
		t.Fatalf("expected Settled section header when settled thread exists; texts=%q", tt.Texts())
	}

	// Settled sits below Inbox, and the sidebar keeps its Settings button.
	inboxRect, ok := tt.Find("Inbox")
	if !ok {
		t.Fatal("could not find Inbox header rect")
	}
	settledRect, ok := tt.Find("Settled")
	if !ok {
		t.Fatal("could not find Settled header rect")
	}
	if _, ok := tt.Find("Settings (⌘,)"); !ok {
		t.Fatal("could not find footer Settings button rect")
	}
	if settledRect.Y <= inboxRect.Y {
		t.Fatalf("expected Settled below Inbox; inbox=%+v settled=%+v", inboxRect, settledRect)
	}

	// Expanding many settled threads must keep Inbox visible above Settled.
	for i := 1; i <= 15; i++ {
		st.Threads = append(st.Threads, protocol.Thread{
			ID:          fmt.Sprintf("th-done-%d", i),
			Title:       fmt.Sprintf("Settled item %d", i),
			Disposition: protocol.DispositionSettled,
			Settled:     true,
		})
	}
	tt.Frame()
	if err := tt.Click("Settled"); err != nil {
		t.Fatalf("click Settled header failed: %v", err)
	}
	expandedSettledRect, ok := tt.Find("Settled")
	if !ok {
		t.Fatal("could not find Settled header after expanding")
	}
	inboxAfterRect, ok := tt.Find("Inbox")
	if !ok {
		t.Fatal("expected Inbox still visible after expanding 16 settled threads")
	}
	if expandedSettledRect.Y <= inboxAfterRect.Y {
		t.Fatalf("expected Inbox to stay above expanded Settled; inbox=%+v settled=%+v", inboxAfterRect, expandedSettledRect)
	}
}

func TestSidebarActivitySnoozeSettleUndoGagsAndReduceMotion(t *testing.T) {
	mb := &glitchedShellMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Sidebar.Mode = state.SidebarModeActivity
	st.Threads = []protocol.Thread{
		{ID: "th-1", ProviderID: "claude", Title: "Triage alert", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()},
	}

	var clock *ui.Context
	tt := ui.NewTester(func() {
		clock = ui.Current()
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	// 1. Hover over the Inbox row -> quick actions appear; open Snooze popover and verify the three local wake times.
	rowRect, ok := tt.Find("Triage alert")
	if !ok {
		t.Fatalf("could not find 'Triage alert' row; texts=%q", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: rowRect.X + rowRect.W/2, Y: rowRect.Y + rowRect.H/2})
	if err := tt.Click("Snooze"); err != nil {
		t.Fatalf("click hover Snooze quick action failed: %v", err)
	}
	now := clock.Now()
	tomorrow := now.AddDate(0, 0, 1)
	monday := now.AddDate(0, 0, 7-(int(now.Weekday())+6)%7)
	for _, want := range []string{"Later today", now.Add(3 * time.Hour).Format("Mon 2 Jan  ·  15:04"), "Tomorrow", tomorrow.Format("Mon 2 Jan") + "  ·  09:00", "Next week", monday.Format("Mon 2 Jan") + "  ·  09:00"} {
		if !tt.HasText(want) {
			t.Fatalf("expected Snooze popover text %q; texts=%q", want, tt.Texts())
		}
	}

	// Choose "Later today" -> persists snooze, plays 900ms snooze gag holding row in Inbox with a confirmation..
	if err := tt.Click("Later today"); err != nil {
		t.Fatalf("click 'Later today' failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionSnoozed || th.SnoozedUntil == nil {
		t.Fatalf("expected th-1 snoozed optimistically, got %+v", th)
	}
	if len(mb.threadUpdates) != 1 || mb.threadUpdates[0].Disposition == nil || *mb.threadUpdates[0].Disposition != protocol.DispositionSnoozed {
		t.Fatalf("expected UpdateThread with DispositionSnoozed, got %+v", mb.threadUpdates)
	}
	// While gag holds (900ms), thread remains visible in Inbox with a confirmation.
	if !tt.HasText("Triage alert") || !tt.HasText("Snooze set") {
		t.Fatalf("expected snooze gag hold with confirmation; texts=%q", tt.Texts())
	}

	// Advance past 900ms hold -> thread moves into collapsed Snoozed bucket and Inbox shows Inbox zero.
	tt.Advance(950 * time.Millisecond)
	if !tt.HasText("Inbox zero. Nothing needs you.") || !tt.HasText("Snoozed") {
		t.Fatalf("expected thread moved out of Inbox after snooze gag hold; texts=%q", tt.Texts())
	}
	if _, foundBtn := tt.AccessByRole(ui.RoleButton, "Triage alert"); foundBtn {
		t.Fatal("expected snoozed thread row hidden inside collapsed Snoozed section after hold")
	}

	// 2. Expand Snoozed and right-click -> "Back to inbox" -> triggers Undo gag ("Back in inbox").
	if err := tt.Click("Snoozed"); err != nil {
		t.Fatalf("click Snoozed header failed: %v", err)
	}
	if err := tt.RightClick("Triage alert"); err != nil {
		t.Fatalf("right-click snoozed thread failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Back to inbox"); err != nil {
		t.Fatalf("choose Back to inbox failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionOpen || th.SnoozedUntil != nil {
		t.Fatalf("expected th-1 back to open with nil SnoozedUntil, got %+v", th)
	}
	if len(mb.threadUpdates) != 2 || !mb.threadUpdates[1].ClearSnooze || *mb.threadUpdates[1].Disposition != protocol.DispositionOpen {
		t.Fatalf("expected UpdateThread with DispositionOpen + ClearSnooze, got %+v", mb.threadUpdates[1])
	}
	tt.Advance(250 * time.Millisecond) // past 200ms foldIn delay
	if !tt.HasText("Triage alert") || !tt.HasText("Back in inbox") {
		t.Fatalf("expected Undo gag 'Back in inbox' in Inbox; texts=%q", tt.Texts())
	}
	tt.Advance(1200 * time.Millisecond) // finish undo gag

	// 3. Right-click -> "Mark settled" -> pushes "Settled. Provisionally." toast + plays 650ms settle gag ("Marked settled").
	if err := tt.RightClick("Triage alert"); err != nil {
		t.Fatalf("right-click inbox thread for settle failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Mark settled"); err != nil {
		t.Fatalf("choose Mark settled failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionSettled || !th.Settled {
		t.Fatalf("expected th-1 settled optimistically, got %+v", th)
	}
	foundSettledToast := false
	for _, toast := range st.Toasts {
		if toast.Title == "Settled. Provisionally." {
			foundSettledToast = true
			break
		}
	}
	if !foundSettledToast {
		t.Fatalf("expected 'Settled. Provisionally.' toast, got %+v", st.Toasts)
	}
	if !tt.HasText("Marked settled") {
		t.Fatalf("expected inline 'Marked settled' settle gag during hold; texts=%q", tt.Texts())
	}
	tt.Advance(700 * time.Millisecond)
	if !tt.HasText("Inbox zero. Nothing needs you.") || !tt.HasText("Settled") {
		t.Fatalf("expected thread moved to Settled after 650ms settle gag hold; texts=%q", tt.Texts())
	}

	// 4. ReduceMotion skips gag holds immediately.
	tt.MoveTo(ui.Point{X: 900, Y: 400})
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	st.Threads = append(st.Threads, protocol.Thread{
		ID: "th-rm", ProviderID: "codex", Title: "No motion thread", Status: protocol.ThreadStatusIdle,
	})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if err := tt.RightClick("No motion thread"); err != nil {
		t.Fatalf("right-click th-rm failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Mark settled"); err != nil {
		t.Fatalf("settle th-rm failed: %v", err)
	}
	// With ReduceMotion, no hold or "Marked settled" gag should render; row immediately leaves Inbox.
	if tt.HasText("Marked settled") {
		t.Fatalf("expected zero 'Marked settled' gag under ReduceMotion; texts=%q", tt.Texts())
	}
	if _, foundBtn := tt.AccessByRole(ui.RoleButton, "No motion thread"); foundBtn {
		t.Fatalf("expected immediate settle with zero gag hold under ReduceMotion; texts=%q", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestWindBackgroundToggleReseedWakeAndHeadlessSafety(t *testing.T) {
	st := seedTestState()
	st.Preferences.WindBackground = false

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)
	assertValidShellImage(t, tt.Image())

	// Enable WindBackground in Light mode, interact with pointer hover/click, Reseed, Wake, switch routes.
	st.Preferences.WindBackground = true
	st.Touch(state.DomainTheme)
	tt.Frame()
	tt.MoveTo(ui.Point{X: 640, Y: 400})
	tt.MoveTo(ui.Point{X: 700, Y: 440})
	tt.ClickAt(ui.Point{X: 700, Y: 440})
	st.ReseedWind()
	st.WakeWind()
	tt.Frame()
	assertValidShellImage(t, tt.Image())

	// Toggle Dark mode and ReduceMotion with WindBackground enabled across route changes.
	tt.SetDark(true)
	st.Navigate(state.Route{Kind: state.RouteThreads})
	tt.Frame()
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.MoveTo(ui.Point{X: 600, Y: 360})
	tt.Frame()
	assertValidShellImage(t, tt.Image())

	// Disable WindBackground cleanly.
	st.Preferences.WindBackground = false
	st.Touch(state.DomainTheme)
	tt.Frame()
	assertValidShellImage(t, tt.Image())
}

func TestCLIUpdateIndicatorHoverPopoverBusyWhenIdleCopyAndDismiss(t *testing.T) {
	mb := &glitchedShellMockBackend{}
	mb.cliHandler = func(p protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
		if p.Provider == "claude" && !p.WhenIdle {
			return &protocol.ProviderUpdateCLIResult{
				Busy:  true,
				Error: "Claude currently has an active turn",
			}, nil
		}
		return &protocol.ProviderUpdateCLIResult{
			Status: protocol.CLIUpdateStatus{
				HostID:    p.HostID,
				Provider:  p.Provider,
				Installed: "1.2.0",
				Latest:    "1.2.0",
				Available: false,
			},
			Output: "updated cleanly",
		}, nil
	}

	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.ApplyCLIUpdates([]protocol.CLIUpdateStatus{
		{
			HostID:    "local",
			HostName:  "",
			Provider:  "claude",
			Installed: "1.0.0",
			Latest:    "1.2.0",
			Available: true,
		},
		{
			HostID:    "vps-1",
			HostName:  "prod-vps",
			Provider:  "codex",
			Installed: "0.9.0",
			Latest:    "0.10.0",
			Available: true,
		},
		{
			HostID:    "local",
			HostName:  "This machine",
			Provider:  "gemini",
			Installed: "0.1.0",
			Latest:    "0.2.0",
			Available: true,
			Manual:    "Upgrade with Homebrew",
			Command:   []string{"brew", "upgrade", "gemini-cli"},
		},
	}, true)

	// 1. Background arrival must NOT open a blocking modal; only the quiet top-bar icon appears.
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected ApplyCLIUpdates(..., true) NOT to auto-open ShowCLIUpdatePopup")
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatal("expected HasUndismissedCLIUpdates()=true")
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	if tt.HasText("Update all") || tt.HasText("3 outdated CLIs across your connected servers") || tt.HasText("Dismiss") {
		t.Fatalf("expected no popup open before clicking indicator; texts=%q", tt.Texts())
	}

	// 2. Top bar shows the quiet update icon; hovering reveals multi-line tooltip with versions + server names.
	iconRect, ok := tt.Find("CLI updates available")
	if !ok {
		t.Fatalf("expected quiet top-bar update icon with label 'CLI updates available'")
	}
	tt.MoveTo(ui.Point{X: iconRect.X + iconRect.W/2, Y: iconRect.Y + iconRect.H/2})
	tt.Advance(700 * time.Millisecond)
	for _, want := range []string{
		"CLI updates available",
		"Anthropic · v1.0.0 → v1.2.0 · This machine",
		"OpenAI · v0.9.0 → v0.10.0 · prod-vps",
		"Google · v0.1.0 → v0.2.0 · This machine",
		"Click to update",
	} {
		if !tt.HasText(want) {
			t.Fatalf("hover tooltip missing expected text %q; texts=%q", want, tt.Texts())
		}
	}

	// 3. Clicking the icon opens the anchored popover with per-server rows and actions.
	if err := tt.Click("CLI updates available"); err != nil {
		t.Fatalf("click CLI updates indicator failed: %v", err)
	}
	if !st.ShowCLIUpdatePopup {
		t.Fatal("expected ShowCLIUpdatePopup=true after clicking update icon")
	}
	for _, want := range []string{
		"CLI updates available",
		"3 outdated CLIs across your connected servers",
		"Anthropic",
		"OpenAI",
		"Google",
		"This machine",
		"prod-vps",
		"v1.0.0 → v1.2.0",
		"v0.9.0 → v0.10.0",
		"v0.1.0 → v0.2.0",
		"Upgrade with Homebrew",
		"brew upgrade gemini-cli",
		"Copy command",
		"Update all",
	} {
		if !tt.HasText(want) {
			t.Fatalf("CLI update popover missing expected text %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Dismiss") {
		t.Fatalf("CLI update popover should not render Dismiss; texts=%q", tt.Texts())
	}

	// Pressing Escape closes the popover WITHOUT dismissing the top-bar icon.
	tt.Key(0, ui.KeyEscape)
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected Escape to close anchored popover")
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatal("expected Escape NOT to dismiss undismissed CLI updates")
	}
	if _, ok := tt.Find("CLI updates available"); !ok {
		t.Fatal("expected top-bar update icon to remain visible after Escape")
	}

	// Re-open the anchored popover.
	if err := tt.Click("CLI updates available"); err != nil {
		t.Fatalf("re-click CLI updates indicator failed: %v", err)
	}

	// 4. Copy command copies to clipboard and pushes "Command copied" toast.
	if err := tt.Click("Copy command"); err != nil {
		t.Fatalf("click Copy command failed: %v", err)
	}
	if got := tt.Clipboard(); got != "brew upgrade gemini-cli" {
		t.Fatalf("clipboard = %q, want %q", got, "brew upgrade gemini-cli")
	}
	foundCopyToast := false
	for _, toast := range st.Toasts {
		if toast.Title == "Command copied" {
			foundCopyToast = true
			break
		}
	}
	if !foundCopyToast {
		t.Fatalf("expected 'Command copied' toast, got %+v", st.Toasts)
	}

	// 5. Clicking first "Update" (claude) returns Busy: true -> sets CLIUpdateNeedsIdle + shows "Turn running" + "Update when idle".
	if err := tt.Click("Update"); err != nil {
		t.Fatalf("click Update failed: %v", err)
	}
	if !st.CLIUpdateNeedsIdle["local|claude"] {
		t.Fatal("expected CLIUpdateNeedsIdle[local|claude]=true after Busy response")
	}
	if !tt.HasText("Turn running") || !tt.HasText("Update when idle") {
		t.Fatalf("expected 'Turn running' notice and 'Update when idle' button; texts=%q", tt.Texts())
	}
	if !tt.HasText("Claude currently has an active turn") {
		t.Fatalf("expected inline error text after Busy response; texts=%q", tt.Texts())
	}

	// 6. Clicking "Update when idle" calls UpdateProviderCLI with WhenIdle: true and updates status!
	if err := tt.Click("Update when idle"); err != nil {
		t.Fatalf("click Update when idle failed: %v", err)
	}
	if len(mb.cliCalls) < 2 || !mb.cliCalls[1].WhenIdle || mb.cliCalls[1].Provider != "claude" {
		t.Fatalf("expected second UpdateProviderCLI call with WhenIdle=true for claude, got %+v", mb.cliCalls)
	}
	if st.CLIUpdateNeedsIdle["local|claude"] || st.CLIUpdateBusy["local|claude"] || st.CLIUpdateError["local|claude"] != "" {
		t.Fatalf("expected busy/needsIdle/error cleared after success; busy=%v idle=%v err=%q",
			st.CLIUpdateBusy["local|claude"], st.CLIUpdateNeedsIdle["local|claude"], st.CLIUpdateError["local|claude"])
	}
	if got := len(st.OutdatedCLIUpdates()); got != 2 {
		t.Fatalf("expected 2 remaining outdated CLIs after claude updated, got %d", got)
	}
	foundUpdatedToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && strings.Contains(toast.Body, "Anthropic") {
			foundUpdatedToast = true
			break
		}
	}
	if !foundUpdatedToast {
		t.Fatalf("expected success toast for Anthropic update, got %+v", st.Toasts)
	}

	// 7. Dismiss button is removed; pressing Escape closes the popover while keeping the top-bar icon.
	st.Toasts = nil
	st.Touch(state.DomainToasts)
	tt.Frame()
	if _, ok := tt.Find("Dismiss"); ok {
		t.Fatalf("expected no Dismiss button in CLI update popover; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected Escape to close anchored popover")
	}
	if _, ok := tt.Find("CLI updates available"); !ok {
		t.Fatal("expected top-bar update icon to remain visible after Escape")
	}
}

func TestToastStackEnterExitAnimationAndReduceMotion(t *testing.T) {
	st := seedTestState()
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	// Push toast -> enters cleanly and animates across frames without panic.
	id := st.PushToast(state.ToastSuccess, "Saved changes", "All settings persisted")
	tt.Frame()
	if !tt.HasText("Saved changes") {
		t.Fatalf("expected toast visible after push; texts=%q", tt.Texts())
	}
	tt.Advance(100 * time.Millisecond)
	tt.Advance(150 * time.Millisecond)
	assertValidShellImage(t, tt.Image())

	// Dismiss -> exit transition runs cleanly and completes.
	st.DismissToast(id)
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	tt.Advance(120 * time.Millisecond)
	if tt.HasText("Saved changes") {
		t.Fatalf("expected dismissed toast gone after exit duration; texts=%q", tt.Texts())
	}

	// ReduceMotion skips transitions immediately.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	id2 := st.PushToast(state.ToastInfo, "Instant notice", "Reduced motion")
	tt.Frame()
	if !tt.HasText("Instant notice") {
		t.Fatalf("expected instant toast under ReduceMotion; texts=%q", tt.Texts())
	}
	st.DismissToast(id2)
	tt.Frame()
	if tt.HasText("Instant notice") {
		t.Fatalf("expected immediate removal under ReduceMotion; texts=%q", tt.Texts())
	}
}

func TestSidebarSettingsAndDisplayOptions(t *testing.T) {
	st := seedTestState()
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	// 1. Both appearances keep the Settings (⌘,) button in the sidebar.
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
		if _, found := tt.AccessByRole(ui.RoleButton, "Settings (⌘,)"); !found {
			t.Fatalf("sidebar (dark=%v) must keep Settings (⌘,) button", dark)
		}
	}

	// 2. Sidebar display options expose the layout options.
	if err := tt.Click("Sidebar display options"); err != nil {
		t.Fatalf("click Sidebar display options failed: %v", err)
	}
	for _, want := range []string{"Activity", "Hybrid", "Split Threads / Captains", "Pages at top"} {
		if !tt.HasText(want) {
			t.Fatalf("sidebar display options menu missing %q; texts=%q", want, tt.Texts())
		}
	}
	tt.Key(0, ui.KeyEscape)

	// 3. Settings button opens SettingsSidebar and Light/Dark/System lives under Appearance.
	if err := tt.Click("Settings (⌘,)"); err != nil {
		t.Fatalf("click Settings button failed: %v", err)
	}
	if !st.ActiveRoute().IsSettings() {
		t.Fatalf("expected Settings route after clicking Settings button, got %+v", st.ActiveRoute())
	}
	st.Sidebar.SettingsSearch = "dark"
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("Light / Dark / System mode") || !tt.HasText("Appearance") {
		t.Fatalf("expected Light / Dark / System mode searchable under Appearance; texts=%q", tt.Texts())
	}
}

func TestAppTopBarLiveThemeSwitch(t *testing.T) {
	st := seedTestState()
	st.Navigate(state.Route{Kind: state.RouteIssues})
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)
	t.Cleanup(tt.Close)

	// Measure max text luminance inside the top-bar "Issues" heading rect.
	titlePeakLum := func() float64 {
		t.Helper()
		im := tt.Image()
		var rect ui.Rect
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleText && a.Name == "Issues" && a.Bounds.X > 260 && a.Bounds.Y >= 40 && a.Bounds.Y < 90 {
				rect = a.Bounds
				break
			}
		}
		if rect.W == 0 {
			t.Fatal("could not find AppTopBar Issues heading")
		}
		b := im.Bounds()
		var minL, maxL float64 = 255, 0
		for y := max(int(rect.Y), b.Min.Y); y < min(int(rect.Y+rect.H), b.Max.Y); y++ {
			for x := max(int(rect.X), b.Min.X); x < min(int(rect.X+rect.W), b.Max.X); x++ {
				off := im.PixOffset(x, y)
				l := 0.2126*float64(im.Pix[off]) + 0.7152*float64(im.Pix[off+1]) + 0.0722*float64(im.Pix[off+2])
				if l < minL {
					minL = l
				}
				if l > maxL {
					maxL = l
				}
			}
		}
		return maxL - minL
	}

	// Start in Light mode (dark text on light panel) -> strong luminance contrast.
	st.SetThemeMode("light")
	tt.Frame()
	tt.Frame()
	if got := titlePeakLum(); got < 120 {
		t.Fatalf("light mode AppTopBar heading contrast too low (lum span %.1f)", got)
	}

	// Explicit switch to Dark mode (deferred c.Post applyTheme) must repaint AppTopBar with light text.
	st.SetThemeMode("dark")
	tt.Frame()
	tt.Frame()
	if got := titlePeakLum(); got < 120 {
		t.Fatalf("dark mode AppTopBar heading stayed stuck in light-mode ink (lum span %.1f)", got)
	}

	// System Light/Dark switch under "system" mode must also repaint AppTopBar live.
	st.SetThemeMode("system")
	tt.SetDark(false)
	tt.Frame()
	tt.Frame()
	if got := titlePeakLum(); got < 120 {
		t.Fatalf("system light switch left AppTopBar heading unreadable (lum span %.1f)", got)
	}
	tt.SetDark(true)
	tt.Frame()
	tt.Frame()
	if got := titlePeakLum(); got < 120 {
		t.Fatalf("system dark switch left AppTopBar heading unreadable (lum span %.1f)", got)
	}
	assertReactiveClean(t, tt)
}
