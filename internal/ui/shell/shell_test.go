package shell_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func seedTestState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova"},
	}
	st.Folders = []protocol.Folder{
		{ID: "fld-1", Name: "Core UI"},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", ProjectID: "proj-1", FolderID: "fld-1", Title: "Native shell foundation", Status: protocol.ThreadStatusWorking, Pinned: true, Branch: "feat/shell", DiffStat: &protocol.DiffStat{Additions: 42, Deletions: 5}},
		{ID: "th-2", ProjectID: "proj-1", Title: "Approve database migration", Status: protocol.ThreadStatusWaiting, NeedsAttention: true},
		{ID: "th-3", ProjectID: "proj-1", Title: "Refactor diff parser", Status: protocol.ThreadStatusIdle, Settled: true},
		{ID: "th-4", Title: "Nightly test sweep", Kind: protocol.ThreadKindAutomation, Status: protocol.ThreadStatusIdle},
	}
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle},
	}
	st.IssueStates = []protocol.IssueState{
		{ID: "st-open", Name: "In Progress", Category: protocol.IssueCategoryStarted},
		{ID: "st-done", Name: "Done", Category: protocol.IssueCategoryCompleted},
	}
	st.Issues = []protocol.Issue{
		{ID: "iss-1", Code: "CAP-1", Title: "Wire tiling panes", StateID: "st-open"},
		{ID: "iss-2", Code: "CAP-2", Title: "Shipped item", StateID: "st-done"},
	}
	st.Pulls = []protocol.PullRequest{
		{ID: "org/nova#7", Number: 7, RepoFullName: "org/nova", Title: "feat: native shell", HeadBranch: "feat/shell"},
	}
	return st
}

func assertValidShellImage(t *testing.T, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("expected valid RGBA image, got %v", img)
	}
	b := img.Bounds()
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	diff := 0
	for y := b.Min.Y; y < b.Max.Y; y += 8 {
		for x := b.Min.X; x < b.Max.X; x += 8 {
			if img.RGBAAt(x, y) != first {
				diff++
			}
		}
	}
	if diff < 10 {
		t.Fatalf("rendered shell frame looks blank/uniform (diff=%d)", diff)
	}
}

