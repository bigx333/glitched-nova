package pages_test

import (
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/pages"
	"capy/internal/ui/shell"
	"capy/internal/ui/state"
)

func seedPagesTestState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "capy-swarm", RootPath: "/Users/dev/capy-swarm", DefaultBranch: "main"},
		{ID: "proj-2", Name: "docs-site", RootPath: "/Users/dev/docs-site", DefaultBranch: "main"},
	}
	st.Folders = []protocol.Folder{
		{ID: "fld-1", Name: "Core UI"},
		{ID: "fld-2", Name: "Daemon"},
	}
	st.Tags = []protocol.Tag{
		{ID: "tag-1", Name: "ui"},
		{ID: "tag-2", Name: "bug"},
	}
	st.Providers = []protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code CLI", BinaryPath: "/usr/local/bin/claude", Version: "1.4.0", Available: true, Authenticated: true, AccountLabel: "local@dev", DefaultModel: "claude-sonnet-4-5"},
		{ID: "codex", Name: "Codex CLI", BinaryPath: "/usr/local/bin/codex", Version: "0.42.0", Available: true, Authenticated: true, DefaultModel: "gpt-5-codex"},
	}
	st.Models = []protocol.ModelInfo{
		{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true, Favorite: true},
		{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", Code: "CAP-1", ProjectID: "proj-1", FolderID: "fld-1", Title: "Native shell foundation", Status: protocol.ThreadStatusWorking, ProviderID: "claude", ModelID: "claude-sonnet-4-5", Pinned: true, Tags: []string{"ui"}, Branch: "feat/shell", DiffStat: &protocol.DiffStat{Additions: 42, Deletions: 5}, UpdatedAt: now},
		{ID: "th-2", Code: "CAP-2", ProjectID: "proj-1", CaptainID: "cap-1", Title: "Approve database migration", Status: protocol.ThreadStatusWaiting, ProviderID: "codex", ModelID: "gpt-5-codex", NeedsAttention: true, UnreadCount: 2, UpdatedAt: now},
		{ID: "th-3", Code: "CAP-3", ProjectID: "proj-2", FolderID: "fld-2", Title: "Refactor diff parser", Status: protocol.ThreadStatusIdle, Settled: true, UpdatedAt: now},
		{ID: "th-4", Code: "CAP-4", ProjectID: "proj-1", Title: "Archived cleanup", Status: protocol.ThreadStatusIdle, Archived: true, UpdatedAt: now},
	}
	st.Captains = []protocol.Thread{
		{
			ID:        "cap-1",
			Kind:      protocol.ThreadKindCaptain,
			ProjectID: "proj-1",
			Title:     "Release Captain",
			Status:    protocol.ThreadStatusIdle,
			CaptainMeta: &protocol.CaptainMeta{
				Alias:       "release",
				Description: "Coordinates release QA and changelog sweeps",
				AvatarEmoji: "🧭",
				VolumeID:    "vol-cap-1",
			},
			UpdatedAt: now,
		},
	}
	st.IssueStates = []protocol.IssueState{
		{ID: "todo", Name: "Todo", Category: protocol.IssueCategoryUnstarted, Color: "#3B82F6", Position: 0, IsDefault: true},
		{ID: "in_progress", Name: "In Progress", Category: protocol.IssueCategoryStarted, Color: "#F59E0B", Position: 1},
		{ID: "done", Name: "Done", Category: protocol.IssueCategoryCompleted, Color: "#10B981", Position: 2},
	}
	st.IssueLabels = []protocol.IssueLabel{
		{ID: "lbl-1", Name: "frontend", Color: "#6366F1"},
	}
	st.Issues = []protocol.Issue{
		{
			ID:              "iss-1",
			Code:            "CAP-10",
			Number:          10,
			ProjectID:       "proj-1",
			CaptainID:       "cap-1",
			Title:           "Build Kanban drag and drop",
			Description:     "Support dragging issue cards across columns.\n\n- [x] List view\n- [x] Kanban board",
			StateID:         "in_progress",
			Priority:        protocol.IssuePriorityHigh,
			Assignee:        "nelson",
			LabelIDs:        []string{"lbl-1"},
			LinkedThreadIDs: []string{"th-1"},
			LinkedPRURLs:    []string{"https://github.com/org/capy/pull/7"},
			Relations: []protocol.IssueRelation{
				{ID: "rel-1", IssueID: "iss-1", TargetIssueID: "iss-2", TargetCode: "CAP-11", TargetTitle: "Ship native settings", Kind: protocol.IssueRelationBlocks},
			},
			UpdatedAt: now,
		},
		{
			ID:        "iss-2",
			Code:      "CAP-11",
			Number:    11,
			ProjectID: "proj-1",
			Title:     "Ship native settings",
			StateID:   "todo",
			Priority:  protocol.IssuePriorityMedium,
			UpdatedAt: now,
		},
	}
	st.Pulls = []protocol.PullRequest{
		{
			ID:           "org/capy#7",
			ProjectID:    "proj-1",
			RepoFullName: "org/capy",
			Number:       7,
			Title:        "feat: native full-parity pages",
			Body:         "## Summary\n\nAdds Threads, Issues, Pulls, Automations, Drive, Memory, Captains, Explore, and Settings.",
			State:        protocol.PullStateOpen,
			Author:       "nelson",
			HeadBranch:   "feat/pages",
			BaseBranch:   "main",
			Mergeable:    "MERGEABLE",
			Labels:       []string{"ui"},
			Reviewers:    []string{"reviewer"},
			Additions:    320,
			Deletions:    18,
			ChangedFiles: 2,
			Checks: []protocol.PullCheck{
				{Name: "go test -race", Status: "completed", Conclusion: "success"},
				{Name: "mygo vet", Status: "completed", Conclusion: "success"},
			},
			UpdatedAt: now,
		},
	}
	st.Automations = []protocol.Automation{
		{
			ID:            "auto-1",
			Name:          "Daily PR Digest",
			Description:   "Morning pull request summary",
			ProjectID:     "proj-1",
			Prompt:        "Summarize open pull requests",
			CronExpr:      "0 9 * * 1-5",
			Enabled:       true,
			ProviderID:    "claude",
			ModelID:       "claude-sonnet-4-5",
			LastRunStatus: string(protocol.AutomationRunSucceeded),
			UpdatedAt:     now,
		},
	}
	st.AutomationRuns["auto-1"] = []protocol.AutomationRun{
		{ID: "arun-1", AutomationID: "auto-1", ThreadID: "th-1", Trigger: "schedule", Status: protocol.AutomationRunSucceeded, StartedAt: now.Add(-2 * time.Hour)},
	}
	st.DriveVolumes = []protocol.DriveVolume{
		{ID: "vol-user-1", Scope: protocol.DriveScopeUser, Name: "Personal Drive", CurrentVersion: 2, FileCount: 2, TotalBytes: 256, CreatedAt: now, UpdatedAt: now},
		{ID: "vol-cap-1", Scope: protocol.DriveScopeCaptain, Name: "Release Captain Drive", CurrentVersion: 1, FileCount: 1, TotalBytes: 128, CreatedAt: now, UpdatedAt: now},
	}
	st.MemoryTopics = []protocol.MemoryTopic{
		{
			ID:             "mem-1",
			Scope:          protocol.MemoryScopeUser,
			File:           "coding-style.md",
			Title:          "Go & MyGo Coding Style",
			Description:    "Never store transient ui.* values in structs",
			Body:           "## Rules\n\n- Always run `go tool mygo vet`.\n- Keep UI updates on main thread.",
			SourceThreadID: "th-1",
			CreatedAt:      now,
			UpdatedAt:      now,
		},
	}
	st.Skills = []protocol.Skill{
		{
			ID:          "sk-1",
			Name:        "mygo-maintenance",
			Description: "Maintain Go applications using github.com/egoist/mygo",
			Scope:       "project",
			SourcePath:  ".agents/skills/mygo-maintenance/SKILL.md",
			Globs:       []string{"**/*.go"},
			AlwaysApply: true,
			Enabled:     true,
			Content:     "# MyGo Maintenance\n\nKeep transient build values out of structs.",
		},
	}
	st.MCPServers = []protocol.MCPServer{
		{
			ID:        "mcp-1",
			Name:      "Filesystem",
			Scope:     "global",
			Transport: protocol.MCPTransportStdio,
			Command:   "npx",
			Args:      []string{"-y", "@modelcontextprotocol/server-filesystem", "."},
			Enabled:   true,
			Status:    "ready",
			Tools: []protocol.MCPTool{
				{Name: "read_file", Enabled: true, ReadOnly: true},
				{Name: "list_directory", Enabled: true, ReadOnly: true},
			},
		},
	}
	return st
}

