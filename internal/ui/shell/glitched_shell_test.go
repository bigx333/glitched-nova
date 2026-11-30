package shell_test

import (
	"context"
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
	tt = ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, shell.RouteRenderer{})
	}, 1280, 800)

	now := tt.Now()
	past := now.Add(-15 * time.Minute)
	future3h := now.Add(3 * time.Hour)

	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
	}
	st.Threads = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
		{ID: "th-open", ProjectID: "proj-1", ProviderID: "claude", Title: "Review auth tokens", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
		{ID: "th-woke", ProjectID: "proj-1", ProviderID: "codex", Title: "Woke from nap", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &past, UpdatedAt: now},
		{ID: "th-work", ProjectID: "proj-1", ProviderID: "claude", Title: "Build wind shader", Status: protocol.ThreadStatusWorking, UpdatedAt: now},
		{ID: "th-wait", ProjectID: "proj-1", ProviderID: "gemini", Title: "Approve deploy", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: now},
		{ID: "th-snooze", ProjectID: "proj-1", ProviderID: "claude", Title: "Later refactor", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &future3h, UpdatedAt: now},
		{ID: "th-settled", ProjectID: "proj-1", ProviderID: "codex", Title: "Shipped patch", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSettled, Settled: true, UpdatedAt: now},
		{ID: "th-archived", ProjectID: "proj-1", Title: "Archived ghost", Archived: true, UpdatedAt: now},
	}
	tt.Frame()

	// Switch to Activity mode via sidebar display options popover menu.
	if err := tt.Click("Sidebar display options"); err != nil {
		t.Fatalf("click Sidebar display options failed: %v", err)
	}
	if err := tt.ChooseMenuItem("Activity"); err != nil {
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

	// Expand Snoozed -> reveals snoozed thread + remaining duration label ("3h").
	if err := tt.Click("Snoozed"); err != nil {
		t.Fatalf("click Snoozed header failed: %v", err)
	}
	if !tt.HasText("Later refactor") || !tt.HasText("3h") {
		t.Fatalf("expected snoozed thread and '3h' label after expanding Snoozed; texts=%q", tt.Texts())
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
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Ops Captain", Status: protocol.ThreadStatusIdle},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-done", Title: "Already done", Disposition: protocol.DispositionSettled, Settled: true},
	}

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, shell.RouteRenderer{})
	}, 1280, 800)

	if !tt.HasText("Captains") || !tt.HasText("Ops Captain") {
		t.Fatalf("expected Captains untouched even at inbox zero; texts=%q", tt.Texts())
	}
	if !tt.HasText("Inbox") || !tt.HasText("Inbox zero. Nothing needs you.") {
		t.Fatalf("expected exact empty inbox text 'Inbox zero. Nothing needs you.'; texts=%q", tt.Texts())
	}
	if !tt.HasText("Settled") {
		t.Fatalf("expected Settled section header when settled thread exists; texts=%q", tt.Texts())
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

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, shell.RouteRenderer{})
	}, 1280, 800)

	// 1. Hover over the Inbox row -> quick actions appear; open Snooze popover and verify exact Glitched copy.
	rowRect, ok := tt.Find("Triage alert")
	if !ok {
		t.Fatalf("could not find 'Triage alert' row; texts=%q", tt.Texts())
	}
	tt.Move(rowRect.X+rowRect.W/2, rowRect.Y+rowRect.H/2)
	if err := tt.Click("Snooze"); err != nil {
		t.Fatalf("click hover Snooze quick action failed: %v", err)
	}
	for _, want := range []string{"Later today", "a power nap", "Tomorrow", "sleep on it", "Next week", "a long vacation"} {
		if !tt.HasText(want) {
			t.Fatalf("expected Snooze popover text %q; texts=%q", want, tt.Texts())
		}
	}

	// Choose "☕ Later today" -> persists snooze, plays 900ms snooze gag holding row in Inbox with floating "z".
	if err := tt.Click("☕ Later today"); err != nil {
		t.Fatalf("click '☕ Later today' failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionSnoozed || th.SnoozedUntil == nil {
		t.Fatalf("expected th-1 snoozed optimistically, got %+v", th)
	}
	if len(mb.threadUpdates) != 1 || mb.threadUpdates[0].Disposition == nil || *mb.threadUpdates[0].Disposition != protocol.DispositionSnoozed {
		t.Fatalf("expected UpdateThread with DispositionSnoozed, got %+v", mb.threadUpdates)
	}
	// While gag holds (900ms), thread remains visible in Inbox with floating "z" glyphs!
	if !tt.HasText("Triage alert") || !tt.HasText("z") {
		t.Fatalf("expected snooze gag hold with floating 'z' glyphs; texts=%q", tt.Texts())
	}

	// Advance past 900ms hold -> thread moves into collapsed Snoozed bucket and Inbox shows Inbox zero.
	tt.Advance(950 * time.Millisecond)
	if !tt.HasText("Inbox zero. Nothing needs you.") || !tt.HasText("Snoozed") {
		t.Fatalf("expected thread moved out of Inbox after snooze gag hold; texts=%q", tt.Texts())
	}
	if _, foundBtn := tt.AccessByRole(ui.RoleButton, "Triage alert"); foundBtn {
		t.Fatal("expected snoozed thread row hidden inside collapsed Snoozed section after hold")
	}

	// 2. Expand Snoozed and right-click -> "Back to inbox" -> triggers Undo gag ("jk!").
	if err := tt.Click("Snoozed"); err != nil {
		t.Fatalf("click Snoozed header failed: %v", err)
	}
	if err := tt.RightClick("Triage alert"); err != nil {
		t.Fatalf("right-click snoozed thread failed: %v", err)
	}
	if err := tt.ChooseMenuItem("Back to inbox"); err != nil {
		t.Fatalf("choose Back to inbox failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionOpen || th.SnoozedUntil != nil {
		t.Fatalf("expected th-1 back to open with nil SnoozedUntil, got %+v", th)
	}
	if len(mb.threadUpdates) != 2 || !mb.threadUpdates[1].ClearSnooze || *mb.threadUpdates[1].Disposition != protocol.DispositionOpen {
		t.Fatalf("expected UpdateThread with DispositionOpen + ClearSnooze, got %+v", mb.threadUpdates[1])
	}
	tt.Advance(250 * time.Millisecond) // past 200ms foldIn delay
	if !tt.HasText("Triage alert") || !tt.HasText("jk!") {
		t.Fatalf("expected Undo gag 'jk!' in Inbox; texts=%q", tt.Texts())
	}
	tt.Advance(1200 * time.Millisecond) // finish undo gag

	// 3. Right-click -> "Mark settled" -> pushes "Settled. Phew." toast + plays 650ms settle gag ("phew.").
	if err := tt.RightClick("Triage alert"); err != nil {
		t.Fatalf("right-click inbox thread for settle failed: %v", err)
	}
	if err := tt.ChooseMenuItem("Mark settled"); err != nil {
		t.Fatalf("choose Mark settled failed: %v", err)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.Disposition != protocol.DispositionSettled || !th.Settled {
		t.Fatalf("expected th-1 settled optimistically, got %+v", th)
	}
	foundPhewToast := false
	for _, toast := range st.Toasts {
		if toast.Title == "Settled. Phew." {
			foundPhewToast = true
			break
		}
	}
	if !foundPhewToast {
		t.Fatalf("expected 'Settled. Phew.' toast, got %+v", st.Toasts)
	}
	if !tt.HasText("phew.") {
		t.Fatalf("expected floating 'phew.' settle gag during hold; texts=%q", tt.Texts())
	}
	tt.Advance(700 * time.Millisecond)
	if !tt.HasText("Inbox zero. Nothing needs you.") || !tt.HasText("Settled") {
		t.Fatalf("expected thread moved to Settled after 650ms settle gag hold; texts=%q", tt.Texts())
	}

	// 4. ReduceMotion skips gag holds immediately.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	st.Threads = append(st.Threads, protocol.Thread{
		ID: "th-rm", ProviderID: "codex", Title: "No motion thread", Status: protocol.ThreadStatusIdle,
	})
	tt.Frame()
	if err := tt.RightClick("No motion thread"); err != nil {
		t.Fatalf("right-click th-rm failed: %v", err)
	}
	if err := tt.ChooseMenuItem("Mark settled"); err != nil {
		t.Fatalf("settle th-rm failed: %v", err)
	}
	// With ReduceMotion, no hold or "phew." gag should render; row immediately leaves Inbox.
	if tt.HasText("phew.") {
		t.Fatalf("expected zero 'phew.' gag under ReduceMotion; texts=%q", tt.Texts())
	}
	if _, foundBtn := tt.AccessByRole(ui.RoleButton, "No motion thread"); foundBtn {
		t.Fatalf("expected immediate settle with zero gag hold under ReduceMotion; texts=%q", tt.Texts())
	}
}