func TestRootViewLightDarkSidebarPaletteTabsAndTiles(t *testing.T) {
	st := seedTestState()
	routes := shell.RouteRenderer{
		RenderPane: func(tab state.PaneTab, leafID string, active bool) ui.Element {
			return ui.Column().Key("test-pane-"+leafID+"-"+tab.ID).Style(s.Grow(1), s.Padding(16)).Children(func() {
				ui.Text("PaneBody:"+tab.Title).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
			})
		},
	}
	view := func() {
		shell.RootView(st, routes)
	}

	tt := ui.NewTester(view, 1440, 900)

	// 1. Verify initial Light render with sidebar + threads + tab strip
	if !tt.HasText("Native shell foundation") || !tt.HasText("Start a new thread") {
		t.Fatalf("missing expected shell content; texts=%q", tt.Texts())
	}
	lightImg := tt.Image()
	assertValidShellImage(t, lightImg)

	// 2. Toggle sidebar via Cmd+B and back open
	tt.Key(ui.Cmd, ui.KeyB)
	if st.Sidebar.Open {
		t.Fatal("expected Cmd+B to close sidebar")
	}
	if tt.HasText("Native shell foundation") {
		t.Fatal("expected sidebar threads hidden when sidebar is closed")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if !st.Sidebar.Open {
		t.Fatal("expected second Cmd+B to reopen sidebar")
	}

	// 3. Open Cmd+K Command Palette, filter with ">", execute action, reopen & close
	tt.Key(ui.Cmd, ui.KeyK)
	if !st.CommandPalette.Open {
		t.Fatal("expected Cmd+K to open command palette")
	}
	if !tt.HasText("Toggle Left Sidebar") {
		t.Fatalf("expected actions inside Cmd+K palette; texts=%q", tt.Texts())
	}
	st.CommandPalette.Query = ">toggle light"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if !tt.HasText("Toggle Light / Dark Mode") {
		t.Fatalf("expected filtered action in palette; texts=%q", tt.Texts())
	}
	st.CloseCommandPalette()
	tt.Frame()

	// 4. Open a Thread route and exercise tiling shortcuts (Cmd+J Shell, Cmd+D Diffs, Cmd+\ toggle right pane)
	st.OpenOrFocusThread("th-1")
	tt.Frame()
	if !tt.HasText("PaneBody:Chat") || !tt.HasText("PaneBody:Overview") {
		t.Fatalf("expected TileSurface inside Thread route; texts=%q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyJ)
	if !tt.HasText("PaneBody:Shell") {
		t.Fatalf("expected Cmd+J to open Shell pane; texts=%q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyD)
	if !tt.HasText("PaneBody:Diffs") {
		t.Fatalf("expected Cmd+D to open Diffs pane; texts=%q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if st.LayoutForThread("th-1").Root.LeafCount() != 1 {
		t.Fatalf("expected Cmd+\\ to collapse right pane to 1 leaf, got %d", st.LayoutForThread("th-1").Root.LeafCount())
	}
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if st.LayoutForThread("th-1").Root.LeafCount() != 2 {
		t.Fatalf("expected second Cmd+\\ to restore right pane to 2 leaves")
	}

	// 5. Window tabs: Cmd+T new tab, Cmd+1 switch back, Cmd+W close, Cmd+Shift+T reopen
	tt.Key(ui.Cmd, ui.KeyT)
	if len(st.Tabs) != 2 {
		t.Fatalf("expected 2 tabs after Cmd+T, got %d", len(st.Tabs))
	}
	tt.Key(ui.Cmd, ui.Key1)
	if st.ActiveRoute().Kind != state.RouteThread {
		t.Fatalf("expected Cmd+1 to select first tab (Thread), got %+v", st.ActiveRoute())
	}
	tt.Key(ui.Cmd, ui.KeyW)
	if len(st.Tabs) != 1 {
		t.Fatalf("expected 1 tab after Cmd+W, got %d", len(st.Tabs))
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyT)
	if len(st.Tabs) != 2 || st.ActiveRoute().Kind != state.RouteThread {
		t.Fatalf("expected Cmd+Shift+T to reopen closed thread tab, got tabs=%d route=%+v", len(st.Tabs), st.ActiveRoute())
	}

	// 6. Settings mode auto-swaps to SettingsSidebar with live row search
	tt.Key(ui.Cmd, ui.KeyComma)
	if !st.ActiveRoute().IsSettings() {
		t.Fatalf("expected Cmd+, to open Settings, got %+v", st.ActiveRoute())
	}
	if !tt.HasText("Models & providers") {
		t.Fatalf("expected SettingsSidebar sections; texts=%q", tt.Texts())
	}
	st.Sidebar.SettingsSearch = "compaction"
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("Auto-compaction thresholds") {
		t.Fatalf("expected live row-level settings search match; texts=%q", tt.Texts())
	}
	st.Sidebar.SettingsSearch = ""
	st.Touch(state.DomainSidebar)

	// 7. Test sidebar modes (Split Captains, Top Nav, Projects/Folders grouping), Toasts, Banner, Modal
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.Sidebar.Mode = state.SidebarSplit
	st.Sidebar.ActiveSplitTab = state.SplitTabCaptains
	st.Sidebar.NavPosition = state.NavTop
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("Release Captain") {
		t.Fatalf("expected Captains list in Split sidebar mode; texts=%q", tt.Texts())
	}
	st.Sidebar.ActiveSplitTab = state.SplitTabThreads
	st.Sidebar.ThreadGrouping = state.GroupProjects
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("glitched-nova") {
		t.Fatalf("expected Projects grouping header; texts=%q", tt.Texts())
	}
	st.Sidebar.ThreadGrouping = state.GroupFolders
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("Core UI") {
		t.Fatalf("expected Folders grouping header; texts=%q", tt.Texts())
	}

	// Offline banner + bottom-right toast + modal overlay
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	st.PushToast(state.ToastSuccess, "Saved layout", "All tiles synced locally.")
	tt.Frame()
	if !tt.HasText("Reconnecting to local Nova daemon...") || !tt.HasText("Saved layout") {
		t.Fatalf("expected banner and toast visible; texts=%q", tt.Texts())
	}

	// 8. Dark mode full render + pixel contrast check
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertValidShellImage(t, darkImg)

	if lightImg.RGBAAt(4, 4) == darkImg.RGBAAt(4, 4) {
		t.Fatal("expected distinct chrome pixels between Light and Dark modes")
	}
	assertReactiveClean(t, tt)
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
}

func TestBuildAppMenuIncludesRequiredMacOSRoles(t *testing.T) {
	st := state.NewAppState(nil)
	menu := shell.BuildAppMenu(st, nil)
	if menu == nil {
		t.Fatal("BuildAppMenu returned nil")
	}
	var hasAppMenu, hasEditMenu bool
	for _, it := range menu.Items() {
		if it.Role == mygo.RoleAppMenu {
			hasAppMenu = true
		}
		if it.Role == mygo.RoleEditMenu {
			hasEditMenu = true
		}
	}
	if !hasAppMenu || !hasEditMenu {
		t.Fatalf("macOS menu must include RoleAppMenu and RoleEditMenu (got app=%v edit=%v)", hasAppMenu, hasEditMenu)
	}
}

func TestParseShortcutAndDynamicRebinding(t *testing.T) {
	cases := []struct {
		spec     string
		wantMods ui.Modifiers
		wantKey  ui.Key
		wantOK   bool
	}{
		{"Cmd+K", ui.Cmd, ui.KeyK, true},
		{"Cmd+Shift+T", ui.Cmd | ui.Shift, ui.KeyT, true},
		{"Cmd+,", ui.Cmd, ui.KeyComma, true},
		{`Cmd+\`, ui.Cmd, ui.KeyBackslash, true},
		{"Cmd+1", ui.Cmd, ui.Key1, true},
		{"Cmd+[", ui.Cmd, ui.KeyBracketLeft, true},
		{"Cmd+]", ui.Cmd, ui.KeyBracketRight, true},
		{"Cmd+Enter", ui.Cmd, ui.KeyEnter, true},
		{"Ctrl+Alt+F5", ui.Ctrl | ui.Alt, ui.KeyF5, true},
		{"Option+Space", ui.Alt, ui.KeySpace, true},
		{"Cmd++", ui.Cmd, ui.KeyEqual, true},
		{"⇧⌘T", ui.Cmd | ui.Shift, ui.KeyT, true},
		{"⌘,", ui.Cmd, ui.KeyComma, true},
		{"", 0, ui.KeyUnknown, false},
		{"Cmd+", 0, ui.KeyUnknown, false},
		{"Bogus+K", 0, ui.KeyUnknown, false},
		{"Cmd+NotAKey", 0, ui.KeyUnknown, false},
	}

	for _, tc := range cases {
		mods, key, ok := shell.ParseShortcut(tc.spec)
		if ok != tc.wantOK || mods != tc.wantMods || key != tc.wantKey {
			t.Errorf("ParseShortcut(%q) = (%v, %v, %v), want (%v, %v, %v)",
				tc.spec, mods, key, ok, tc.wantMods, tc.wantKey, tc.wantOK)
		}
	}

	// Ensure every Settings shortcut action ID exists in defaults and parses cleanly.
	settingsActions := []string{
		"commandMenu.toggle", "sidebar.toggle", "settings.open",
		"tab.new", "tab.close", "tab.reopen",
		"history.back", "history.forward", "thread.new",
		"pane.toggle", "shell.focus", "diffs.open", "files.search", "request.allow", "composer.submitAndNext",
	}
	defaults := shell.DefaultShortcutBindings()
	for _, act := range settingsActions {
		spec, ok := defaults[act]
		if !ok {
			t.Fatalf("missing default shortcut for Settings action %q", act)
		}
		if _, _, parsed := shell.ParseShortcut(spec); !parsed {
			t.Fatalf("default shortcut %q for %q failed to parse", spec, act)
		}
	}

	// Verify live dynamic rebinding in RootView via ui.NewTester.
	st := seedTestState()
	st.Preferences.Shortcuts = []protocol.ShortcutBinding{
		{Action: "sidebar.toggle", Keys: "Cmd+Shift+L"},
		{Action: "commandMenu.toggle", Keys: "Cmd+Shift+O"},
	}

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1280, 800)

	// Old default Cmd+B should no longer toggle the sidebar.
	tt.Key(ui.Cmd, ui.KeyB)
	if !st.Sidebar.Open {
		t.Fatal("expected old default Cmd+B to be ignored after rebinding sidebar.toggle")
	}

	// New rebound Cmd+Shift+L should toggle sidebar closed and back open.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyL)
	if st.Sidebar.Open {
		t.Fatal("expected rebound Cmd+Shift+L to close sidebar")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyL)
	if !st.Sidebar.Open {
		t.Fatal("expected second Cmd+Shift+L to reopen sidebar")
	}

	// Old default Cmd+K should no longer open palette; rebound Cmd+Shift+O should.
	tt.Key(ui.Cmd, ui.KeyK)
	if st.CommandPalette.Open {
		t.Fatal("expected old default Cmd+K to be ignored after rebinding commandMenu.toggle")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyO)
	if !st.CommandPalette.Open {
		t.Fatal("expected rebound Cmd+Shift+O to open command palette")
	}
}

func TestRenderTrayIconPNGActiveRunCountAndTrayMenu(t *testing.T) {
	// 1. Validate pure-Go PNG generation across idle, active, and attention states.
	idlePNG := shell.RenderTrayIconPNG(shell.TrayBadgeIdle)
	activePNG := shell.RenderTrayIconPNG(shell.TrayBadgeActive)
	attentionPNG := shell.RenderTrayIconPNG(shell.TrayBadgeAttention)

	decodeAndCheck := func(name string, data []byte) image.Image {
		t.Helper()
		if len(data) == 0 {
			t.Fatalf("%s tray icon PNG is empty", name)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("failed to decode %s tray icon PNG: %v", name, err)
		}
		if b := img.Bounds(); b.Dx() != 36 || b.Dy() != 36 {
			t.Fatalf("%s tray icon dimensions = %dx%d, want 36x36", name, b.Dx(), b.Dy())
		}
		return img
	}

	idleImg := decodeAndCheck("idle", idlePNG)
	activeImg := decodeAndCheck("active", activePNG)
	attentionImg := decodeAndCheck("attention", attentionPNG)

	// Idle must be monochrome template (all non-transparent pixels black R=G=B=0).
	opaqueIdle := 0
	for y := 0; y < 36; y++ {
		for x := 0; x < 36; x++ {
			r, g, b, a := idleImg.At(x, y).RGBA()
			if a > 0 {
				opaqueIdle++
				if r != 0 || g != 0 || b != 0 {
					t.Fatalf("idle template icon expected monochrome black ink, got (%d,%d,%d,%d) at (%d,%d)", r, g, b, a, x, y)
				}
			}
		}
	}
	if opaqueIdle < 40 {
		t.Fatalf("idle tray icon looks blank (opaque pixels=%d)", opaqueIdle)
	}

	// Active must contain emerald green badge pixels; attention must contain warm amber pixels.
	hasGreen := false
	for y := 18; y < 36; y++ {
		for x := 18; x < 36; x++ {
			r, g, b, a := activeImg.At(x, y).RGBA()
			if a > 0x8000 && g > r && g > b {
				hasGreen = true
			}
		}
	}
	if !hasGreen {
		t.Fatal("expected green active badge pixels in bottom-right of TrayBadgeActive icon")
	}

	hasAmber := false
	for y := 18; y < 36; y++ {
		for x := 18; x < 36; x++ {
			r, g, b, a := attentionImg.At(x, y).RGBA()
			if a > 0x8000 && r > g && g > b {
				hasAmber = true
			}
		}
	}
	if !hasAmber {
		t.Fatal("expected amber attention badge pixels in bottom-right of TrayBadgeAttention icon")
	}

	// 2. Verify ActiveRunCount, TrayBadgeForState, and TrayStatusSummary.
	st := seedTestState()
	if got := shell.ActiveRunCount(st); got != 1 {
		t.Fatalf("ActiveRunCount = %d, want 1", got)
	}
	if got := shell.TrayBadgeForState(st); got != shell.TrayBadgeAttention {
		t.Fatalf("TrayBadgeForState = %q, want %q", got, shell.TrayBadgeAttention)
	}
	if got := shell.TrayStatusSummary(st); got != "1 active · 1 needs you" {
		t.Fatalf("TrayStatusSummary = %q, want %q", got, "1 active · 1 needs you")
	}

	// Add 10 threads to verify tray dropdown caps at 8 threads and prioritizes attention -> active -> recent.
	now := time.Now()
	for i := 5; i <= 14; i++ {
		st.Threads = append(st.Threads, protocol.Thread{
			ID:        fmt.Sprintf("th-%d", i),
			Title:     fmt.Sprintf("Recent thread %d", i),
			Status:    protocol.ThreadStatusIdle,
			UpdatedAt: now.Add(time.Duration(i) * time.Minute),
		})
	}

	var shown, newThreadCalled, quitCalled bool
	var selectedThread string
	menu := shell.BuildTrayMenu(
		st,
		func() { shown = true },
		func() { newThreadCalled = true },
		func(id string) { selectedThread = id },
		func() { quitCalled = true },
	)

	var threadItems []*mygo.MenuItem
	for _, it := range menu.Items() {
		if len(it.ID) > len("tray.thread.") && it.ID[:len("tray.thread.")] == "tray.thread." {
			threadItems = append(threadItems, it)
		}
	}
	if len(threadItems) != 8 {
		t.Fatalf("expected tray menu capped at 8 threads, got %d", len(threadItems))
	}
	if threadItems[0].ID != "tray.thread.th-2" {
		t.Fatalf("expected needs-you thread th-2 first in tray menu, got %s", threadItems[0].ID)
	}
	if threadItems[1].ID != "tray.thread.th-1" {
		t.Fatalf("expected active thread th-1 second in tray menu, got %s", threadItems[1].ID)
	}

	// Exercise menu item callbacks directly.
	threadItems[0].Click(threadItems[0], nil)
	if !shown || selectedThread != "th-2" {
		t.Fatalf("expected thread click to focus window and select th-2 (shown=%v selected=%q)", shown, selectedThread)
	}
	if it := menu.ItemByID("tray.new_thread"); it != nil && it.Click != nil {
		it.Click(it, nil)
	}
	if !newThreadCalled {
		t.Fatal("expected tray New Thread callback to run")
	}
	if it := menu.ItemByID("tray.quit"); it != nil && it.Click != nil {
		it.Click(it, nil)
	}
	if !quitCalled {
		t.Fatal("expected tray Quit Nova callback to run")
	}

	// Nil tray UpdateTray is a safe no-op.
	if err := shell.UpdateTray(nil, st, nil, nil, nil, nil); err != nil {
		t.Fatalf("UpdateTray(nil, ...) returned error: %v", err)
	}

	// Idle state check.
	idleState := state.NewAppState(nil)
	if got := shell.ActiveRunCount(idleState); got != 0 {
		t.Fatalf("idle ActiveRunCount = %d, want 0", got)
	}
	if got := shell.TrayBadgeForState(idleState); got != shell.TrayBadgeIdle {
		t.Fatalf("idle TrayBadgeForState = %q, want %q", got, shell.TrayBadgeIdle)
	}
	if got := shell.TrayStatusSummary(idleState); got != "Idle" {
		t.Fatalf("idle TrayStatusSummary = %q, want Idle", got)
	}
}

type recordingBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	calls   []recordedCall
	stopped []protocol.ThreadStopParams
}

type recordedCall struct {
	Method string
	Params any
}

func (b *recordingBackend) Call(_ context.Context, method string, params any, _ any) error {
	b.mu.Lock()
	b.calls = append(b.calls, recordedCall{Method: method, Params: params})
	b.mu.Unlock()
	return nil
}

func (b *recordingBackend) StopThread(_ context.Context, p protocol.ThreadStopParams) error {
	b.mu.Lock()
	b.stopped = append(b.stopped, p)
	b.mu.Unlock()
	return nil
}

func (b *recordingBackend) snapshotCalls() []recordedCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]recordedCall, len(b.calls))
	copy(out, b.calls)
	return out
}

func (b *recordingBackend) snapshotStopped() []protocol.ThreadStopParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.ThreadStopParams, len(b.stopped))
	copy(out, b.stopped)
	return out
}

func TestConfirmQuitIfActiveRuns(t *testing.T) {
	defer shell.SetKeepRunningAfterQuit(false)
	shell.SetKeepRunningAfterQuit(false)

	// 1. No active runs -> confirms immediately without dialog.
	idleState := state.NewAppState(nil)
	dialogCalls := 0
	restore := shell.SetMessageDialogForTest(func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		dialogCalls++
		return mygo.MessageResult{Button: 2}, nil
	})
	defer restore()

	confirmed := false
	shell.ConfirmQuitIfActiveRuns(nil, idleState, func() { confirmed = true })
	if !confirmed || dialogCalls != 0 {
		t.Fatalf("idle quit: confirmed=%v dialogCalls=%d, want true / 0", confirmed, dialogCalls)
	}

	// 2. Active run + user chooses "Quit & Stop" -> stops active thread and confirms.
	rec := &recordingBackend{}
	st := seedTestState()
	st.Backend = rec

	done := make(chan struct{}, 1)
	restoreQuitStop := shell.SetMessageDialogForTest(func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		if len(opts.Buttons) != 3 || opts.Buttons[0] != "Quit & Stop" || opts.Buttons[1] != "Keep Running in Background" || opts.Buttons[2] != "Cancel" {
			t.Errorf("unexpected quit confirmation buttons: %v", opts.Buttons)
		}
		return mygo.MessageResult{Button: 0}, nil
	})
	shell.ConfirmQuitIfActiveRuns(nil, st, func() {
		done <- struct{}{}
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Quit & Stop confirmation")
	}
	restoreQuitStop()

	stopped := rec.snapshotStopped()
	if len(stopped) != 1 || stopped[0].ThreadID != "th-1" || !stopped[0].Teardown {
		t.Fatalf("expected StopThread(th-1, teardown=true), got %+v", stopped)
	}

	// 3. Active run + user chooses "Cancel" -> neither stops nor confirms.
	canceledDone := make(chan struct{}, 1)
	dialogShown := make(chan struct{}, 1)
	restoreCancel := shell.SetMessageDialogForTest(func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		dialogShown <- struct{}{}
		return mygo.MessageResult{Button: 2}, nil
	})
	shell.ConfirmQuitIfActiveRuns(nil, st, func() {
		canceledDone <- struct{}{}
	})
	<-dialogShown
	select {
	case <-canceledDone:
		t.Fatal("expected Cancel not to invoke onConfirm")
	case <-time.After(50 * time.Millisecond):
	}
	restoreCancel()

	// 4. Active run + user chooses "Keep Running in Background" with checkbox checked -> persists flag & confirms without stopping.
	rec2 := &recordingBackend{}
	st.Backend = rec2
	keepDone := make(chan struct{}, 1)
	restoreKeep := shell.SetMessageDialogForTest(func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		return mygo.MessageResult{Button: 1, CheckboxChecked: true}, nil
	})
	shell.ConfirmQuitIfActiveRuns(nil, st, func() {
		keepDone <- struct{}{}
	})
	select {
	case <-keepDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Keep Running confirmation")
	}
	restoreKeep()

	if len(rec2.snapshotStopped()) != 0 {
		t.Fatalf("expected Keep Running not to stop threads, got %+v", rec2.snapshotStopped())
	}
	if !shell.KeepRunningAfterQuit() {
		t.Fatal("expected CheckboxChecked to enable KeepRunningAfterQuit")
	}

	// 5. Subsequent quit with KeepRunningAfterQuit=true skips dialog immediately.
	immediate := false
	shell.ConfirmQuitIfActiveRuns(nil, st, func() { immediate = true })
	if !immediate {
		t.Fatal("expected KeepRunningAfterQuit=true to confirm immediately without dialog")
	}
}

func choosePopoverMenuItem(tt *ui.Tester, path ...string) error {
	for i, label := range path {
		if i < len(path)-1 {
			if err := tt.Hover(label); err != nil {
				return err
			}
			continue
		}
		return tt.Click(label)
	}
	return nil
}

func dragBetween(tt *ui.Tester, from, to ui.Rect) {
	fx, fy := from.X+from.W/2, from.Y+from.H/2
	tx, ty := to.X+to.W/2, to.Y+to.H/2
	tt.Press(ui.Point{X: fx, Y: fy}, 0)
	for step := 1; step <= 4; step++ {
		f := float32(step) / 4
		tt.MoveTo(ui.Point{X: fx + (tx-fx)*f, Y: fy + (ty-fy)*f})
	}
	tt.Release(ui.Point{X: tx, Y: ty})
}

func TestSidebarFolderDragAndDropPersistence(t *testing.T) {
	rec := &recordingBackend{}
	st := seedTestState()
	st.Backend = rec
	st.Folders = append(st.Folders, protocol.Folder{ID: "fld-2", Name: "Backend"})
	st.Sidebar.ThreadGrouping = state.GroupFolders

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1440, 900)

	// Verify both populated folder, empty folder, and Unfiled drop target render.
	if !tt.HasText("Core UI") || !tt.HasText("Backend") || !tt.HasText("Unfiled") {
		t.Fatalf("expected folder sections Core UI, Backend, Unfiled; texts=%q", tt.Texts())
	}

	// 1. Drag unfiled thread th-2 ("Approve database migration") onto empty folder Backend ("fld-2").
	th2Rect, ok := tt.Find("Approve database migration")
	if !ok {
		t.Fatalf("could not find thread row 'Approve database migration'; texts=%q", tt.Texts())
	}
	backendRect, ok := tt.Find("Backend")
	if !ok {
		t.Fatalf("could not find folder header 'Backend'; texts=%q", tt.Texts())
	}
	dragBetween(tt, th2Rect, backendRect)

	th2, found := st.FindThread("th-2")
	if !found || th2.FolderID != "fld-2" {
		t.Fatalf("expected th-2 FolderID='fld-2' after drop, got %q", th2.FolderID)
	}
	calls := rec.snapshotCalls()
	if len(calls) != 1 || calls[0].Method != protocol.MethodFolderAssign {
		t.Fatalf("expected 1 %s RPC call, got %+v", protocol.MethodFolderAssign, calls)
	}
	assignParams, ok := calls[0].Params.(protocol.FolderThreadParams)
	if !ok || assignParams.FolderID != "fld-2" || assignParams.ThreadID != "th-2" {
		t.Fatalf("unexpected assign params: %+v", calls[0].Params)
	}

	// 2. Drag filed thread th-1 ("Native shell foundation", in fld-1) onto Unfiled to unassign it.
	th1Rect, ok := tt.Find("Native shell foundation")
	if !ok {
		t.Fatalf("could not find thread row 'Native shell foundation'; texts=%q", tt.Texts())
	}
	unfiledRect, ok := tt.Find("Unfiled")
	if !ok {
		t.Fatalf("could not find Unfiled drop target; texts=%q", tt.Texts())
	}
	dragBetween(tt, th1Rect, unfiledRect)

	th1, found := st.FindThread("th-1")
	if !found || th1.FolderID != "" {
		t.Fatalf("expected th-1 FolderID='' after drop on Unfiled, got %q", th1.FolderID)
	}
	calls = rec.snapshotCalls()
	if len(calls) != 2 || calls[1].Method != protocol.MethodFolderUnassign {
		t.Fatalf("expected 2nd RPC call %s, got %+v", protocol.MethodFolderUnassign, calls)
	}
	unassignParams, ok := calls[1].Params.(protocol.FolderThreadParams)
	if !ok || unassignParams.FolderID != "fld-1" || unassignParams.ThreadID != "th-1" {
		t.Fatalf("unexpected unassign params: %+v", calls[1].Params)
	}
}

func TestSidebarCaptainsHybridAndSplitModes(t *testing.T) {
	// 1. Default Hybrid mode with empty Captains shows Captains header + "Create a Captain…" row.
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	if st.Sidebar.Mode != state.SidebarHybrid {
		t.Fatalf("expected default SidebarMode to be SidebarHybrid, got %q", st.Sidebar.Mode)
	}

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1440, 900)

	if !tt.HasText("Captains") || !tt.HasText("Create a Captain…") {
		t.Fatalf("expected Captains section and Create a Captain… row in default Hybrid mode; texts=%q", tt.Texts())
	}

	// Clicking "Create a Captain…" opens the New Captain popup directly WITHOUT changing ActiveRoute.
	if err := tt.Click("Create a Captain…"); err != nil {
		t.Fatalf("failed to click Create a Captain…: %v", err)
	}
	if !st.ShowNewCaptainModal {
		t.Fatal("expected Create a Captain… click to set st.ShowNewCaptainModal = true")
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected Create a Captain… click NOT to change route, got %+v", st.ActiveRoute())
	}
	if !tt.HasText("New Captain") || !tt.HasText("Starts automatically with your Captain prompt.") || !tt.HasText("Launch Captain") {
		t.Fatalf("expected compact New Captain dialog open; texts=%q", tt.Texts())
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("failed to click Cancel on New Captain dialog: %v", err)
	}
	if st.ShowNewCaptainModal {
		t.Fatal("expected Cancel to close New Captain dialog")
	}

	// Clicking the header "+" ("New Captain") action also opens the popup directly WITHOUT changing ActiveRoute.
	st.Navigate(state.Route{Kind: state.RouteThreads})
	tt.Frame()
	if err := tt.Click("New Captain"); err != nil {
		t.Fatalf("failed to click New Captain (+) action: %v", err)
	}
	if !st.ShowNewCaptainModal {
		t.Fatal("expected New Captain (+) click to set st.ShowNewCaptainModal = true")
	}
	if st.ActiveRoute().Kind != state.RouteThreads {
		t.Fatalf("expected New Captain (+) click NOT to navigate away from RouteThreads, got %+v", st.ActiveRoute())
	}
	st.CloseNewCaptainModal()
	tt.Frame()

	// 2. Populated Captains in Hybrid mode: positioned above Pinned/Threads with crew/active badges and no duplication.
	st.Navigate(state.Route{Kind: state.RouteNew})
	cap1 := protocol.Thread{
		ID:     "cap-1",
		Kind:   protocol.ThreadKindCaptain,
		Title:  "Release Captain",
		Status: protocol.ThreadStatusIdle,
	}
	cap2 := protocol.Thread{
		ID:     "cap-2",
		Kind:   protocol.ThreadKindCaptain,
		Title:  "Security Captain",
		Status: protocol.ThreadStatusWorking,
	}
	st.Threads = []protocol.Thread{
		{ID: "th-pin", Title: "Pinned workstream", Pinned: true, Status: protocol.ThreadStatusIdle},
		{ID: "th-crew-1", CaptainID: "cap-1", Title: "Cut release branch", Status: protocol.ThreadStatusWorking},
		cap1, // Mirrors AppState.UpsertThread storing captains in both slices
	}
	st.Captains = []protocol.Thread{cap1, cap2}
	st.Touch(state.DomainThreads)
	tt.Frame()

	if !tt.HasText("Release Captain") || !tt.HasText("Security Captain") {
		t.Fatalf("expected populated captains visible in Hybrid mode; texts=%q", tt.Texts())
	}
	if tt.HasText("Create a Captain…") {
		t.Fatal("did not expect empty Create a Captain… row once captains exist")
	}
	if !tt.HasText("1 crew") || !tt.HasText("Active") {
		t.Fatalf("expected crew count and active state badges on captain rows; texts=%q", tt.Texts())
	}

	// Verify Captains renders above Pinned.
	capHdrRect, ok := tt.Find("Captains")
	if !ok {
		t.Fatalf("could not find Captains header; texts=%q", tt.Texts())
	}
	pinnedHdrRect, ok := tt.Find("Pinned")
	if !ok {
		t.Fatalf("could not find Pinned header; texts=%q", tt.Texts())
	}
	if capHdrRect.Y >= pinnedHdrRect.Y {
		t.Fatalf("expected Captains (Y=%.1f) above Pinned (Y=%.1f)", capHdrRect.Y, pinnedHdrRect.Y)
	}

	// Verify captain in st.Threads is not duplicated into regular thread groups (Recent would appear if it were).
	if tt.HasText("Recent") {
		t.Fatalf("expected captain in st.Threads to be excluded from regular thread groups; texts=%q", tt.Texts())
	}

	// Clicking a Captain row opens its Captain thread.
	if err := tt.Click("Release Captain"); err != nil {
		t.Fatalf("failed to click Release Captain row: %v", err)
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-1" {
		t.Fatalf("expected clicking captain row to open RouteThread cap-1, got %+v", got)
	}

	// Clicking New Captain (+) opens the popup directly over the active thread without navigating away.
	if err := tt.Click("New Captain"); err != nil {
		t.Fatalf("failed to click New Captain (+) button: %v", err)
	}
	if !st.ShowNewCaptainModal {
		t.Fatal("expected New Captain (+) click to open New Captain modal from populated state")
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-1" {
		t.Fatalf("expected ActiveRoute to remain RouteThread cap-1 while modal is open, got %+v", got)
	}
	st.CloseNewCaptainModal()
	tt.Frame()

	// 3. Collapsing and expanding Captains in Hybrid mode.
	st.Navigate(state.Route{Kind: state.RouteNew})
	tt.Frame()
	if err := tt.Click("Captains"); err != nil {
		t.Fatalf("failed to collapse Captains section: %v", err)
	}
	if !st.Sidebar.CollapsedGroups["captains"] {
		t.Fatal("expected captains group to be marked collapsed")
	}
	if tt.HasText("Release Captain") {
		t.Fatal("expected captain rows hidden while Captains section is collapsed")
	}
	if err := tt.Click("Captains"); err != nil {
		t.Fatalf("failed to expand Captains section: %v", err)
	}
	if st.Sidebar.CollapsedGroups["captains"] {
		t.Fatal("expected captains group to be expanded after second click")
	}
	if !tt.HasText("Release Captain") {
		t.Fatal("expected captain rows visible after re-expanding Captains section")
	}

	// 4. Split mode switching works seamlessly alongside Hybrid mode.
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.Sidebar.Mode = state.SidebarSplit
	st.Sidebar.ActiveSplitTab = state.SplitTabThreads
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if tt.HasText("Release Captain") {
		t.Fatal("did not expect captains in Split mode Threads tab")
	}
	if !tt.HasText("Pinned workstream") {
		t.Fatalf("expected regular threads in Split mode Threads tab; texts=%q", tt.Texts())
	}

	if err := tt.Click("Captains"); err != nil {
		t.Fatalf("failed to click Captains split tab: %v", err)
	}
	if st.Sidebar.ActiveSplitTab != state.SplitTabCaptains {
		t.Fatalf("expected ActiveSplitTab=SplitTabCaptains, got %q", st.Sidebar.ActiveSplitTab)
	}
	if !tt.HasText("Release Captain") || !tt.HasText("1 crew") {
		t.Fatalf("expected captains and crew badge in Split mode Captains tab; texts=%q", tt.Texts())
	}

	// Switching back to Hybrid restores both Captains and Threads together.
	st.Sidebar.Mode = state.SidebarHybrid
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if !tt.HasText("Captains") || !tt.HasText("Release Captain") || !tt.HasText("Pinned workstream") {
		t.Fatalf("expected both captains and threads after switching back to Hybrid; texts=%q", tt.Texts())
	}
}

func TestNovaChromeSurfaceLadderAndFooterFitAt240(t *testing.T) {
	st := seedTestState()
	st.Sidebar.Open = true
	st.Sidebar.Width = theme.SidebarDefaultWidth
	// Add a pinned tab and normal tab to exercise both tab treatments.
	st.Tabs[0].Pinned = true
	st.NewTab(state.Route{Kind: state.RouteThreads})

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1280, 800)

	// Verify exact Glitched Light sidebar/chrome (#f3f3f5) in outer frame.
	lightImg := tt.Image()
	chromePx := lightImg.RGBAAt(2, 2)
	if chromePx.R != 0xF3 || chromePx.G != 0xF3 || chromePx.B != 0xF5 {
		t.Fatalf("expected Light bg-chrome #F3F3F5 at (2,2), got #%02X%02X%02X", chromePx.R, chromePx.G, chromePx.B)
	}
	// Right 8px margin outside MainPanel must also be bg-chrome.
	rightMarginPx := lightImg.RGBAAt(1277, 400)
	if rightMarginPx.R != 0xF3 || rightMarginPx.G != 0xF3 || rightMarginPx.B != 0xF5 {
		t.Fatalf("expected Light bg-chrome #F3F3F5 in right margin, got #%02X%02X%02X", rightMarginPx.R, rightMarginPx.G, rightMarginPx.B)
	}
	// Sidebar footer Settings button must fit completely within 240px width.
	settingsRect, ok := tt.Find("Settings (⌘,)")
	if !ok {
		t.Fatalf("could not find sidebar footer Settings button; texts=%q", tt.Texts())
	}
	if settingsRect.X+settingsRect.W > theme.SidebarDefaultWidth {
		t.Fatalf("sidebar footer Settings button clips past 240px: right=%.1f", settingsRect.X+settingsRect.W)
	}

	// Verify exact Glitched Dark sidebar/chrome (#0a0a0c) in outer frame.
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	darkChromePx := darkImg.RGBAAt(2, 2)
	if darkChromePx.R != 0x0A || darkChromePx.G != 0x0A || darkChromePx.B != 0x0C {
		t.Fatalf("expected Dark bg-chrome #0A0A0C at (2,2), got #%02X%02X%02X", darkChromePx.R, darkChromePx.G, darkChromePx.B)
	}

	// Verify st.Accent updates active theme accent on every frame.
	var seenAccent s.Color
	st.Accent = "Teal"
	st.Touch(state.DomainTheme)
	ttAccent := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
		ui.Dynamic(func() {
			_ = st.Track(state.DomainTheme)
			seenAccent = theme.Current().Accent
		})
	}, 1280, 800)
	ttAccent.Frame()
	if seenAccent != theme.AccentByName("Teal") {
		t.Fatalf("expected active theme Accent=Teal (%v), got %v", theme.AccentByName("Teal"), seenAccent)
	}
}

type projectMoveMockBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	updates []protocol.ThreadUpdateParams
}

func (m *projectMoveMockBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updates = append(m.updates, p)
	th := protocol.Thread{
		ID:     p.ID,
		Title:  "Native shell foundation",
		Status: protocol.ThreadStatusWorking,
		Pinned: true,
	}
	if p.ProjectID != nil {
		th.ProjectID = *p.ProjectID
	}
	if p.WorktreeMode != nil {
		th.WorktreeMode = *p.WorktreeMode
	}
	if p.BaseBranch != nil {
		th.Branch = *p.BaseBranch
	}
	return th, nil
}

func TestSidebarThreadContextMenuMoveToProject(t *testing.T) {
	mb := &projectMoveMockBackend{}
	st := seedTestState()
	st.Backend = mb
	st.Projects = append(st.Projects, protocol.Project{
		ID:            "proj-2",
		Name:          "backend-api",
		RootPath:      "/Users/dev/backend-api",
		DefaultBranch: "main",
	})

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1280, 800)

	// 1. Right-click thread row and move to backend-api in New worktree mode.
	if err := tt.RightClick("Native shell foundation"); err != nil {
		t.Fatalf("right-click sidebar thread failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Move to Project", "backend-api", "New worktree"); err != nil {
		t.Fatalf("choose Move to Project -> backend-api -> New worktree failed: %v", err)
	}
	if len(mb.updates) != 1 {
		t.Fatalf("expected 1 UpdateThread call, got %d", len(mb.updates))
	}
	u0 := mb.updates[0]
	if u0.ID != "th-1" || u0.ProjectID == nil || *u0.ProjectID != "proj-2" || u0.WorktreeMode == nil || *u0.WorktreeMode != "worktree" {
		t.Fatalf("unexpected UpdateThread params: %+v", u0)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.ProjectID != "proj-2" || th.WorktreeMode != "worktree" {
		t.Fatalf("expected th-1 updated in AppState, got %+v (ok=%v)", th, ok)
	}

	// 2. Right-click again and move to Scratch (no project).
	tt.Frame()
	if err := tt.RightClick("Native shell foundation"); err != nil {
		t.Fatalf("second right-click sidebar thread failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Move to Project", "Scratch (no project)"); err != nil {
		t.Fatalf("choose Move to Project -> Scratch (no project) failed: %v", err)
	}
	if len(mb.updates) != 2 {
		t.Fatalf("expected 2 UpdateThread calls, got %d", len(mb.updates))
	}
	u1 := mb.updates[1]
	if u1.ProjectID == nil || *u1.ProjectID != "" || u1.WorktreeMode == nil || *u1.WorktreeMode != "scratch" {
		t.Fatalf("unexpected Scratch UpdateThread params: %+v", u1)
	}
	if th, ok := st.FindThread("th-1"); !ok || th.ProjectID != "" || th.WorktreeMode != "scratch" {
		t.Fatalf("expected th-1 moved to Scratch in AppState, got %+v (ok=%v)", th, ok)
	}
}

type hostMoveMockBackend struct {
	state.BaseBackend
	mu        sync.Mutex
	moveCalls []protocol.ThreadMoveHostParams
}

func (m *hostMoveMockBackend) Call(_ context.Context, method string, params any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if method == protocol.MethodThreadMoveHost {
		if p, ok := params.(protocol.ThreadMoveHostParams); ok {
			m.moveCalls = append(m.moveCalls, p)
			if out, ok := result.(*protocol.ThreadMoveHostResult); ok {
				*out = protocol.ThreadMoveHostResult{
					SourceThreadID: p.ThreadID,
					TargetHostID:   p.TargetHostID,
					PatchApplied:   true,
					Warnings:       []string{"untracked binary skipped"},
					TargetThread: protocol.Thread{
						ID:     "th-moved-boat",
						Kind:   protocol.ThreadKindThread,
						HostID: p.TargetHostID,
						Title:  "Native shell foundation",
						Status: protocol.ThreadStatusIdle,
					},
				}
			}
		}
	}
	return nil
}

func TestSidebarMachinesSettingsHostBadgeAndMoveHost(t *testing.T) {
	// 1. Verify SettingsCatalog "devices" entry updated to "Machines & sandboxes".
	foundDevices := false
	for _, sec := range shell.SettingsCatalog() {
		if sec.Slug == "devices" {
			foundDevices = true
			if sec.Title != "Machines & sandboxes" {
				t.Fatalf("expected devices section title 'Machines & sandboxes', got %q", sec.Title)
			}
			allKeywords := ""
			for _, r := range sec.Rows {
				allKeywords += " " + r.Keywords
			}
			for _, kw := range []string{"machines", "tailscale", "boat", "docker"} {
				if !strings.Contains(allKeywords, kw) {
					t.Fatalf("expected keyword %q in devices settings catalog rows, got %q", kw, allKeywords)
				}
			}
		}
	}
	if !foundDevices {
		t.Fatalf("expected devices section in SettingsCatalog")
	}

	// 2. Verify remote host badge on sidebar thread row + Move to Machine / Sandbox context menu.
	mb := &hostMoveMockBackend{}
	st := seedTestState()
	st.Backend = mb
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "host-boat-1", Name: "boat-api", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb-1"}, Enabled: true},
	}
	st.Threads = append(st.Threads, protocol.Thread{
		ID:        "th-boat-row",
		Kind:      protocol.ThreadKindThread,
		HostID:    "host-boat-1",
		Title:     "Sandbox build check",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: time.Now(),
	})

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)

	if !tt.HasText("boat-api") {
		t.Fatalf("expected subtle host badge 'boat-api' on remote sidebar thread row; texts=%q", tt.Texts())
	}
	for _, step := range []struct {
		vm    string
		conn  protocol.HostStatus
		label string
	}{
		{"stopped", protocol.HostStatusStopped, "Sleeping"},
		{"stopped", protocol.HostStatusConnecting, "Waking"},
		{"running", protocol.HostStatusOnline, "Awake"},
	} {
		st.Hosts[1].Status = step.conn
		st.Hosts[1].Sandbox.SandboxState = step.vm
		st.Touch(state.DomainData)
		tt.Frame()
		if !tt.HasText(step.label) {
			t.Fatalf("missing live Boat sidebar status %q: %q", step.label, tt.Texts())
		}
	}

	if err := tt.RightClick("Native shell foundation"); err != nil {
		t.Fatalf("right-click sidebar thread failed: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Move to Machine / Sandbox", "boat-api"); err != nil {
		t.Fatalf("choose Move to Machine / Sandbox -> boat-api failed: %v", err)
	}
	if len(mb.moveCalls) != 1 {
		t.Fatalf("expected 1 thread.moveHost call, got %d", len(mb.moveCalls))
	}
	mc := mb.moveCalls[0]
	if mc.ThreadID != "th-1" || mc.TargetHostID != "host-boat-1" || !mc.ArchiveSource || !mc.IncludeDirtyPatch {
		t.Fatalf("unexpected thread.moveHost params: %+v", mc)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "th-moved-boat" {
		t.Fatalf("expected target thread th-moved-boat opened, got route=%+v", st.ActiveRoute())
	}
	foundToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && strings.Contains(toast.Body, "boat-api") && strings.Contains(toast.Body, "untracked binary skipped") {
			foundToast = true
			break
		}
	}
	if !foundToast {
		t.Fatalf("expected success toast with patch warning, got %+v", st.Toasts)
	}
}

func TestTopBarHubPillLocalAndRemoteVPS(t *testing.T) {
	st := seedTestState()
	st.Navigate(state.Route{Kind: state.RouteNew})

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)

	// 1. Local hub connected: shows "Local" pill; clicking navigates to Settings -> devices.
	if !tt.HasText("Local") {
		t.Fatalf("expected Local top-bar pill; texts=%q", tt.Texts())
	}
	if err := tt.Click("Local"); err != nil {
		t.Fatalf("click Local hub pill failed: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteSettings || got.Section != "devices" {
		t.Fatalf("expected RouteSettings/devices after clicking Local pill, got %+v", got)
	}

	// 2. Remote VPS hub connected: shows "VPS · prod-vps" and navigates on click.
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.ActiveHub = state.HubProfileView{
		ID:       "hub-vps-1",
		Name:     "prod-vps",
		Kind:     "remote",
		Address:  "https://vps.tailnet:3773",
		Hostname: "vps-01",
		Active:   true,
	}
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	tt.Frame()
	if !tt.HasText("VPS · prod-vps") {
		t.Fatalf("expected 'VPS · prod-vps' pill; texts=%q", tt.Texts())
	}
	if err := tt.Click("VPS · prod-vps"); err != nil {
		t.Fatalf("click VPS pill failed: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteSettings || got.Section != "devices" {
		t.Fatalf("expected RouteSettings/devices after clicking VPS pill, got %+v", got)
	}

	// 3. HubSwitching state: displays "Switching…".
	st.HubSwitching = true
	st.Touch(state.DomainConnection)
	tt.Frame()
	if !tt.HasText("Switching…") {
		t.Fatalf("expected 'Switching…' pill during hub switch; texts=%q", tt.Texts())
	}
	st.HubSwitching = false

	// 4. Disconnected remote VPS hub: shows "VPS Offline · prod-vps" and navigates back to devices on click.
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.Connection = state.ConnDisconnected
	st.ConnectionError = "dial tcp timeout"
	st.Touch(state.DomainConnection)
	tt.Frame()
	if !tt.HasText("VPS Offline · prod-vps") {
		t.Fatalf("expected 'VPS Offline · prod-vps' pill; texts=%q", tt.Texts())
	}
	if err := tt.Click("VPS Offline · prod-vps"); err != nil {
		t.Fatalf("click VPS Offline pill failed: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteSettings || got.Section != "devices" {
		t.Fatalf("expected RouteSettings/devices after clicking VPS Offline pill, got %+v", got)
	}
}

type captainCreateMockBackend struct {
	state.BaseBackend
	mu                     sync.Mutex
	calls                  []recordedCall
	updateSettings         []protocol.AppPreferences
	captainCreateErr       error
	cloneErr               error
	sandboxCreateRemaining time.Duration
	seq                    int
}

func (b *captainCreateMockBackend) Call(ctx context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, recordedCall{Method: method, Params: params})
	if method == protocol.MethodSandboxCreate {
		if dl, ok := ctx.Deadline(); ok {
			b.sandboxCreateRemaining = time.Until(dl)
		}
		b.seq++
		if out, ok := result.(*protocol.SandboxCreateResult); ok {
			p, _ := params.(protocol.SandboxCreateParams)
			hostID := fmt.Sprintf("host-cap-sb-%s-%d", p.ProviderID, b.seq)
			*out = protocol.SandboxCreateResult{
				Sandbox: protocol.SandboxInstance{
					ID:         fmt.Sprintf("sb-cap-%d", b.seq),
					ProviderID: p.ProviderID,
					HostID:     hostID,
					Name:       p.Name,
					State:      "running",
				},
				Host: &protocol.Host{
					ID:   hostID,
					Name: p.Name,
					Kind: protocol.HostKindSandbox,
				},
			}
		}
		return nil
	}
	if method == protocol.MethodProjectClone {
		if b.cloneErr != nil {
			return b.cloneErr
		}
		if out, ok := result.(*protocol.ProjectCloneResult); ok {
			p, _ := params.(protocol.ProjectCloneParams)
			*out = protocol.ProjectCloneResult{
				Path: "/workspace/glitched-nova",
				Checkout: protocol.CheckoutInfo{
					Path:          "/workspace/glitched-nova",
					RemoteURL:     p.RemoteURL,
					Branch:        "main",
					DefaultBranch: "main",
				},
			}
		}
		return nil
	}
	if method == protocol.MethodProjectCreate {
		if out, ok := result.(*protocol.Project); ok {
			p, _ := params.(protocol.ProjectCreateParams)
			*out = protocol.Project{
				ID:            "proj-remote-1",
				HostID:        p.HostID,
				Name:          p.Name,
				RootPath:      p.RootPath,
				DefaultBranch: p.DefaultBranch,
			}
		}
		return nil
	}
	if method == protocol.MethodCaptainCreate {
		if b.captainCreateErr != nil {
			return b.captainCreateErr
		}
		b.seq++
		if out, ok := result.(*protocol.Thread); ok {
			p, _ := params.(protocol.CaptainCreateParams)
			*out = protocol.Thread{
				ID:             fmt.Sprintf("cap-daemon-%d", b.seq),
				Kind:           protocol.ThreadKindCaptain,
				Title:          p.Title,
				HostID:         p.HostID,
				ProjectID:      p.ProjectID,
				WorktreeMode:   p.WorktreeMode,
				Branch:         p.Branch,
				ProviderID:     p.ProviderID,
				ModelID:        p.ModelID,
				Effort:         p.Effort,
				Speed:          p.Speed,
				PermissionMode: p.PermissionMode,
				Status:         protocol.ThreadStatusWorking,
			}
		}
	}
	return nil
}

func (b *captainCreateMockBackend) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updateSettings = append(b.updateSettings, prefs)
	return prefs, nil
}

func TestNewCaptainModalLaunchAndPickers(t *testing.T) {
	mb := &captainCreateMockBackend{}
	st := seedTestState()
	st.Backend = mb
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova", DefaultBranch: "main"},
		{ID: "proj-sb-1", HostID: "host-sb-1", Name: "sandbox-repo", RootPath: "/workspace/sandbox-repo", DefaultBranch: "main"},
		{ID: "proj-remote-1", HostID: "host-vps-1", Name: "remote-api", RootPath: "/srv/repos/remote-api", DefaultBranch: "release"},
	}
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, Status: protocol.HostStatusOnline, IsLocal: true},
		{ID: "host-sb-1", Name: "Boat Sandbox", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64"},
		{ID: "host-vps-1", Name: "Prod VPS", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64"},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}},
			},
		},
		{
			ID: "codex", Name: "Codex CLI", Available: true, Authenticated: true, DefaultModel: "gpt-5-codex",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
			},
		},
	})
	// Keep global DefaultPermissions as Supervised to verify Captains independently run with Full access.
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	st.Navigate(state.Route{Kind: state.RouteIssues})

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1440, 1000)

	// 1. Open New Captain directly from sidebar "+" over RouteIssues without navigating away.
	if err := tt.Click("New Captain"); err != nil {
		t.Fatalf("click sidebar New Captain (+): %v", err)
	}
	tt.Frame()
	if !st.ShowNewCaptainModal {
		t.Fatal("expected st.ShowNewCaptainModal == true")
	}
	if st.ActiveRoute().Kind != state.RouteIssues {
		t.Fatalf("expected ActiveRoute to stay RouteIssues, got %+v", st.ActiveRoute())
	}

	// Verify compact frosted dialog shows Model, Host, Project, Run on, Branch, and local sandbox note — with NO Access picker.
	const localSandboxNote = "Captains run with full autonomous access. We recommend a sandbox."
	for _, want := range []string{
		"New Captain",
		"Starts automatically with your Captain prompt.",
		"Claude Opus 4.6",
		"glitched-nova",
		"New Worktree",
		"from main",
		localSandboxNote,
		"Launch Captain",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in compact New Captain modal; texts=%q", want, tt.Texts())
		}
	}
	for _, forbid := range []string{
		"Full access",
		"Ask for approval",
		"Approve for me",
		"Captain Setup",
		"Promote Thread",
		"Plan only",
		"Role & responsibilities...",
		"Where it runs",
		"Project & Workspace",
	} {
		if tt.HasText(forbid) {
			t.Fatalf("did not expect %q in compact New Captain modal; texts=%q", forbid, tt.Texts())
		}
	}
	if _, hasAccessBtn := tt.Find("Permissions: Full access"); hasAccessBtn {
		t.Fatal("expected NO Access picker button in New Captain modal")
	}

	// 2. Host picker hides individual HostKindSandbox instances ("Boat Sandbox") and keeps paired remote machines ("Prod VPS").
	// Switching Host to a non-local machine hides the local sandbox recommendation note; switching back to local restores it.
	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("click Host picker pill: %v", err)
	}
	if tt.HasText("Boat Sandbox") || slices.Contains(tt.Texts(), "Sandboxes") {
		t.Fatalf("expected individual sandbox host hidden in Captain modal host picker; texts=%q", tt.Texts())
	}
	if !tt.HasText("Prod VPS") || !tt.HasText("Manage Sandboxes") {
		t.Fatalf("expected Prod VPS and Manage Sandboxes in Captain modal host picker; texts=%q", tt.Texts())
	}
	if err := choosePopoverMenuItem(tt, "Prod VPS"); err != nil {
		t.Fatalf("choose Prod VPS host: %v", err)
	}
	tt.Frame()
	if tt.HasText(localSandboxNote) {
		t.Fatalf("expected local sandbox note hidden when remote host selected; texts=%q", tt.Texts())
	}
	if err := tt.Click("Host: Prod VPS"); err != nil {
		t.Fatalf("re-open Host picker pill: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "This machine"); err != nil {
		t.Fatalf("choose This machine host: %v", err)
	}
	tt.Frame()
	if !tt.HasText(localSandboxNote) {
		t.Fatalf("expected local sandbox note visible again when local host selected; texts=%q", tt.Texts())
	}

	// 3. Open reused 2-pane Model Picker popover inside DialogBase: switch labs, toggle Fast, adjust Effort slider.
	if err := tt.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatalf("click Model picker pill: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"Anthropic", "OpenAI", "Claude Opus 4.6", "Effort", "Faster", "Smarter", "Fast", "Superfast"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Model Picker popover; texts=%q", want, tt.Texts())
		}
	}
	if err := tt.Click("OpenAI"); err != nil {
		t.Fatalf("click OpenAI family: %v", err)
	}
	tt.Frame()
	if err := tt.Click("GPT-5 Codex"); err != nil {
		t.Fatalf("click GPT-5 Codex: %v", err)
	}
	tt.Frame()
	if _, hasFast := tt.Find("Fast"); hasFast {
		t.Fatalf("expected Fast toggle hidden for model without speeds; texts=%q", tt.Texts())
	}
	if err := tt.Click("Anthropic"); err != nil {
		t.Fatalf("click Anthropic family: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Claude Opus 4.6"); err != nil {
		t.Fatalf("click Claude Opus 4.6: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Fast"); err != nil {
		t.Fatalf("click Fast speed toggle: %v", err)
	}
	tt.Frame()
	sliderInfo, ok := tt.AccessByRole(ui.RoleSlider, "Effort")
	if !ok {
		t.Fatalf("expected Glitched Effort slider inside Model Picker popover; texts=%q", tt.Texts())
	}
	sr := sliderInfo.Bounds
	tt.ClickAt(ui.Point{X: sr.X + 10 + (sr.W-20)*2/3, Y: sr.Y + sr.H/2})
	tt.Frame()
	// Escape dismisses Model Picker popover while keeping New Captain dialog open.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !st.ShowNewCaptainModal {
		t.Fatal("expected New Captain modal to remain open after dismissing Model Picker popover")
	}

	// 4. Switch Run on to Current Checkout and submit Launch Captain -> always submits PermissionFullAccess without mutating global prefs.
	if err := tt.Click("Run on: New Worktree"); err != nil {
		t.Fatalf("click Run on pill: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Current Checkout"); err != nil {
		t.Fatalf("click Current Checkout: %v", err)
	}
	tt.Frame()
	if _, ok := tt.AccessNamed("Branch: main"); !ok {
		t.Fatalf("expected read-only checkout branch chip; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Base branch: main"); ok {
		t.Fatal("expected no base-branch picker in Current Checkout mode")
	}

	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	var createCalls []recordedCall
	for _, call := range mb.calls {
		if call.Method == protocol.MethodCaptainCreate {
			createCalls = append(createCalls, call)
		}
	}
	if len(createCalls) != 1 {
		t.Fatalf("expected 1 captain.create RPC call, got %+v", mb.calls)
	}
	gotParams, ok := createCalls[0].Params.(protocol.CaptainCreateParams)
	if !ok {
		t.Fatalf("expected CaptainCreateParams, got %T", createCalls[0].Params)
	}
	if gotParams.ProjectID != "proj-1" || gotParams.WorktreeMode != "checkout" || gotParams.Branch != "main" ||
		gotParams.ProviderID != "claude" || gotParams.ModelID != "claude-opus-4-6" ||
		gotParams.Effort != protocol.EffortHigh || gotParams.Speed != protocol.ModelSpeedFast ||
		gotParams.PermissionMode != protocol.PermissionFullAccess || !gotParams.AutoStart {
		t.Fatalf("unexpected CaptainCreateParams: %+v", gotParams)
	}
	if st.Preferences.DefaultPermissions != protocol.PermissionSupervised || len(mb.updateSettings) != 0 {
		t.Fatalf("expected Captain launch not to mutate global prefs; pref=%q calls=%d", st.Preferences.DefaultPermissions, len(mb.updateSettings))
	}
	if st.ShowNewCaptainModal {
		t.Fatal("expected New Captain modal closed after launch")
	}
	route := st.ActiveRoute()
	if route.Kind != state.RouteThread || route.ID != "cap-daemon-1" {
		t.Fatalf("expected direct navigation into new Captain thread cap-daemon-1, got %+v", route)
	}
	if _, found := st.FindThread("cap-daemon-1"); !found {
		t.Fatal("expected created captain upserted into st.Threads and st.Captains")
	}
	foundToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && toast.Title == "Captain created" {
			foundToast = true
			break
		}
	}
	if !foundToast {
		t.Fatalf("expected 'Captain created' success toast, got %+v", st.Toasts)
	}

	// 5. Command Palette ">new captain" opens the global New Captain modal directly.
	tt.Key(ui.Cmd, ui.KeyK)
	st.CommandPalette.Query = ">new captain"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if !tt.HasText("New Captain") {
		t.Fatalf("expected New Captain action in Command Palette; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !st.ShowNewCaptainModal {
		t.Fatal("expected Command Palette New Captain action to set st.ShowNewCaptainModal = true")
	}
}

func TestNewCaptainModalCloudAutoSandboxLaunch(t *testing.T) {
	mb := &captainCreateMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	const localSandboxNote = "Captains run with full autonomous access. We recommend a sandbox."
	if !tt.HasText(localSandboxNote) {
		t.Fatalf("expected local sandbox note on local host; texts=%q", tt.Texts())
	}

	// Switch Host to Cloud -> hides local sandbox note and keeps Model picker populated.
	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu in Captain modal: %v", err)
	}
	if !tt.HasText("Cloud") || !tt.HasText("New boat.dev sandbox") || !tt.HasText("Manage Sandboxes") {
		t.Fatalf("expected Cloud and Manage Sandboxes in Captain modal Host menu; texts=%q", tt.Texts())
	}
	if err := choosePopoverMenuItem(tt, "Cloud"); err != nil {
		t.Fatalf("choose Cloud host in Captain modal: %v", err)
	}
	tt.Frame()

	if tt.HasText(localSandboxNote) {
		t.Fatalf("expected local sandbox note hidden when Cloud host selected; texts=%q", tt.Texts())
	}
	if !tt.HasText("Claude Opus 4.6") {
		t.Fatalf("expected Model picker still populated on Cloud host; texts=%q", tt.Texts())
	}

	// Launch Captain -> calls sandbox.create first, upserts sandbox & host, then captain.create on new host.
	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	var launchCalls []recordedCall
	for _, call := range mb.calls {
		if call.Method == protocol.MethodSandboxCreate || call.Method == protocol.MethodCaptainCreate {
			launchCalls = append(launchCalls, call)
		}
	}
	if len(launchCalls) != 2 || launchCalls[0].Method != protocol.MethodSandboxCreate || launchCalls[1].Method != protocol.MethodCaptainCreate {
		t.Fatalf("expected [sandbox.create, captain.create], got %+v (all=%+v)", launchCalls, mb.calls)
	}
	sbParams, ok := launchCalls[0].Params.(protocol.SandboxCreateParams)
	if !ok || sbParams.ProviderID != protocol.SandboxProviderBoat || !sbParams.Ephemeral {
		t.Fatalf("unexpected SandboxCreateParams: %+v", launchCalls[0].Params)
	}
	capParams, ok := launchCalls[1].Params.(protocol.CaptainCreateParams)
	if !ok || capParams.HostID != "host-cap-sb-boat-1" || capParams.ProjectID != "proj-remote-1" || capParams.WorktreeMode != "checkout" {
		t.Fatalf("unexpected CaptainCreateParams for cloud launch: %+v", launchCalls[1].Params)
	}
	if _, ok := st.HostByID("host-cap-sb-boat-1"); !ok || len(st.Sandboxes) != 1 {
		t.Fatalf("expected sandbox and host upserted in AppState; hosts=%+v sandboxes=%+v", st.Hosts, st.Sandboxes)
	}
}

func TestNewCaptainModalCloudFailureCleansUpOrphanSandbox(t *testing.T) {
	mb := &captainCreateMockBackend{captainCreateErr: fmt.Errorf("captain boot failed")}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Cloud"); err != nil {
		t.Fatalf("choose Cloud: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	if mb.sandboxCreateRemaining < 3*time.Minute || mb.sandboxCreateRemaining > 4*time.Minute+5*time.Second {
		t.Fatalf("expected ~4m provisioning timeout on cloud captain sandbox.create, got %v", mb.sandboxCreateRemaining)
	}
	var delCalls []protocol.SandboxActionParams
	for _, call := range mb.calls {
		if call.Method == protocol.MethodSandboxDelete {
			if p, ok := call.Params.(protocol.SandboxActionParams); ok {
				delCalls = append(delCalls, p)
			}
		}
	}
	if len(delCalls) != 1 {
		t.Fatalf("expected 1 sandbox.delete orphan cleanup call, got %d (%+v)", len(delCalls), mb.calls)
	}
	if delCalls[0].ProviderID != protocol.SandboxProviderBoat || delCalls[0].SandboxID != "sb-cap-1" || delCalls[0].HostID != "host-cap-sb-boat-1" {
		t.Fatalf("unexpected orphan cleanup params: %+v", delCalls[0])
	}
	if len(st.Sandboxes) != 0 {
		t.Fatalf("expected failed cloud captain not to upsert sandbox into AppState, got %+v", st.Sandboxes)
	}
	if _, exists := st.HostByID("host-cap-sb-boat-1"); exists {
		t.Fatalf("expected failed cloud captain not to upsert sandbox host into AppState, got %+v", st.Hosts)
	}
}

func TestNewCaptainModalCloudCloneFailureSurfacesGitError(t *testing.T) {
	const gitErr = "git clone --branch master git@github.com:Ayvu-io/ayvu.git /tmp/clones/ayvu (exit 128): fatal: could not read Username for 'https://github.com': terminal prompts disabled"
	mb := &captainCreateMockBackend{cloneErr: fmt.Errorf("%s", gitErr)}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "ayvu",
			RootPath:      "/tmp/ayvu",
			RepoIdentity:  "git@github.com:Ayvu-io/ayvu.git",
			DefaultBranch: "master",
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)
	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Cloud"); err != nil {
		t.Fatalf("choose Cloud: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	if len(st.PendingLaunches) != 1 {
		t.Fatalf("expected one pending launch, got %d", len(st.PendingLaunches))
	}
	var pl *state.PendingLaunch
	for _, v := range st.PendingLaunches {
		pl = v
	}
	if !pl.Failed {
		t.Fatalf("expected failed launch, got %+v", pl)
	}
	if !strings.Contains(pl.Error, "could not read Username") {
		t.Errorf("PendingLaunch.Error = %q, want the git error", pl.Error)
	}
	idx := slices.IndexFunc(pl.Steps, func(s state.LaunchStep) bool { return s.Key == "clone_repo" })
	if idx < 0 {
		t.Fatalf("missing clone_repo step: %+v", pl.Steps)
	}
	if step := pl.Steps[idx]; step.Status != state.LaunchStepError || !strings.Contains(step.Error, "could not read Username") {
		t.Errorf("clone_repo step = %+v, want error status with the git error", step)
	}
	if hint := state.ErrorRecoveryHint(pl.Error); strings.Contains(hint, "Sandbox or host could not be reached") {
		t.Errorf("ErrorRecoveryHint(%q) = %q, must not blame sandbox reachability", pl.Error, hint)
	}
}

func TestNewCaptainModalCloudSupportsGeminiClaudeAndCodex(t *testing.T) {
	mb := &captainCreateMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Preferences.DefaultProviderID = "antigravity"
	st.Preferences.DefaultModelID = "gemini-3-pro"
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, DefaultModel: "gemini-3-pro",
			Models: []protocol.ModelInfo{{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", Enabled: true}},
		},
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	if !tt.HasText("Gemini 3 Pro") {
		t.Fatalf("expected New Captain modal on Local to default to Gemini 3 Pro; texts=%q", tt.Texts())
	}

	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Docker"); err != nil {
		t.Fatalf("choose Docker: %v", err)
	}
	tt.Frame()

	if _, ok := tt.Find("Host: Docker"); !ok {
		t.Fatalf("expected Host: Docker pill in New Captain modal; texts=%q", tt.Texts())
	}
	if !tt.HasText("Gemini 3 Pro") {
		t.Fatalf("expected Docker New Captain modal to keep Gemini 3 Pro selectable; texts=%q", tt.Texts())
	}

	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	var capParams protocol.CaptainCreateParams
	foundCap := false
	for _, call := range mb.calls {
		if call.Method == protocol.MethodCaptainCreate {
			if p, ok := call.Params.(protocol.CaptainCreateParams); ok {
				capParams = p
				foundCap = true
			}
		}
	}
	if !foundCap {
		t.Fatalf("expected captain.create call, got %+v", mb.calls)
	}
	if capParams.ProviderID != "antigravity" || capParams.ModelID != "gemini-3-pro" {
		t.Fatalf("expected Docker CaptainCreate with antigravity/gemini-3-pro, got %+v", capParams)
	}
}

func TestNewCaptainModalRequiresProjectAndHidesScratch(t *testing.T) {
	// 1. With 0 projects: hides "No project (Scratch)" and "Scratch workspace", shows
	//    inline helper banner + "+ Add project…", disables Launch Captain, and selecting
	//    a newly added project enables launch.
	mb := &captainCreateMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	if tt.HasText("A project is required to launch a Captain.") {
		t.Fatalf("did not expect redundant project-required banner in New Captain modal; texts=%q", tt.Texts())
	}
	if tt.HasText("No project (Scratch)") || tt.HasText("Scratch workspace") {
		t.Fatalf("expected no scratch copy in New Captain modal; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Project: Select project…"); !ok {
		t.Fatalf("expected Project: Select project… pill when 0 projects exist; texts=%q", tt.Texts())
	}

	// Launch Captain is disabled when 0 projects exist and clicking it does not invoke captain.create.
	launchInfo, ok := tt.AccessByRole(ui.RoleButton, "Launch Captain")
	if !ok {
		t.Fatalf("expected Launch Captain button in New Captain modal; texts=%q", tt.Texts())
	}
	if !launchInfo.Disabled {
		t.Fatalf("expected Launch Captain button disabled when 0 projects exist, got %+v", launchInfo)
	}
	_ = tt.Click("Launch Captain")
	tt.Frame()
	if len(mb.calls) != 0 {
		t.Fatalf("expected 0 RPC calls when clicking disabled Launch Captain, got %+v", mb.calls)
	}

	// Opening Project menu must NOT contain "No project (Scratch)", and choosing "+ Add project…"
	// opens AddProjectModal with OnCreated selecting the new project.
	if err := tt.Click("Project: Select project…"); err != nil {
		t.Fatalf("open Project menu: %v", err)
	}
	tt.Frame()
	if tt.HasText("No project (Scratch)") {
		t.Fatalf("expected 'No project (Scratch)' omitted from New Captain Project menu; texts=%q", tt.Texts())
	}
	if err := choosePopoverMenuItem(tt, "+ Add project…"); err != nil {
		t.Fatalf("choose + Add project… from Project menu: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal opened with OnCreated callback, got %+v", st.AddProjectModal)
	}
	newProj := protocol.Project{
		ID:            "proj-local-only",
		Name:          "local-only",
		RootPath:      "/tmp/local-only",
		DefaultBranch: "main",
	}
	st.UpsertProject(newProj)
	onCreated := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	onCreated(newProj)
	tt.Frame()

	launchInfo, ok = tt.AccessByRole(ui.RoleButton, "Launch Captain")
	if !ok || launchInfo.Disabled {
		t.Fatalf("expected Launch Captain enabled after adding project, got ok=%v info=%+v", ok, launchInfo)
	}

	// 2. Switching to Docker sandbox with a project lacking a Git remote URL shows a clear warning toast and blocks launch.
	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Docker"); err != nil {
		t.Fatalf("choose Docker host: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain on Docker without git remote: %v", err)
	}
	tt.Frame()
	for _, call := range mb.calls {
		if call.Method == protocol.MethodSandboxCreate || call.Method == protocol.MethodCaptainCreate {
			t.Fatalf("expected no sandbox.create or captain.create call when launching cloud Captain without Git remote URL, got %+v", mb.calls)
		}
	}
	foundWarn := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastWarning && strings.Contains(toast.Body, "Selected project has no Git remote URL to clone into the sandbox") {
			foundWarn = true
			break
		}
	}
	if !foundWarn {
		t.Fatalf("expected warning toast about missing Git remote URL, got %+v", st.Toasts)
	}

	// 3. Sidebar context menu for a Captain hides "Scratch (no project)" under Move to Project.
	st.CloseNewCaptainModal()
	st.UpsertThread(protocol.Thread{
		ID:           "cap-ctx-1",
		Kind:         protocol.ThreadKindCaptain,
		Title:        "Atlas Captain",
		ProjectID:    newProj.ID,
		WorktreeMode: "worktree",
		UpdatedAt:    time.Now(),
	})
	tt.Frame()
	if err := tt.RightClick("Atlas Captain"); err != nil {
		t.Fatalf("right-click Captain in sidebar: %v", err)
	}
	tt.Frame()
	if err := choosePopoverMenuItem(tt, "Move to Project", "Scratch (no project)"); err == nil {
		t.Fatalf("expected 'Scratch (no project)' hidden in Captain sidebar Move to Project submenu")
	}
}

func TestSidebarErroredCaptainShowsDetailMenuRetryAndDelete(t *testing.T) {
	rec := &recordingBackend{}
	st := state.NewAppState(rec)
	st.Sound.SetMuted(true)
	now := time.Now()

	capErr := protocol.Thread{
		ID:        "cap-err-sb",
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Broken Captain",
		Status:    protocol.ThreadStatusError,
		UpdatedAt: now,
	}
	capEmpty := protocol.Thread{
		ID:        "cap-err-empty",
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Silent Captain",
		Status:    protocol.ThreadStatusError,
		UpdatedAt: now,
	}
	st.UpsertThread(capErr)
	st.UpsertThread(capEmpty)
	st.ThreadErrors[capErr.ID] = "⚠ claude not found in PATH"
	st.ActiveMessages[capErr.ID] = []protocol.Message{
		{ID: "msg-u-1", ThreadID: capErr.ID, Role: protocol.RoleUser, Status: "complete", Text: "Boot captain"},
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	// 1. Errored Captain displays error detail (and fallback when empty).
	if !tt.HasText("Error · claude not found in PATH") {
		t.Fatalf("expected errored Captain row to display compact error detail; texts=%q", tt.Texts())
	}
	if !tt.HasText("Error · Click for options") {
		t.Fatalf("expected errored Captain without detail to show fallback subtitle; texts=%q", tt.Texts())
	}

	// 2. Context menu on errored Captain has Retry and Delete; Retry invokes MethodMessageRetry.
	if err := tt.RightClick("Broken Captain"); err != nil {
		t.Fatalf("right click Broken Captain: %v", err)
	}
	if !tt.HasText("Retry") || !tt.HasText("Delete") {
		t.Fatalf("expected Retry and Delete in errored Captain context menu; texts=%q", tt.Texts())
	}
	if err := choosePopoverMenuItem(tt, "Retry"); err != nil {
		t.Fatalf("choose Retry menu item: %v", err)
	}
	tt.Frame()

	var retried bool
	for _, call := range rec.calls {
		if call.Method == protocol.MethodMessageRetry {
			if p, ok := call.Params.(protocol.MessageRetryParams); ok && p.ThreadID == capErr.ID && p.MessageID == "msg-u-1" {
				retried = true
			}
		}
	}
	if !retried {
		t.Fatalf("expected MethodMessageRetry for Broken Captain, got calls=%+v", rec.calls)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != capErr.ID {
		t.Fatalf("expected Retry to open Broken Captain thread, got %+v", st.ActiveRoute())
	}

	// 3. Inline 1-click Delete icon button on errored Captain removes it and invokes MethodThreadDelete.
	st.OpenOrFocusThread(capEmpty.ID)
	tt.Frame()
	if err := tt.Click("Delete Silent Captain"); err != nil {
		t.Fatalf("click inline Delete Silent Captain button: %v", err)
	}
	tt.Frame()

	var deletedSilent bool
	for _, call := range rec.calls {
		if call.Method == protocol.MethodThreadDelete {
			if p, ok := call.Params.(protocol.IDParams); ok && p.ID == capEmpty.ID {
				deletedSilent = true
			}
		}
	}
	if !deletedSilent {
		t.Fatalf("expected MethodThreadDelete for Silent Captain, got calls=%+v", rec.calls)
	}
	if slices.ContainsFunc(st.Captains, func(th protocol.Thread) bool { return th.ID == capEmpty.ID }) {
		t.Fatalf("expected Silent Captain removed from st.Captains, got %+v", st.Captains)
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected deleting active Captain to navigate to RouteNew, got %+v", st.ActiveRoute())
	}

	// 4. Context menu Delete on a non-errored Captain also works and invokes MethodThreadDelete.
	if err := tt.RightClick("Broken Captain"); err != nil {
		t.Fatalf("right click Broken Captain for Delete: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Delete"); err != nil {
		t.Fatalf("choose Delete menu item: %v", err)
	}
	tt.Frame()

	var deletedBroken bool
	for _, call := range rec.calls {
		if call.Method == protocol.MethodThreadDelete {
			if p, ok := call.Params.(protocol.IDParams); ok && p.ID == capErr.ID {
				deletedBroken = true
			}
		}
	}
	if !deletedBroken {
		t.Fatalf("expected MethodThreadDelete for Broken Captain via menu, got calls=%+v", rec.calls)
	}
	if len(st.Captains) != 0 {
		t.Fatalf("expected all Captains removed after Delete, got %+v", st.Captains)
	}
}

type inspectDuringCaptainCreateBackend struct {
	captainCreateMockBackend
	onCaptainCreate func()
}

func (b *inspectDuringCaptainCreateBackend) Call(ctx context.Context, method string, params any, result any) error {
	if method == protocol.MethodCaptainCreate && b.onCaptainCreate != nil {
		b.onCaptainCreate()
	}
	return b.captainCreateMockBackend.Call(ctx, method, params, result)
}

func TestNewCaptainImmediatePendingChatAndSidebarStepLabel(t *testing.T) {
	var (
		modalOpenDuringRPC bool
		routeDuringRPC     state.Route
		pendingStepDuring  string
	)
	var st *state.AppState
	mb := &inspectDuringCaptainCreateBackend{
		onCaptainCreate: func() {
			modalOpenDuringRPC = st.ShowNewCaptainModal
			routeDuringRPC = st.ActiveRoute()
			pendingStepDuring = st.ActivePendingStepLabel(routeDuringRPC.ID)
		},
	}
	st = state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.OpenNewCaptainModal()

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatalf("click Launch Captain: %v", err)
	}
	tt.Frame()

	// 1. Modal closed and pending Captain chat opened IMMEDIATELY BEFORE captain.create finished.
	if modalOpenDuringRPC {
		t.Fatal("expected NewCaptainModal closed immediately before captain.create RPC ran")
	}
	if routeDuringRPC.Kind != state.RouteThread || !state.IsPendingLaunchID(routeDuringRPC.ID) {
		t.Fatalf("expected active route to be pending launch during RPC, got %+v", routeDuringRPC)
	}
	if pendingStepDuring != "Creating git worktree" {
		t.Fatalf("expected live step 'Creating git worktree' during RPC, got %q", pendingStepDuring)
	}

	// 2. Once captain.create completes, active route swaps seamlessly to the real Captain ID.
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "cap-daemon-1" {
		t.Fatalf("expected seamless swap to cap-daemon-1, got %+v", st.ActiveRoute())
	}
	if st.PendingLaunch(routeDuringRPC.ID) != nil {
		t.Fatal("expected pending launch cleared after completion")
	}

	// 3. Sidebar displays live ActivePendingStepLabel on both pending Captain and pending Thread rows,
	// and deleting a pending row dismisses it without calling daemon thread.delete.
	pendingCapID := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:        pendingCapID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Sandbox Captain",
		HostID:    "cloud:docker",
		HostLabel: "Cloud · Docker",
		Steps: []state.LaunchStep{
			{Key: "sandbox", Label: "Setting up Docker sandbox", Status: state.LaunchStepRunning},
			{Key: "create_thread", Label: "Starting Captain", Status: state.LaunchStepPending},
		},
	})
	pendingThreadID := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:        pendingThreadID,
		Kind:      protocol.ThreadKindThread,
		Title:     "Refactor router",
		HostLabel: "Local Mac",
		Steps: []state.LaunchStep{
			{Key: "create_worktree", Label: "Creating git worktree", Status: state.LaunchStepRunning},
			{Key: "create_thread", Label: "Starting thread", Status: state.LaunchStepPending},
		},
	})
	tt.Frame()

	if !tt.HasText("Setting up Docker sandbox") {
		t.Fatalf("expected sidebar Captain row to display live step subtitle 'Setting up Docker sandbox'; texts=%q", tt.Texts())
	}
	if !tt.HasText("Creating git worktree") {
		t.Fatalf("expected sidebar Thread row to display live step subtitle 'Creating git worktree'; texts=%q", tt.Texts())
	}

	// Delete pending Captain via context menu -> dismisses locally without MethodThreadDelete.
	if err := tt.RightClick("Sandbox Captain"); err != nil {
		t.Fatalf("right click pending Captain: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Delete"); err != nil {
		t.Fatalf("choose Delete on pending Captain: %v", err)
	}
	tt.Frame()

	if st.PendingLaunch(pendingCapID) != nil {
		t.Fatal("expected pending Captain dismissed via sidebar Delete")
	}
	for _, call := range mb.calls {
		if call.Method == protocol.MethodThreadDelete {
			t.Fatalf("did not expect MethodThreadDelete called for pending launch, got calls=%+v", mb.calls)
		}
	}
}

func TestSidebarCaptainAndThreadPendingRequestTitle(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	capThread := protocol.Thread{
		ID:             "cap-ask-1",
		Kind:           protocol.ThreadKindCaptain,
		Title:          "Release Captain",
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	normThread := protocol.Thread{
		ID:             "th-ask-1",
		Kind:           protocol.ThreadKindThread,
		Title:          "Database Migration",
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	st.Captains = []protocol.Thread{capThread}
	st.Threads = []protocol.Thread{capThread, normThread}
	st.ActiveRequests["cap-ask-1"] = []protocol.RuntimeRequest{
		{
			ID:          "req-cap-1",
			ThreadID:    "cap-ask-1",
			Kind:        protocol.RequestKindClarify,
			Status:      protocol.RequestStatusPending,
			Title:       "Approve staging deploy",
			Description: "Confirm deploying release branch to staging.",
			CreatedAt:   now,
		},
	}
	st.ActiveRequests["th-ask-1"] = []protocol.RuntimeRequest{
		{
			ID:        "req-th-1",
			ThreadID:  "th-ask-1",
			Kind:      protocol.RequestKindClarify,
			Status:    protocol.RequestStatusPending,
			Title:     "Select SQLite or Postgres",
			CreatedAt: now,
		},
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	if !tt.HasText("Release Captain") || !tt.HasText("Approve staging deploy") {
		t.Fatalf("expected Captain sidebar row to display pending request title 'Approve staging deploy'; texts=%q", tt.Texts())
	}
	if !tt.HasText("Database Migration") || !tt.HasText("Select SQLite or Postgres") {
		t.Fatalf("expected Thread sidebar row to display pending request title 'Select SQLite or Postgres'; texts=%q", tt.Texts())
	}
}

func TestAddProjectModalLabelsDockerNotCloud(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.OpenAddProjectModal(state.CloudProviderHostID(protocol.SandboxProviderDocker), "url", nil)

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)
	tt.Frame()

	if !tt.HasText("Docker") || !tt.HasText("Add for Docker") {
		t.Fatalf("expected Add Project modal for Docker to show 'Docker' and 'Add for Docker'; texts=%q", tt.Texts())
	}
	if tt.HasText("Add for Cloud") {
		t.Fatalf("expected Add Project modal for Docker not to show 'Add for Cloud'; texts=%q", tt.Texts())
	}
}

func TestSidebarDeleteCaptainPrunesLinkedSandbox(t *testing.T) {
	mb := &captainCreateMockBackend{}
	st := seedTestState()
	st.Backend = mb

	const sbHostID = "sbx_docker_cap-del-1"
	st.Hosts = append(st.Hosts, protocol.Host{
		ID:     sbHostID,
		Name:   "atlas-box",
		Kind:   protocol.HostKindSandbox,
		Status: protocol.HostStatusOnline,
		Sandbox: &protocol.HostSandboxMeta{
			ProviderID:   protocol.SandboxProviderDocker,
			SandboxID:    "sb-cap-del-1",
			SandboxState: "running",
		},
	})
	st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{
		ID:         "sb-cap-del-1",
		ProviderID: protocol.SandboxProviderDocker,
		HostID:     sbHostID,
		Name:       "atlas-box",
		State:      "running",
	})
	capTh := protocol.Thread{
		ID:        "cap-sb-del-1",
		Kind:      protocol.ThreadKindCaptain,
		HostID:    sbHostID,
		Title:     "Atlas Sandbox Captain",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: time.Now(),
	}
	crewTh := protocol.Thread{
		ID:        "crew-sb-del-1",
		Kind:      protocol.ThreadKindThread,
		HostID:    sbHostID,
		CaptainID: capTh.ID,
		Title:     "Atlas Crew",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: time.Now(),
	}
	st.UpsertThread(capTh)
	st.UpsertThread(crewTh)

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)
	tt.Frame()

	if err := tt.RightClick("Atlas Sandbox Captain"); err != nil {
		t.Fatalf("right-click Captain row: %v", err)
	}
	if err := choosePopoverMenuItem(tt, "Delete"); err != nil {
		t.Fatalf("choose Delete in Captain context menu: %v", err)
	}
	tt.Frame()

	if _, ok := st.FindThread(capTh.ID); ok {
		t.Fatalf("expected Captain %s removed from AppState", capTh.ID)
	}
	if _, ok := st.FindThread(crewTh.ID); ok {
		t.Fatalf("expected child crew %s removed from AppState", crewTh.ID)
	}
	if len(st.Sandboxes) != 0 {
		t.Fatalf("expected linked sandbox pruned from AppState, got %+v", st.Sandboxes)
	}
	if _, ok := st.HostByID(sbHostID); ok {
		t.Fatalf("expected linked sandbox host %s pruned from AppState", sbHostID)
	}
	foundToast := false
	for _, toast := range st.Toasts {
		if toast.Title == "Captain and linked sandbox deleted" && toast.Body == "Atlas Sandbox Captain" {
			foundToast = true
			break
		}
	}
	if !foundToast {
		t.Fatalf("expected 'Captain and linked sandbox deleted' toast, got %+v", st.Toasts)
	}
}

func TestSettingsCatalogAndCommandPaletteDriveConsolidation(t *testing.T) {
	// 1. SettingsCatalog excludes skills and mcp and keeps appearance with rich theme keywords.
	foundAppearance := false
	for _, sec := range shell.SettingsCatalog() {
		if sec.Slug == "skills" || sec.Slug == "mcp" {
			t.Fatalf("SettingsCatalog must exclude %q section", sec.Slug)
		}
		if sec.Slug == "appearance" {
			foundAppearance = true
			allKeywords := ""
			for _, r := range sec.Rows {
				allKeywords += " " + strings.ToLower(r.Title+" "+r.Keywords)
			}
			for _, kw := range []string{"themes", "presets", "custom", "colors", "palette"} {
				if !strings.Contains(allKeywords, kw) {
					t.Fatalf("expected keyword %q in appearance SettingsCatalog rows, got %q", kw, allKeywords)
				}
			}
		}
	}
	if !foundAppearance {
		t.Fatal("expected appearance section in SettingsCatalog")
	}

	// The Steer/Queue busy-delivery setting is discoverable via global Settings search.
	foundBusy := false
	for _, sec := range shell.SettingsCatalog() {
		for _, r := range sec.Rows {
			text := strings.ToLower(r.Title + " " + r.Keywords)
			if sec.Slug == "models" && strings.Contains(text, "steer") && strings.Contains(text, "queue") && strings.Contains(text, "busy") {
				foundBusy = true
			}
		}
	}
	if !foundBusy {
		t.Fatal("expected a models SettingsCatalog row for the Steer/Queue busy-delivery setting")
	}

	// 2. Command Palette fast navigation jumps directly to Drive Memory/Skills/MCP and Settings Themes.
	st := seedTestState()
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 820)

	cases := []struct {
		query   string
		click   string
		wantKnd state.RouteKind
		wantSec string
	}{
		{"drive memory", "Drive · Memory", state.RouteDrive, "memory"},
		{"drive skills", "Drive · Skills", state.RouteDrive, "skills"},
		{"drive mcp", "Drive · MCP Servers", state.RouteDrive, "mcp"},
		{"themes", "Themes (Settings → Appearance)", state.RouteSettings, "appearance"},
	}
	for _, tc := range cases {
		st.CommandPalette.Open = true
		st.CommandPalette.Query = tc.query
		st.Touch(state.DomainPalette)
		tt.Frame()
		if err := tt.Click(tc.click); err != nil {
			t.Fatalf("click Command Palette entry %q (query %q): %v; texts=%q", tc.click, tc.query, err, tt.Texts())
		}
		tt.Frame()
		got := st.ActiveRoute()
		if got.Kind != tc.wantKnd || got.Section != tc.wantSec {
			t.Fatalf("Command Palette %q navigated to %+v, want kind=%q section=%q", tc.click, got, tc.wantKnd, tc.wantSec)
		}
	}
}

func TestTabStripDisablesNewTabButtonWhenNewThreadOpen(t *testing.T) {
	st := seedTestState()
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1280, 800)

	// Starts with a single New thread tab: clicking "+" does nothing.
	if len(st.Tabs) != 1 || !st.HasNewThreadTab() {
		t.Fatalf("expected 1 New thread tab initially, got %+v", st.Tabs)
	}
	_ = tt.Click("New Tab (⌘T)")
	if len(st.Tabs) != 1 {
		t.Fatalf("expected New Tab button disabled while New thread tab open, got %d tabs", len(st.Tabs))
	}

	// Replace the New thread tab with a thread route -> "+" becomes enabled and opens one New thread tab.
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "th-cap-1"})
	threadTabID := st.ActiveTabID
	tt.Frame()
	if st.HasNewThreadTab() {
		t.Fatal("expected HasNewThreadTab=false when only thread tab is open")
	}
	if err := tt.Click("New Tab (⌘T)"); err != nil {
		t.Fatalf("click enabled New Tab failed: %v", err)
	}
	if len(st.Tabs) != 2 || !st.HasNewThreadTab() || st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected 2 tabs with active New thread tab, got len=%d route=%+v", len(st.Tabs), st.ActiveRoute())
	}

	// Switching focus back to the thread tab keeps "+" disabled because New thread is still open.
	st.SelectTab(threadTabID)
	tt.Frame()
	_ = tt.Click("New Tab (⌘T)")
	if len(st.Tabs) != 2 {
		t.Fatalf("expected New Tab button to stay disabled while New thread tab exists, got %d tabs", len(st.Tabs))
	}
}

// TestFloatingLayerSitsBetweenContentAndOverlays: what RenderFloating
// builds covers the sidebar and panels, and lies under the palette and
// the toasts, so those take the pointer over it.
func TestFloatingLayerSitsBetweenContentAndOverlays(t *testing.T) {
	st := seedTestState()
	routes := shell.RouteRenderer{
		RenderFloating: func(*state.AppState) {
			ui.Box().Key("test-float").
				Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(1440), s.Height(900)).
				Label("Test float").
				OnClick(func() {})
		},
	}
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 900)
	if err := tt.Click("Start a new thread"); err == nil {
		t.Fatal("a sidebar control took a click the floating layer covers")
	}
	// mygo paints window content under every overlay, so the checks below
	// fail only if the floating layer itself is built as an overlay.
	st.PushToast(state.ToastSuccess, "Saved layout", "All tiles synced locally.")
	tt.Advance(time.Second) // the toast slides in
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatalf("the floating layer covers the toast: %v", err)
	}
	st.CommandPalette.Open = true
	st.Touch(state.DomainPalette)
	tt.Advance(time.Second)
	if err := tt.Click("Jump to Next Needs You"); err != nil {
		t.Fatalf("the floating layer covers the palette: %v", err)
	}
}