func newTestPages() *pages.Pages {
	pg := pages.NewPages()
	pg.CheckPermission = func(p permissionflow.Permission) (permissionflow.Status, error) {
		return permissionflow.Granted, nil
	}
	pg.OpenPermSetting = func(p permissionflow.Permission) error { return nil }
	return pg
}

func assertNonBlankFrame(t *testing.T, label string, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("%s: expected non-empty RGBA image, got %v", label, img)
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
	if diff < 12 {
		t.Fatalf("%s: rendered image looks blank/uniform (diff=%d)", label, diff)
	}
}

func renderBothModes(t *testing.T, tt *ui.Tester, st *state.AppState, label string, wantText string) {
	t.Helper()
	// Light mode
	st.ThemeMode = "light"
	st.DarkMode = false
	tt.SetDark(false)
	tt.Frame()
	if wantText != "" && !tt.HasText(wantText) {
		t.Fatalf("%s (light): missing expected text %q; got %q", label, wantText, tt.Texts())
	}
	lightImg := tt.Image()
	assertNonBlankFrame(t, label+" (light)", lightImg)

	// Dark mode
	st.ThemeMode = "dark"
	st.DarkMode = true
	tt.SetDark(true)
	tt.Frame()
	if wantText != "" && !tt.HasText(wantText) {
		t.Fatalf("%s (dark): missing expected text %q; got %q", label, wantText, tt.Texts())
	}
	darkImg := tt.Image()
	assertNonBlankFrame(t, label+" (dark)", darkImg)
}