func TestWindBackgroundToggleReseedWakeAndHeadlessSafety(t *testing.T) {
	st := seedTestState()
	st.Preferences.WindBackground = false

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, shell.RouteRenderer{})
	}, 1280, 800)
	assertValidShellImage(t, tt.Image())

	// Enable WindBackground in Light mode, interact with pointer hover/click, Reseed, Wake, switch routes.
	st.Preferences.WindBackground = true
	tt.Frame()
	tt.Move(640, 400)
	tt.Move(700, 440)
	tt.ClickAt(700, 440)
	st.ReseedWind()
	st.WakeWind()
	tt.Frame()
	assertValidShellImage(t, tt.Image())

	// Toggle Dark mode and ReduceMotion with WindBackground enabled across route changes.
	tt.SetDark(true)
	st.Navigate(state.Route{Kind: state.RouteThreads})
	tt.Frame()
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Move(600, 360)
	tt.Frame()
	assertValidShellImage(t, tt.Image())

	// Disable WindBackground cleanly.
	st.Preferences.WindBackground = false
	tt.Frame()
	assertValidShellImage(t, tt.Image())
}

func TestCLIUpdatePopupRenderingBusyWhenIdleCopyAndDismiss(t *testing.T) {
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

	if !st.ShowCLIUpdatePopup {
		t.Fatal("expected ApplyCLIUpdates(..., true) to set ShowCLIUpdatePopup=true")
	}

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, shell.RouteRenderer{})
	}, 1280, 800)

	// 1. Verify header, count subtitle, lab names, host pills, version diffs, and buttons.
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
		"Later",
	} {
		if !tt.HasText(want) {
			t.Fatalf("CLIUpdatePopup missing expected text %q; texts=%q", want, tt.Texts())
		}
	}

	// 2. Copy command copies to clipboard and pushes "Command copied" toast.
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

	// 3. Clicking first "Update" (claude) returns Busy: true -> sets CLIUpdateNeedsIdle + shows "Turn running" + "Update when idle".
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

	// 4. Clicking "Update when idle" calls UpdateProviderCLI with WhenIdle: true and updates status!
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

	// 5. Clicking "Later" calls st.DismissCLIUpdatePopup() and hides the modal.
	if err := tt.Click("Later"); err != nil {
		t.Fatalf("click Later failed: %v", err)
	}
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected ShowCLIUpdatePopup=false after clicking Later")
	}
	if tt.HasText("CLI updates available") {
		t.Fatal("expected CLIUpdatePopup hidden after clicking Later")
	}
}
