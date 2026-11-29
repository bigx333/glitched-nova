package shell_test

import (
	"image"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/shell"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

func seedTestState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "capy-swarm", RootPath: "/Users/dev/capy-swarm"},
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
		{ID: "org/capy#7", Number: 7, RepoFullName: "org/capy", Title: "feat: native shell", HeadBranch: "feat/shell"},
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
		RenderPane: func(c *ui.Context, tab state.PaneTab, leafID string, active bool) ui.Element {
			p := theme.Current(c)
			return ui.Column(c.Key("test-pane-"+leafID+"-"+tab.ID)).Grow(1).Padding(16).Children(func() {
				ui.Text(c, "PaneBody:"+tab.Title).Bold().TextColor(p.Text)
			})
		},
	}
	view := func(c *ui.Context) {
		shell.RootView(c, st, routes)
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
	tt.Frame()
	if !tt.HasText("Auto-compaction thresholds") {
		t.Fatalf("expected live row-level settings search match; texts=%q", tt.Texts())
	}
	st.Sidebar.SettingsSearch = ""

	// 7. Test sidebar modes (Split Captains, Top Nav, Projects/Folders grouping), Toasts, Banner, Modal
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.Sidebar.Mode = state.SidebarSplit
	st.Sidebar.ActiveSplitTab = state.SplitTabCaptains
	st.Sidebar.NavPosition = state.NavTop
	tt.Frame()
	if !tt.HasText("Release Captain") {
		t.Fatalf("expected Captains list in Split sidebar mode; texts=%q", tt.Texts())
	}
	st.Sidebar.ActiveSplitTab = state.SplitTabThreads
	st.Sidebar.ThreadGrouping = state.GroupProjects
	tt.Frame()
	if !tt.HasText("CAPY-SWARM") {
		t.Fatalf("expected Projects grouping header; texts=%q", tt.Texts())
	}
	st.Sidebar.ThreadGrouping = state.GroupFolders
	tt.Frame()
	if !tt.HasText("CORE UI") {
		t.Fatalf("expected Folders grouping header; texts=%q", tt.Texts())
	}

	// Offline banner + bottom-right toast + modal overlay
	st.Connection = state.ConnReconnecting
	st.PushToast(state.ToastSuccess, "Saved layout", "All tiles synced locally.")
	tt.Frame()
	if !tt.HasText("Reconnecting to local Capy daemon...") || !tt.HasText("Saved layout") {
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