func TestAllPagesLightAndDark(t *testing.T) {
	st := seedPagesTestState()
	pg := newTestPages()
	routes := pg.RouteRenderer()

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, routes)
	}, 1440, 900)

	// 1. Threads Directory + Multi-select BulkBar + Grouping
	st.Navigate(state.Route{Kind: state.RouteThreads})
	renderBothModes(t, tt, st, "Threads Directory", "Native shell foundation")
	pg.Threads.Selected["th-1"] = true
	pg.Threads.Grouping = 1
	renderBothModes(t, tt, st, "Threads BulkBar+Projects", "1 selected")
	pg.Threads.Grouping = 2
	tt.Frame()

	// 2. Issues: List View + Slide-in Detail Panel + Kanban Board View
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.ViewMode = 0
	renderBothModes(t, tt, st, "Issues List", "Build Kanban drag and drop")

	pg.Issues.SelectedIssueID = "iss-1"
	renderBothModes(t, tt, st, "Issues Detail Panel", "Issue Detail")

	pg.Issues.ViewMode = 1
	renderBothModes(t, tt, st, "Issues Kanban Board", "In Progress")

	// 3. Pull Requests: List View + Detail (Overview, Guide, Diff + ChatWithCapy)
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID = ""
	renderBothModes(t, tt, st, "Pulls List", "feat: native full-parity pages")

	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/capy#7"})
	renderBothModes(t, tt, st, "Pull Detail Overview", "Squash & Merge")

	pg.Pulls.DetailTab = "guide"
	renderBothModes(t, tt, st, "Pull Detail Guide", "Structured PR Walkthrough")

	pg.Pulls.DetailTab = "diff"
	pg.Pulls.ChatPanelOpen = true
	renderBothModes(t, tt, st, "Pull Detail Diff+Chat", "Changed Files")

	// 4. Automations: List + Templates + AutomationEditor + Run History
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	renderBothModes(t, tt, st, "Automations List", "Dependency Audit")

	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "auto-1"})
	renderBothModes(t, tt, st, "Automation Editor+Runs", "Run History")

	// 5. Drive: Scope switcher + ui.Outline tree + Editor/Markdown + VolumeHistory
	st.Navigate(state.Route{Kind: state.RouteDrive})
	renderBothModes(t, tt, st, "Drive Editor+History", "Volume History")
	pg.Drive.PreviewMode = true
	tt.Frame()

	// 6. Memory: Topic list + Markdown editor + Live preview
	st.Navigate(state.Route{Kind: state.RouteMemory})
	renderBothModes(t, tt, st, "Memory Page", "Go & MyGo Coding Style")

	// 7. Captains & Crew: Roster + Crew tab + Captain Issues tab
	st.Navigate(state.Route{Kind: state.RouteCaptains})
	renderBothModes(t, tt, st, "Captains Crew", "Release Captain")
	pg.Captains.DetailTab = 1
	renderBothModes(t, tt, st, "Captains Issues", "Build Kanban drag and drop")

	// 8. Explore: Skills, MCP Servers, Themes gallery
	st.Navigate(state.Route{Kind: state.RouteExplore})
	pg.Explore.ActiveTab = 0
	renderBothModes(t, tt, st, "Explore Skills", "mygo-maintenance")
	pg.Explore.ActiveTab = 1
	renderBothModes(t, tt, st, "Explore MCP", "STARTER LOCAL MCP TEMPLATES")
	pg.Explore.ActiveTab = 2
	renderBothModes(t, tt, st, "Explore Themes", "Capy Midnight")

	// 9. Settings sections (including General, Appearance, Notifications/permissionflow,
	// Shortcuts, Providers & Models, Projects & Worktrees, MCP, Import, Agent sections,
	// Issue States, and Usage ui/chart dashboard!)
	settingsCases := []struct {
		section string
		want    string
	}{
		{"general", "External editor"},
		{"appearance", "Custom Theme Editor"},
		{"profile", "Display / Git Name"},
		{"notifications", "macOS System Permissions"},
		{"shortcuts", "Toggle Command Palette"},
		{"models", "Claude Code CLI"},
		{"projects", "Linked Local Repositories"},
		{"mcp", "Add Local MCP Server"},
		{"devices", "Keep awake while running"},
		{"import", "Import Local CLI Sessions"},
		{"instructions", "Global Instructions"},
		{"skills", "Discovered Local Skills"},
		{"threads", "Title generation instructions"},
		{"git", "Branch prefix"},
		{"issue-states", "Kanban Workflow States"},
		{"usage", "Daily Token Consumption"},
	}

	for _, sc := range settingsCases {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: sc.section})
		renderBothModes(t, tt, st, "Settings/"+sc.section, sc.want)
	}

	// Verify SettingsSearch highlighting works cleanly without panics
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	st.Sidebar.SettingsSearch = "editor"
	renderBothModes(t, tt, st, "Settings/search-highlight", "Filtering: editor")
}

func TestPagesInteractiveModalsAndFlows(t *testing.T) {
	st := seedPagesTestState()
	pg := newTestPages()
	routes := pg.RouteRenderer()

	tt := ui.NewTester(func(c *ui.Context) {
		shell.RootView(c, st, routes)
	}, 1440, 900)

	// New Issue modal renders cleanly
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.NewModalOpen = true
	tt.Frame()
	if !tt.HasText("Create Issue") {
		t.Fatalf("expected New Issue modal to render; texts=%q", tt.Texts())
	}
	pg.Issues.NewModalOpen = false

	// New PR modal renders cleanly
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.NewModalOpen = true
	tt.Frame()
	if !tt.HasText("Open as Draft PR") {
		t.Fatalf("expected New PR modal to render; texts=%q", tt.Texts())
	}
	pg.Pulls.NewModalOpen = false

	// New Captain / Promote Thread modal renders cleanly
	st.Navigate(state.Route{Kind: state.RouteCaptains})
	pg.Captains.ModalOpen = true
	pg.Captains.ModalMode = 1
	tt.Frame()
	if !tt.HasText("Promote Thread") {
		t.Fatalf("expected Promote Captain modal to render; texts=%q", tt.Texts())
	}
	pg.Captains.ModalOpen = false

	// Drive New File modal + scope switching renders cleanly
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	pg.Drive.NewFileModal = true
	tt.Frame()
	if !tt.HasText("Create File") {
		t.Fatalf("expected New Drive File modal to render; texts=%q", tt.Texts())
	}
	pg.Drive.NewFileModal = false

	// Clicking Check Permissions in Notifications exercises permissionflow hook
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "notifications"})
	tt.Frame()
	if err := tt.Click("Check Permissions"); err != nil {
		t.Fatalf("click Check Permissions: %v", err)
	}
	if !tt.HasText("granted") {
		t.Fatalf("expected granted status after Check Permissions click; texts=%q", tt.Texts())
	}

	// Clicking Test Sound works cleanly (sound is muted in test state)
	if err := tt.Click("Test Sound"); err != nil {
		t.Fatalf("click Test Sound: %v", err)
	}

	// Usage chart hover/keyboard selection renders cleanly
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
	pg.Settings.SelectedDayIdx = 3
	tt.Frame()
	if !tt.HasText("Thu: 410.0K tokens ($1.44)") {
		t.Fatalf("expected selected day summary badge in Usage chart; texts=%q", tt.Texts())
	}
}
