package pages

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
	"github.com/egoist/mygo/ui/markdown"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

type settingsPageState struct {
	Scroll ui.ScrollState

	// Appearance / Custom theme editor
	CustomThemeName   string
	CustomThemeAccent string
	CustomThemeMode   int // 0=Light, 1=Dark

	// Permissions cache (populated lazily or via Refresh to avoid OS calls per frame)
	PermChecked  bool
	PermStatuses map[permissionflow.Permission]permissionflow.Status

	// Shortcuts
	ShortcutSearch   string
	RebindingAction  string
	RebindDraftKeys  string

	// Providers & Models
	CompactThresholdStr string
	ProbingProviders    bool

	// Projects & Worktrees
	SelectedProjectID string
	NewProjectPath    string
	NewProjectName    string
	SetupInstallDraft string
	SetupRunDraft     string
	SetupLoadedProjID string
	EnvVars           map[string][]protocol.EnvVar
	NewEnvKey         string
	NewEnvVal         string
	NewEnvSecret      bool
	Worktrees         []protocol.Worktree

	// MCP Editor
	MCPDraftName      string
	MCPDraftTransport int // 0=stdio, 1=http, 2=sse
	MCPDraftCommand   string
	MCPDraftArgs      string
	MCPDraftURL       string

	// Session Import
	ImportCandidates []protocol.ImportCandidate
	ImportSelected   map[string]bool
	ImportScanning   bool
	ImportRunning    bool
	ImportProgress   float64
	ImportSummary    *protocol.ImportResult

	// Agent / Threads policy
	ArchiveIdleDays string

	// Issue States editor
	NewStateName string
	NewStateCat  int // 0..4
	NewStateHex  string

	// Usage charts selection state
	SelectedDayIdx int
}

func newSettingsPageState() settingsPageState {
	return settingsPageState{
		CustomThemeName:     "My Local Theme",
		CustomThemeAccent:   "#3563EB",
		CompactThresholdStr: "120000",
		ArchiveIdleDays:     "30",
		NewStateHex:         "#6366F1",
		SelectedDayIdx:      -1,
		PermStatuses:        make(map[permissionflow.Permission]permissionflow.Status),
		EnvVars:             make(map[string][]protocol.EnvVar),
		ImportSelected:      make(map[string]bool),
		ImportCandidates: []protocol.ImportCandidate{
			{ID: "imp-claude-1", Source: "claude", SourcePath: "~/.claude/projects/capy/session-01.jsonl", Title: "Refactor local daemon IPC", ProjectPath: "/Users/dev/capy-swarm", MessageCount: 18, UpdatedAt: time.Now().Add(-3 * time.Hour)},
			{ID: "imp-codex-1", Source: "codex", SourcePath: "~/.codex/sessions/2026/rollout-02.jsonl", Title: "Add SQLite FTS5 indexing", ProjectPath: "/Users/dev/capy-swarm", MessageCount: 12, UpdatedAt: time.Now().Add(-26 * time.Hour)},
		},
	}
}

// RenderSettings renders the active local Settings section selected in
// SettingsSidebar, honoring st.Sidebar.SettingsSearch highlight/filter.
func (p *Pages) RenderSettings(c *ui.Context, st *state.AppState, section string) ui.Element {
	pal := theme.Current(c)
	ss := &p.Settings
	if section == "" {
		section = st.Sidebar.ActiveSettingsSection
	}
	if section == "" {
		section = "general"
	}
	searchQuery := strings.TrimSpace(st.Sidebar.SettingsSearch)

	root := pageShell(c, "page-settings-"+section)
	root.Children(func() {
		ui.Scroll(c.Key("settings-scroll-"+section)).
			TrackScroll(&ss.Scroll).
			Grow(1).
			FillWidth().
			Padding(20, 28, 32, 28).
			Children(func() {
				ui.Column(c.Key("settings-container")).
					FillWidth().
					MaxWidth(860).
					Gap(16).
					Children(func() {
						// Header
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Column(c).Gap(3).Children(func() {
								ui.Text(c, state.SettingsSectionTitle(section)).FontSize(18).Bold().TextColor(pal.Text)
								ui.Text(c, settingsSectionSubtitle(section)).FontSize(12.5).TextColor(pal.TextMuted)
							})
							if searchQuery != "" {
								theme.Pill(c, "magnifyingglass", "Filtering: "+searchQuery, pal.Accent, pal.AccentSoft)
							}
						})

						switch section {
						case "appearance":
							p.renderSettingsAppearance(c, st, searchQuery)
						case "profile":
							p.renderSettingsProfile(c, st, searchQuery)
						case "notifications":
							p.renderSettingsNotifications(c, st, searchQuery)
						case "shortcuts":
							p.renderSettingsShortcuts(c, st, searchQuery)
						case "models":
							p.renderSettingsProvidersModels(c, st, searchQuery)
						case "projects":
							p.renderSettingsProjectsWorktrees(c, st, searchQuery)
						case "mcp":
							p.renderSettingsMCP(c, st, searchQuery)
						case "devices":
							p.renderSettingsLocalMachine(c, st, searchQuery)
						case "import":
							p.renderSettingsImport(c, st, searchQuery)
						case "instructions":
							p.renderSettingsInstructions(c, st, searchQuery)
						case "skills":
							p.renderSettingsSkills(c, st, searchQuery)
						case "threads":
							p.renderSettingsThreads(c, st, searchQuery)
						case "git":
							p.renderSettingsGit(c, st, searchQuery)
						case "issue-states":
							p.renderSettingsIssueStates(c, st, searchQuery)
						case "usage":
							p.renderSettingsUsage(c, st, searchQuery)
						default:
							p.renderSettingsGeneral(c, st, searchQuery)
						}
					})
			})
	})

	return root
}

func settingsSectionSubtitle(section string) string {
	switch section {
	case "general":
		return "Sidebar layout, navigation placement, external editor, submit behavior, and worktree defaults."
	case "appearance":
		return "Theme mode, accent color, custom theme tokens, code font sizing, and diff layout."
	case "profile":
		return "Local author identity used for comments, commits, and local profile metadata."
	case "notifications":
		return "macOS notification permissions, alerts, and synthesized completion chimes."
	case "shortcuts":
		return "Search, inspect, and rebind Capy desktop keyboard shortcuts."
	case "models":
		return "Local Claude Code & Codex CLI provider status, defaults, favorites, and auto-compaction."
	case "projects":
		return "Linked local repositories, setup hooks, environment variables, and git worktrees."
	case "mcp":
		return "Configure local stdio and HTTP/SSE MCP servers, probe connections, and inspect tools."
	case "devices":
		return "Host macOS behavior: sleep prevention, clone directory, and worktree storage."
	case "import":
		return "Scan and import local session history from Claude Code (~/.claude) and Codex (~/.codex)."
	case "instructions":
		return "Global AGENTS.md / CLAUDE.md instructions prepended before the first turn."
	case "skills":
		return "Manage discovered local SKILL.md modules across workspace and global scopes."
	case "threads":
		return "Automatic title generation, idle archival policy, and subagent concurrency."
	case "git":
		return "Local commit identity, GPG signing, branch prefixes, and PR defaults."
	case "issue-states":
		return "Customize local issue code prefix and Kanban workflow columns."
	case "usage":
		return "Local token consumption, run activity trends, and estimated model cost."
	default:
		return "Configure local Capy desktop settings."
	}
}

func settingRowCard(c *ui.Context, key, title, desc, keywords, searchQuery string, control func()) {
	pal := theme.Current(c)
	matched := searchQuery != "" && matchesQuery(searchQuery, title, desc, keywords)

	card := ui.Row(c.Key("set-row-"+key)).
		FillWidth().
		Padding(12, 14).
		Radius(9).
		Background(pal.Surface).
		Border(1, pal.BorderSubtle).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(14)
	if matched {
		card.Background(pal.AccentSoft).Border(1.5, pal.Accent)
	}
	card.Children(func() {
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, title).FontSize(13).Bold().TextColor(pal.Text)
				if matched {
					theme.Badge(c, "Match", pal.Accent, pal.Panel)
				}
			})
			if desc != "" {
				ui.Text(c, desc).FontSize(12).TextColor(pal.TextMuted)
			}
		})
		if control != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Shrink(0).Children(control)
		}
	})
}

func persistPrefs(st *state.AppState) {
	st.ApplyPreferences(st.Preferences)
	prefs := st.Preferences
	runRPC(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, prefs)
		return err
	}, nil)
}

// --- 1. General ---

func (p *Pages) renderSettingsGeneral(c *ui.Context, st *state.AppState, q string) {
	layoutIdx := 0
	if st.Sidebar.Mode == state.SidebarSplit {
		layoutIdx = 1
	}
	settingRowCard(c, "gen-sidebar-layout", "Sidebar layout", "Switch between unified Hybrid threads list or Split Threads / Captains tabs.", "sidebar hybrid split captains", q, func() {
		if ui.Segmented(c.Key("set-sb-layout"), &layoutIdx, "Hybrid", "Split").Changed() {
			if layoutIdx == 1 {
				st.Preferences.SidebarLayout = string(state.SidebarSplit)
			} else {
				st.Preferences.SidebarLayout = string(state.SidebarHybrid)
			}
			persistPrefs(st)
		}
	})

	navIdx := 0
	if st.Sidebar.NavPosition == state.NavTop {
		navIdx = 1
	}
	settingRowCard(c, "gen-pages-pos", "Sidebar pages navigation", "Place primary pages in the compact bottom icon bar or at the top of the sidebar.", "pages top bottom icon bar nav", q, func() {
		if ui.Segmented(c.Key("set-pages-pos"), &navIdx, "Bottom Bar", "Top List").Changed() {
			st.Preferences.PagesAtTop = navIdx == 1
			persistPrefs(st)
		}
	})

	editors := []string{"VS Code", "Cursor", "Zed", "Windsurf", "Neovim"}
	curEd := nonEmpty(st.Preferences.ExternalEditor, "Cursor")
	settingRowCard(c, "gen-ext-editor", "External editor", "Preferred editor used when opening local files or folders from Capy.", "vscode cursor zed windsurf neovim editor", q, func() {
		if ui.Select(c.Key("set-ext-editor"), &curEd, editors).Width(150).Changed() {
			st.Preferences.ExternalEditor = curEd
			persistPrefs(st)
		}
	})

	submitIdx := 0
	if st.Preferences.SubmitBehavior == "cmd_enter" {
		submitIdx = 1
	}
	settingRowCard(c, "gen-submit", "Composer submit shortcut", "Choose whether Enter or ⌘+Enter sends a prompt.", "enter cmd+enter submit composer", q, func() {
		if ui.Segmented(c.Key("set-submit-mode"), &submitIdx, "Enter", "⌘+Enter").Changed() {
			if submitIdx == 1 {
				st.Preferences.SubmitBehavior = "cmd_enter"
			} else {
				st.Preferences.SubmitBehavior = "enter"
			}
			persistPrefs(st)
		}
	})

	settingRowCard(c, "gen-keep-awake", "Keep awake while running", "Prevent macOS sleep while an agent run or automation is actively executing.", "sleep awake caffeinate running", q, func() {
		if ui.Switch(c.Key("set-keep-awake"), &st.Preferences.KeepAwake).Changed() {
			persistPrefs(st)
		}
	})

	settingRowCard(c, "gen-worktree-dir", "Worktree folder", "Local base directory for Capy-managed git worktrees.", "worktree folder path git", q, func() {
		ui.TextInput(c.Key("set-worktree-folder"), &st.Preferences.WorktreeFolder).Width(240).Placeholder("~/.capy-local/worktrees")
		subtleActionButton(c, "set-wt-save", "checkmark", "Save", false, func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Worktree folder updated")
		})
	})
}

// --- 2. Appearance ---

func (p *Pages) renderSettingsAppearance(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	modeIdx := 0
	switch st.ThemeMode {
	case "light":
		modeIdx = 1
	case "dark":
		modeIdx = 2
	}
	settingRowCard(c, "app-mode", "Appearance mode", "Follow macOS System appearance or lock Light or Dark mode.", "light dark system theme mode", q, func() {
		if ui.Segmented(c.Key("set-theme-mode"), &modeIdx, "System", "Light", "Dark").Changed() {
			modes := []string{"system", "light", "dark"}
			st.ThemeMode = modes[modeIdx]
			st.Preferences.ThemeMode = st.ThemeMode
			if st.ThemeMode == "dark" {
				st.DarkMode = true
			} else if st.ThemeMode == "light" {
				st.DarkMode = false
			}
			persistPrefs(st)
		}
	})

	accents := []struct{ name, hex string }{
		{"Cobalt", "#3563EB"},
		{"Indigo", "#5E86FF"},
		{"Emerald", "#10B981"},
		{"Amber", "#F59E0B"},
		{"Rose", "#E11D48"},
		{"Violet", "#8B5CF6"},
	}
	settingRowCard(c, "app-accent", "Accent color", "Choose Capy's primary highlight color across buttons, active states, and focus rings.", "accent color swatch theme", q, func() {
		for _, a := range accents {
			ac := a
			col := parseColorOr(ac.hex, pal.Accent)
			sw := ui.ButtonBase(c.Key("accent-"+ac.name)).
				Size(24, 24).
				Radius(12).
				Background(col).
				Border(2, pal.Panel).
				Tooltip(ac.name).
				Label(ac.name)
			sw.OnClick(func() {
				st.AccentColor = col
				ss.CustomThemeAccent = ac.hex
			})
		}
	})

	fontSizes := []string{"11", "12", "13", "14", "15", "16", "18"}
	curSize := fmt.Sprintf("%.0f", max(st.Preferences.CodeFontSize, 13))
	settingRowCard(c, "app-code-font", "Code font size", "Monospace size in DIPs for code editors, diffs, and terminal views.", "font monospace code size", q, func() {
		if ui.Select(c.Key("set-code-font"), &curSize, fontSizes).Width(90).Changed() {
			if v, err := strconv.ParseFloat(curSize, 32); err == nil {
				st.Preferences.CodeFontSize = float32(v)
				persistPrefs(st)
			}
		}
	})

	diffIdx := 0
	if st.Preferences.DiffLayout == "unified" {
		diffIdx = 1
	}
	settingRowCard(c, "app-diff-layout", "Default diff view", "Display PR and turn diffs side-by-side (Split) or inline (Unified).", "diff split unified layout", q, func() {
		if ui.Segmented(c.Key("set-diff-layout"), &diffIdx, "Split", "Unified").Changed() {
			if diffIdx == 1 {
				st.Preferences.DiffLayout = "unified"
			} else {
				st.Preferences.DiffLayout = "split"
			}
			persistPrefs(st)
		}
	})

	// Custom Theme Editor card
	cardBox(c, "app-custom-theme").Children(func() {
		ui.Text(c, "Custom Theme Editor").FontSize(13).Bold().TextColor(pal.Text)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("ct-name"), &ss.CustomThemeName).Grow(1).Placeholder("Theme name")
			ui.TextInput(c.Key("ct-accent"), &ss.CustomThemeAccent).Width(110).Placeholder("#3563EB")
			ui.Segmented(c.Key("ct-mode"), &ss.CustomThemeMode, "Light", "Dark").Label("Custom theme appearance")
			primaryActionButton(c, "ct-apply", "checkmark", "Apply & Save", func() {
				appMode := "light"
				if ss.CustomThemeMode == 1 {
					appMode = "dark"
				}
				preset := themePreset{
					ID:         "custom-" + strings.ToLower(strings.ReplaceAll(nonEmpty(ss.CustomThemeName, "theme"), " ", "-")),
					Name:       nonEmpty(ss.CustomThemeName, "Custom Theme"),
					Appearance: appMode,
					AccentHex:  nonEmpty(ss.CustomThemeAccent, "#3563EB"),
				}
				applyThemePreset(st, preset)
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodSettingsThemeUpsert, protocol.CustomTheme{
						ID:         preset.ID,
						Name:       preset.Name,
						Appearance: preset.Appearance,
						Tokens:     map[string]string{"accent": preset.AccentHex},
					}, nil)
				}, nil)
			})
		})
	})
}

// --- 3. Profile ---

func (p *Pages) renderSettingsProfile(c *ui.Context, st *state.AppState, q string) {
	settingRowCard(c, "prof-name", "Display / Git Name", "Local author name used for issue comments and git commits.", "profile name author", q, func() {
		ui.TextInput(c.Key("set-prof-name"), &st.Preferences.UserName).Width(240).Placeholder("Local Developer")
	})
	settingRowCard(c, "prof-email", "Git Email", "Local email address used in git commits.", "profile email author", q, func() {
		ui.TextInput(c.Key("set-prof-email"), &st.Preferences.UserEmail).Width(240).Placeholder("dev@localhost")
		primaryActionButton(c, "set-prof-save", "checkmark", "Save", func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Profile saved", st.Preferences.UserName)
		})
	})
}

// --- 4. Notifications & macOS Permissions (plugins/permissionflow) ---

func (p *Pages) renderSettingsNotifications(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if ss.PermStatuses == nil {
		ss.PermStatuses = make(map[permissionflow.Permission]permissionflow.Status)
	}

	settingRowCard(c, "notif-sys", "System notifications", "Send native macOS notifications when agent turns finish or need approval.", "notifications alerts macos", q, func() {
		if ui.Switch(c.Key("set-sys-notif"), &st.Preferences.SystemNotifications).Changed() {
			persistPrefs(st)
		}
	})

	soundOptions := []string{"none"}
	if st.Sound != nil {
		soundOptions = append(soundOptions, st.Sound.Names()...)
	} else {
		soundOptions = append(soundOptions, "bloom", "chime", "droplet", "knock", "trio")
	}
	curSound := st.Preferences.CompletionSound
	if curSound == "" {
		curSound = "none"
	}
	settingRowCard(c, "notif-sound", "Completion sound", "Play a procedural audio chime when a run settles.", "sound audio chime bloom test", q, func() {
		if ui.Select(c.Key("set-comp-sound"), &curSound, soundOptions).Width(130).Changed() {
			if curSound == "none" {
				st.Preferences.CompletionSound = ""
			} else {
				st.Preferences.CompletionSound = curSound
			}
			persistPrefs(st)
		}
		subtleActionButton(c, "set-test-sound", "bolt", "Test Sound", false, func() {
			name := st.Preferences.CompletionSound
			if name == "" {
				name = "chime"
			}
			if st.Sound != nil {
				st.Sound.Play(name)
			}
			st.PushToast(state.ToastInfo, "Playing sound", "Cue: "+name)
		})
	})

	// macOS PermissionFlow status card
	perms := []permissionflow.Permission{
		permissionflow.Notifications,
		permissionflow.Accessibility,
		permissionflow.ScreenRecording,
		permissionflow.Microphone,
		permissionflow.FullDiskAccess,
	}
	checkAll := func() {
		fn := p.CheckPermission
		if fn == nil {
			fn = permissionflow.Check
		}
		for _, perm := range perms {
			status, _ := fn(perm)
			ss.PermStatuses[perm] = status
		}
		ss.PermChecked = true
	}

	cardBox(c, "notif-permflow-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, "macOS System Permissions").FontSize(13).Bold().TextColor(pal.Text)
				ui.Text(c, "Checked via MyGo permissionflow without blocking prompts.").FontSize(11.5).TextColor(pal.TextMuted)
			})
			subtleActionButton(c, "perm-refresh", "arrow.clockwise", "Check Permissions", false, func() {
				checkAll()
				st.PushToast(state.ToastInfo, "Permissions checked", "Updated macOS TCC permission status")
			})
		})

		for _, perm := range perms {
			pr := perm
			status := ss.PermStatuses[pr]
			fg, bg := permissionColors(pal, status)
			ui.Row(c.Key("perm-row-"+string(pr))).
				FillWidth().
				Padding(8, 10).
				Radius(7).
				Background(pal.Panel).
				Border(1, pal.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						theme.Icon(c, "shield", 13, fg)
						ui.Text(c, pr.Title()).FontSize(12.5).TextColor(pal.Text)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						label := status.String()
						if !ss.PermChecked {
							label = "not checked"
						}
						theme.Badge(c, label, fg, bg)
						subtleActionButton(c, "perm-open-"+string(pr), "gearshape", "System Settings", false, func() {
							openFn := p.OpenPermSetting
							if openFn == nil {
								openFn = permissionflow.OpenSettings
							}
							_ = openFn(pr)
						})
					})
				})
		}
	})
}

func permissionColors(pal theme.Palette, s permissionflow.Status) (ui.Color, ui.Color) {
	switch s {
	case permissionflow.Granted:
		return pal.Success, pal.SuccessSoft
	case permissionflow.Denied:
		return pal.Danger, pal.DangerSoft
	case permissionflow.NotDetermined:
		return pal.Warning, pal.WarningSoft
	default:
		return pal.TextMuted, pal.Surface
	}
}

// --- 5. Shortcuts ---

func defaultShortcutsCatalog() []protocol.ShortcutBinding {
	return []protocol.ShortcutBinding{
		{Action: "commandMenu.toggle", Keys: "Cmd+K", Category: "Navigation", Label: "Toggle Command Palette"},
		{Action: "sidebar.toggle", Keys: "Cmd+B", Category: "Navigation", Label: "Toggle Left Sidebar"},
		{Action: "settings.open", Keys: "Cmd+,", Category: "Navigation", Label: "Open Settings"},
		{Action: "tab.new", Keys: "Cmd+T", Category: "Tabs", Label: "New Window Tab"},
		{Action: "tab.close", Keys: "Cmd+W", Category: "Tabs", Label: "Close Active Tab"},
		{Action: "tab.reopen", Keys: "Cmd+Shift+T", Category: "Tabs", Label: "Reopen Closed Tab"},
		{Action: "history.back", Keys: "Cmd+[", Category: "Navigation", Label: "Navigate Back"},
		{Action: "history.forward", Keys: "Cmd+]", Category: "Navigation", Label: "Navigate Forward"},
		{Action: "thread.new", Keys: "Cmd+N", Category: "Threads", Label: "New Thread"},
		{Action: "pane.toggle", Keys: "Cmd+\\", Category: "Panes", Label: "Toggle Right Inspector Pane"},
		{Action: "shell.focus", Keys: "Cmd+J", Category: "Panes", Label: "Open / Focus Shell Terminal"},
		{Action: "diffs.open", Keys: "Cmd+D", Category: "Panes", Label: "Open Diffs Pane"},
		{Action: "files.search", Keys: "Cmd+Shift+F", Category: "Panes", Label: "Search Workspace Files"},
		{Action: "request.allow", Keys: "Cmd+Enter", Category: "Approvals", Label: "Allow Pending Request"},
	}
}

func (p *Pages) renderSettingsShortcuts(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if len(st.Preferences.Shortcuts) == 0 {
		st.Preferences.Shortcuts = defaultShortcutsCatalog()
	}

	settingRowCard(c, "sc-opt-meta", "Terminal Option-as-Meta", "Treat macOS Option key as Meta/Esc inside embedded PTY shell panes.", "option meta alt terminal", q, func() {
		if ui.Switch(c.Key("set-opt-meta"), &st.Preferences.OptionAsMeta).Changed() {
			persistPrefs(st)
		}
	})

	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
		ui.TextInput(c.Key("sc-search"), &ss.ShortcutSearch).Width(260).Placeholder("Search shortcuts...")
		subtleActionButton(c, "sc-reset", "arrow.clockwise", "Reset Defaults", false, func() {
			st.Preferences.Shortcuts = defaultShortcutsCatalog()
			ss.RebindingAction = ""
			persistPrefs(st)
			st.PushToast(state.ToastInfo, "Shortcuts reset", "Restored default Capy keybindings")
		})
	})

	filterQ := strings.TrimSpace(ss.ShortcutSearch)
	if filterQ == "" {
		filterQ = q
	}

	cardBox(c, "sc-list-card").Children(func() {
		for i := range st.Preferences.Shortcuts {
			sc := &st.Preferences.Shortcuts[i]
			if filterQ != "" && !matchesQuery(filterQ, sc.Label, sc.Action, sc.Category, sc.Keys) {
				continue
			}
			act := sc.Action
			ui.Row(c.Key("sc-row-"+act)).
				FillWidth().
				Padding(8, 10).
				Radius(7).
				Background(pal.Panel).
				Border(1, pal.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						theme.Badge(c, sc.Category, pal.TextMuted, pal.Surface)
						ui.Text(c, sc.Label).FontSize(12.5).TextColor(pal.Text)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						if ss.RebindingAction == act {
							ui.TextInput(c.Key("sc-rebind-in-"+act), &ss.RebindDraftKeys).Width(120).Height(26)
							primaryActionButton(c, "sc-rebind-save-"+act, "checkmark", "Set", func() {
								if strings.TrimSpace(ss.RebindDraftKeys) != "" {
									sc.Keys = strings.TrimSpace(ss.RebindDraftKeys)
									persistPrefs(st)
								}
								ss.RebindingAction = ""
							})
						} else {
							theme.Keycap(c, sc.Keys)
							subtleActionButton(c, "sc-rebind-"+act, "", "Rebind", false, func() {
								ss.RebindingAction = act
								ss.RebindDraftKeys = sc.Keys
							})
						}
					})
				})
		}
	})
}

// --- 6. Providers & Models ---

func (p *Pages) renderSettingsProvidersModels(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	providers := st.Providers
	if len(providers) == 0 {
		providers = []protocol.ProviderInfo{
			{ID: "claude", Name: "Claude Code CLI", BinaryPath: "/usr/local/bin/claude", Version: "1.x", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-5"},
			{ID: "codex", Name: "Codex CLI", BinaryPath: "/usr/local/bin/codex", Version: "0.x", Available: true, Authenticated: false, DefaultModel: "gpt-5-codex"},
		}
	}

	// Local CLI Providers passive probe card
	cardBox(c, "prov-cli-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, "Local CLI Providers").FontSize(13.5).Bold().TextColor(pal.Text)
				ui.Text(c, "Passive probe of local `claude` and `codex` binaries and login state.").FontSize(12).TextColor(pal.TextMuted)
			})
			primaryActionButton(c, "prov-reprobe", "arrow.clockwise", "Re-probe CLIs", func() {
				ss.ProbingProviders = true
				runRPC(st, func(ctx context.Context) error {
					var res protocol.ProviderListResult
					if err := st.Backend.Call(ctx, protocol.MethodProviderProbe, protocol.ProviderProbeParams{}, &res); err != nil {
						return err
					}
					st.Dispatch(func() {
						if len(res.Providers) > 0 {
							st.Providers = res.Providers
						}
					})
					return nil
				}, func(err error) {
					ss.ProbingProviders = false
					st.PushToast(state.ToastSuccess, "Providers probed", "Checked local claude and codex CLI status")
				})
			})
		})

		for _, pr := range providers {
			prov := pr
			ui.Row(c.Key("prov-row-"+prov.ID)).
				FillWidth().
				Padding(10, 12).
				Radius(8).
				Background(pal.Panel).
				Border(1, pal.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Children(func() {
					ui.Column(c).Gap(3).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, prov.Name).FontSize(13).Bold().TextColor(pal.Text)
							if prov.Version != "" {
								theme.Badge(c, prov.Version, pal.TextMuted, pal.Surface)
							}
							if prov.Available {
								theme.Badge(c, "Installed", pal.Success, pal.SuccessSoft)
							} else {
								theme.Badge(c, "Not Found", pal.Danger, pal.DangerSoft)
							}
							if prov.Authenticated {
								theme.Badge(c, "Logged In", pal.Success, pal.SuccessSoft)
							} else {
								theme.Badge(c, "Sign In Needed", pal.Warning, pal.WarningSoft)
							}
						})
						meta := nonEmpty(prov.BinaryPath, prov.ID)
						if prov.AccountLabel != "" {
							meta += " · " + prov.AccountLabel
						}
						ui.Text(c, meta).FontSize(11.5).Font("monospace").TextColor(pal.TextMuted)
					})
					if prov.DefaultModel != "" {
						theme.Badge(c, prov.DefaultModel, pal.Accent, pal.AccentSoft)
					}
				})
		}
	})

	// Default Provider / Model / Effort
	provIDs := make([]string, 0, len(providers))
	for _, pr := range providers {
		provIDs = append(provIDs, pr.ID)
	}
	curProv := nonEmpty(st.Preferences.DefaultProviderID, provIDs[0])
	settingRowCard(c, "mod-def-prov", "Default provider", "CLI adapter selected for new local threads.", "provider default claude codex", q, func() {
		if ui.Select(c.Key("set-def-prov"), &curProv, provIDs).Width(140).Changed() {
			st.Preferences.DefaultProviderID = curProv
			persistPrefs(st)
		}
	})

	effortOpts := []string{"low", "medium", "high", "max"}
	curEff := nonEmpty(string(st.Preferences.DefaultEffort), "medium")
	settingRowCard(c, "mod-def-effort", "Default reasoning effort", "Controls default reasoning depth for new conversations.", "effort reasoning model", q, func() {
		if ui.Select(c.Key("set-def-effort"), &curEff, effortOpts).Width(130).Changed() {
			st.Preferences.DefaultEffort = protocol.ReasoningEffort(curEff)
			persistPrefs(st)
		}
	})

	settingRowCard(c, "mod-compact-at", "Auto-compaction threshold (tokens)", "Automatically compact older messages when context approaches this token budget.", "compact compaction context tokens threshold", q, func() {
		ui.TextInput(c.Key("set-compact-at"), &ss.CompactThresholdStr).Width(120).Placeholder("120000")
		subtleActionButton(c, "set-compact-save", "checkmark", "Apply", false, func() {
			if n, err := strconv.ParseInt(strings.TrimSpace(ss.CompactThresholdStr), 10, 64); err == nil && n > 0 {
				if st.Preferences.CompactAtOverrides == nil {
					st.Preferences.CompactAtOverrides = make(map[string]int64)
				}
				st.Preferences.CompactAtOverrides["default"] = n
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Compaction threshold updated", fmt.Sprintf("%s tokens", formatCompactNumber(n)))
			}
		})
	})

	// Favorite models toggles
	if len(st.Models) > 0 {
		cardBox(c, "mod-favorites-card").Children(func() {
			ui.Text(c, "Favorite Models").FontSize(13).Bold().TextColor(pal.Text)
			for i := range st.Models {
				mod := &st.Models[i]
				mid := mod.ID
				ui.Row(c.Key("mod-fav-"+mid)).FillWidth().Padding(6, 8).Radius(6).Background(pal.Panel).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Text(c, mod.Name).FontSize(12.5).TextColor(pal.Text)
						theme.Badge(c, mod.ProviderID, pal.TextMuted, pal.Surface)
					})
					renderCheckToggle(c, "mod-fav-chk-"+mid, mod.Favorite, func() {
						mod.Favorite = !mod.Favorite
						fav := mod.Favorite
						provID := mod.ProviderID
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodProviderSetModelFlags, protocol.ProviderSetModelFlagsParams{
								ProviderID: provID,
								ModelID:    mid,
								Favorite:   &fav,
							}, nil)
						}, nil)
					})
				})
			}
		})
	}
}

// --- 7. Projects & Worktrees ---

func (p *Pages) renderSettingsProjectsWorktrees(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if ss.EnvVars == nil {
		ss.EnvVars = make(map[string][]protocol.EnvVar)
	}
	if ss.SelectedProjectID == "" && len(st.Projects) > 0 {
		ss.SelectedProjectID = st.Projects[0].ID
	}

	// Linked local repositories + Browse/Add folder
	cardBox(c, "proj-repos-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Linked Local Repositories").FontSize(13.5).Bold().TextColor(pal.Text)
			subtleActionButton(c, "proj-browse-btn", "folder", "Browse Folder...", false, func() {
				if p.OnBrowseFolder != nil {
					p.OnBrowseFolder(func(picked string) {
						if picked != "" {
							ss.NewProjectPath = picked
						}
					})
				} else {
					st.PushToast(state.ToastInfo, "Browse folder", "Enter a local repository path below or wire OnBrowseFolder in cmd/capy.")
				}
			})
		})

		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("proj-add-name"), &ss.NewProjectName).Width(160).Placeholder("Project name")
			ui.TextInput(c.Key("proj-add-path"), &ss.NewProjectPath).Grow(1).Placeholder("/Users/you/Projects/repo")
			primaryActionButton(c, "proj-add-submit", "plus", "Link Repo", func() {
				rootPath := strings.TrimSpace(ss.NewProjectPath)
				if rootPath == "" {
					return
				}
				name := strings.TrimSpace(ss.NewProjectName)
				if name == "" {
					parts := strings.Split(strings.TrimRight(rootPath, "/"), "/")
					name = parts[len(parts)-1]
				}
				now := time.Now()
				proj := protocol.Project{
					ID:            nextLocalID("proj"),
					Name:          name,
					RootPath:      rootPath,
					DefaultBranch: "main",
					CreatedAt:     now,
					UpdatedAt:     now,
				}
				st.Projects = append(st.Projects, proj)
				ss.SelectedProjectID = proj.ID
				ss.NewProjectName = ""
				ss.NewProjectPath = ""
				runRPC(st, func(ctx context.Context) error {
					_, err := st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{Name: proj.Name, RootPath: proj.RootPath})
					return err
				}, nil)
				st.PushToast(state.ToastSuccess, "Project linked", proj.Name)
			})
		})

		for _, pr := range st.Projects {
			proj := pr
			isSel := ss.SelectedProjectID == proj.ID
			row := ui.ButtonBase(c.Key("set-proj-"+proj.ID)).
				FillWidth().
				Padding(8, 10).
				Radius(7).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Border(1, pal.BorderSubtle).
				Label(proj.Name)
			if isSel {
				row.Background(pal.SurfaceActive).Border(1, pal.Accent.Alpha(0.45))
			} else {
				row.Background(pal.Panel)
			}
			row.OnClick(func() {
				ss.SelectedProjectID = proj.ID
				ss.SetupLoadedProjID = ""
			})
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Icon(c, "folder", 13, pal.Accent)
					ui.Text(c, proj.Name).FontSize(12.5).Bold().TextColor(pal.Text)
					ui.Text(c, proj.RootPath).FontSize(11.5).Font("monospace").TextColor(pal.TextMuted).SingleLine()
				})
				theme.Badge(c, nonEmpty(proj.DefaultBranch, "main"), pal.TextMuted, pal.Surface)
			})
		}
	})

	// Setup scripts & Project Env Vars for selected project
	if ss.SelectedProjectID != "" {
		pid := ss.SelectedProjectID
		if ss.SetupLoadedProjID != pid {
			ss.SetupLoadedProjID = pid
			ss.SetupInstallDraft = ""
			ss.SetupRunDraft = ""
			for _, pr := range st.Projects {
				if pr.ID == pid && pr.Setup != nil {
					ss.SetupInstallDraft = pr.Setup.InstallScript
					ss.SetupRunDraft = pr.Setup.RunScript
					break
				}
			}
		}

		cardBox(c, "proj-setup-card").Children(func() {
			ui.Text(c, "Setup Scripts · "+projectName(st, pid)).FontSize(13).Bold().TextColor(pal.Text)
			ui.Text(c, "Install Script (runs on new worktrees)").FontSize(11.5).TextColor(pal.TextMuted)
			ui.TextArea(c.Key("proj-install-script"), &ss.SetupInstallDraft).FillWidth().Height(60).Placeholder("go mod download && npm ci")
			ui.Text(c, "Dev / Run Script").FontSize(11.5).TextColor(pal.TextMuted)
			ui.TextArea(c.Key("proj-run-script"), &ss.SetupRunDraft).FillWidth().Height(50).Placeholder("go run ./cmd/server")
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				primaryActionButton(c, "proj-setup-save", "checkmark", "Save Setup Scripts", func() {
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{
							ProjectID:     pid,
							InstallScript: ss.SetupInstallDraft,
							RunScript:     ss.SetupRunDraft,
						}, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Setup scripts saved", projectName(st, pid))
				})
			})
		})

		cardBox(c, "proj-env-card").Children(func() {
			ui.Text(c, "Project Environment Variables").FontSize(13).Bold().TextColor(pal.Text)
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("env-key"), &ss.NewEnvKey).Width(160).Placeholder("KEY")
				ui.TextInput(c.Key("env-val"), &ss.NewEnvVal).Grow(1).Placeholder("value")
				ui.Checkbox(c.Key("env-sec"), &ss.NewEnvSecret, "Secret")
				primaryActionButton(c, "env-add", "plus", "Set", func() {
					k := strings.TrimSpace(ss.NewEnvKey)
					if k == "" {
						return
					}
					ev := protocol.EnvVar{ID: nextLocalID("env"), Scope: protocol.EnvScopeProject, ScopeID: pid, Key: k, Value: ss.NewEnvVal, Secret: ss.NewEnvSecret}
					ss.EnvVars[pid] = append(ss.EnvVars[pid], ev)
					ss.NewEnvKey = ""
					ss.NewEnvVal = ""
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodProjectEnvSet, protocol.ProjectEnvSetParams{
							Scope: protocol.EnvScopeProject, ScopeID: pid, Key: ev.Key, Value: ev.Value, Secret: ev.Secret,
						}, nil)
					}, nil)
				})
			})
			for _, ev := range ss.EnvVars[pid] {
				item := ev
				ui.Row(c.Key("env-row-"+item.ID)).FillWidth().Padding(6, 8).Radius(6).Background(pal.Panel).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					valDisp := item.Value
					if item.Secret {
						valDisp = "••••••••"
					}
					ui.Row(c).Gap(8).Children(func() {
						ui.Text(c, item.Key).FontSize(12).Font("monospace").Bold().TextColor(pal.Text)
						ui.Text(c, valDisp).FontSize(12).Font("monospace").TextColor(pal.TextMuted)
					})
					theme.IconButton(c.Key("env-del-"+item.ID), "xmark", "Delete env var", false).OnClick(func() {
						ss.EnvVars[pid] = slices.DeleteFunc(ss.EnvVars[pid], func(x protocol.EnvVar) bool { return x.ID == item.ID })
					})
				})
			}
		})
	}

	// Worktrees list
	cardBox(c, "proj-worktrees-card").Children(func() {
		ui.Text(c, "Managed Git Worktrees").FontSize(13).Bold().TextColor(pal.Text)
		if len(ss.Worktrees) == 0 {
			ui.Text(c, "No active Capy worktrees on disk yet.").FontSize(12).TextColor(pal.TextMuted)
		}
		for _, wt := range ss.Worktrees {
			w := wt
			ui.Row(c.Key("wt-row-"+w.ID)).FillWidth().Padding(8, 10).Radius(7).Background(pal.Panel).Border(1, pal.BorderSubtle).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, w.Branch).FontSize(12.5).Bold().TextColor(pal.Text)
						if w.Dirty {
							theme.Badge(c, "Dirty", pal.Warning, pal.WarningSoft)
						} else {
							theme.Badge(c, "Clean", pal.Success, pal.SuccessSoft)
						}
					})
					ui.Text(c, w.Path).FontSize(11).Font("monospace").TextColor(pal.TextMuted)
				})
				ui.Row(c).Gap(6).Children(func() {
					subtleActionButton(c, "wt-arch-"+w.ID, "tray.full", "Archive", false, func() {
						now := time.Now()
						for i := range ss.Worktrees {
							if ss.Worktrees[i].ID == w.ID {
								ss.Worktrees[i].ArchivedAt = &now
							}
						}
					})
					subtleActionButton(c, "wt-del-"+w.ID, "trash", "Delete", true, func() {
						ss.Worktrees = slices.DeleteFunc(ss.Worktrees, func(x protocol.Worktree) bool { return x.ID == w.ID })
					})
				})
			})
		}
	})
}

// --- 8. MCP Servers ---

func (p *Pages) renderSettingsMCP(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	cardBox(c, "mcp-add-card").Children(func() {
		ui.Text(c, "Add Local MCP Server").FontSize(13.5).Bold().TextColor(pal.Text)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("mcp-d-name"), &ss.MCPDraftName).Width(180).Placeholder("Server name")
			ui.Segmented(c.Key("mcp-d-trans"), &ss.MCPDraftTransport, "stdio", "HTTP", "SSE").Label("MCP Transport")
		})
		if ss.MCPDraftTransport == 0 {
			ui.Row(c).FillWidth().Gap(8).Children(func() {
				ui.TextInput(c.Key("mcp-d-cmd"), &ss.MCPDraftCommand).Width(160).Placeholder("npx")
				ui.TextInput(c.Key("mcp-d-args"), &ss.MCPDraftArgs).Grow(1).Placeholder("-y @modelcontextprotocol/server-filesystem .")
			})
		} else {
			ui.TextInput(c.Key("mcp-d-url"), &ss.MCPDraftURL).FillWidth().Placeholder("http://127.0.0.1:8080/mcp")
		}
		ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
			primaryActionButton(c, "mcp-add-btn", "plus", "Add MCP Server", func() {
				name := strings.TrimSpace(ss.MCPDraftName)
				if name == "" {
					return
				}
				transports := []protocol.MCPTransport{protocol.MCPTransportStdio, protocol.MCPTransportHTTP, protocol.MCPTransportSSE}
				now := time.Now()
				srv := protocol.MCPServer{
					ID:        nextLocalID("mcp"),
					Name:      name,
					Scope:     "global",
					Transport: transports[ss.MCPDraftTransport],
					Command:   strings.TrimSpace(ss.MCPDraftCommand),
					Args:      strings.Fields(ss.MCPDraftArgs),
					URL:       strings.TrimSpace(ss.MCPDraftURL),
					Enabled:   true,
					Status:    "disconnected",
					CreatedAt: now,
					UpdatedAt: now,
				}
				st.MCPServers = append(st.MCPServers, srv)
				ss.MCPDraftName = ""
				ss.MCPDraftCommand = ""
				ss.MCPDraftArgs = ""
				ss.MCPDraftURL = ""
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodMCPUpsert, srv, nil)
				}, nil)
				st.PushToast(state.ToastSuccess, "MCP server saved", srv.Name)
			})
		})
	})

	for i := range st.MCPServers {
		srv := &st.MCPServers[i]
		sid := srv.ID
		cardBox(c, "set-mcp-"+sid).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, srv.Name).FontSize(13).Bold().TextColor(pal.Text)
					theme.Badge(c, string(srv.Transport), pal.Info, pal.InfoSoft)
					fg, bg := mcpStatusColors(pal, srv.Status)
					theme.Badge(c, nonEmpty(srv.Status, "disconnected"), fg, bg)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					subtleActionButton(c, "set-mcp-probe-"+sid, "bolt", "Test / Probe", false, func() {
						srv.Status = "ready"
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: sid}, nil)
						}, nil)
						st.PushToast(state.ToastSuccess, "MCP Probe OK", srv.Name)
					})
					subtleActionButton(c, "set-mcp-del-"+sid, "trash", "Delete", true, func() {
						st.MCPServers = slices.DeleteFunc(st.MCPServers, func(x protocol.MCPServer) bool { return x.ID == sid })
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: sid}, nil)
						}, nil)
					})
				})
			})
			if len(srv.Tools) > 0 {
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					for _, tool := range srv.Tools {
						theme.Badge(c, tool.Name, pal.TextSecondary, pal.Panel)
					}
				})
			}
		})
	}
}

// --- 9. Local Machine ---

func (p *Pages) renderSettingsLocalMachine(c *ui.Context, st *state.AppState, q string) {
	settingRowCard(c, "dev-awake", "Keep awake while running", "Prevent macOS idle sleep while local agent runs are active.", "keep awake sleep caffeinate", q, func() {
		if ui.Switch(c.Key("set-dev-awake"), &st.Preferences.KeepAwake).Changed() {
			persistPrefs(st)
		}
	})
	settingRowCard(c, "dev-clone", "Clone folder", "Default folder for cloned repositories.", "clone folder directory", q, func() {
		ui.TextInput(c.Key("set-clone-dir"), &st.Preferences.CloneFolder).Width(240).Placeholder("~/Projects")
	})
	settingRowCard(c, "dev-wt", "Worktree folder", "Local storage path for thread git worktrees.", "worktree folder directory", q, func() {
		ui.TextInput(c.Key("set-dev-wt"), &st.Preferences.WorktreeFolder).Width(240).Placeholder("~/.capy-local/worktrees")
		primaryActionButton(c, "set-dev-save", "checkmark", "Save", func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Local machine settings updated")
		})
	})
}

// --- 10. Import Sessions (Claude Code & Codex) ---

func (p *Pages) renderSettingsImport(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if ss.ImportSelected == nil {
		ss.ImportSelected = make(map[string]bool)
	}

	cardBox(c, "imp-header-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, "Import Local CLI Sessions").FontSize(13.5).Bold().TextColor(pal.Text)
				ui.Text(c, "Scan ~/.claude and ~/.codex transcripts and import them into local Capy threads.").FontSize(12).TextColor(pal.TextMuted)
			})
			ui.Row(c).Gap(8).Children(func() {
				subtleActionButton(c, "imp-scan", "magnifyingglass", "Scan Disk", false, func() {
					ss.ImportScanning = true
					runRPC(st, func(ctx context.Context) error {
						var res protocol.ImportScanResult
						if err := st.Backend.Call(ctx, protocol.MethodImportScan, protocol.ImportScanParams{}, &res); err != nil {
							return err
						}
						st.Dispatch(func() {
							if len(res.Candidates) > 0 {
								ss.ImportCandidates = res.Candidates
							}
						})
						return nil
					}, func(err error) {
						ss.ImportScanning = false
						st.PushToast(state.ToastInfo, "Scan complete", fmt.Sprintf("Found %d local sessions", len(ss.ImportCandidates)))
					})
				})

				selIDs := make([]string, 0)
				for _, cand := range ss.ImportCandidates {
					if ss.ImportSelected[cand.ID] {
						selIDs = append(selIDs, cand.ID)
					}
				}
				primaryActionButton(c, "imp-run", "square.and.arrow.down", fmt.Sprintf("Import Selected (%d)", len(selIDs)), func() {
					if len(selIDs) == 0 {
						st.PushToast(state.ToastWarning, "Nothing selected", "Check one or more sessions to import.")
						return
					}
					ss.ImportRunning = true
					ss.ImportProgress = 1.0
					importedThreads := make([]string, 0, len(selIDs))
					for i := range ss.ImportCandidates {
						if !ss.ImportSelected[ss.ImportCandidates[i].ID] {
							continue
						}
						ss.ImportCandidates[i].AlreadyImport = true
						now := time.Now()
						th := protocol.Thread{
							ID:         nextLocalID("th-imp"),
							Kind:       protocol.ThreadKindThread,
							Title:      ss.ImportCandidates[i].Title,
							ProviderID: ss.ImportCandidates[i].Source,
							Status:     protocol.ThreadStatusIdle,
							CreatedAt:  now,
							UpdatedAt:  now,
						}
						st.UpsertThread(th)
						importedThreads = append(importedThreads, th.ID)
					}
					ss.ImportSummary = &protocol.ImportResult{
						ImportedCount: len(importedThreads),
						ThreadIDs:     importedThreads,
					}
					ss.ImportRunning = false
					clear(ss.ImportSelected)
					idsCopy := slices.Clone(selIDs)
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodImportRun, protocol.ImportRunParams{CandidateIDs: idsCopy}, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Import complete", fmt.Sprintf("Imported %d session(s)", len(importedThreads)))
				})
			})
		})

		if ss.ImportSummary != nil {
			ui.Row(c).FillWidth().Padding(8, 12).Radius(7).Background(pal.SuccessSoft).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Icon(c, "checkmark", 13, pal.Success)
				ui.Textf(c, "Imported %d session(s) into local Capy threads (%d skipped).", ss.ImportSummary.ImportedCount, ss.ImportSummary.SkippedCount).
					FontSize(12).TextColor(pal.Success)
			})
		}

		for _, cand := range ss.ImportCandidates {
			item := cand
			cid := item.ID
			checked := ss.ImportSelected[cid]
			ui.Row(c.Key("imp-row-"+cid)).
				FillWidth().
				Padding(8, 10).
				Radius(7).
				Background(pal.Panel).
				Border(1, pal.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(10).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).Children(func() {
						renderCheckToggle(c, "imp-chk-"+cid, checked, func() {
							ss.ImportSelected[cid] = !ss.ImportSelected[cid]
						})
						ui.Column(c).Grow(1).Gap(2).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, item.Title).FontSize(12.5).Bold().TextColor(pal.Text)
								theme.Badge(c, item.Source, pal.Accent, pal.AccentSoft)
								if item.AlreadyImport {
									theme.Badge(c, "Imported", pal.Success, pal.SuccessSoft)
								}
							})
							ui.Text(c, item.SourcePath).FontSize(11).Font("monospace").TextColor(pal.TextMuted).SingleLine()
						})
					})
					ui.Textf(c, "%d msgs · %s", item.MessageCount, formatRelTime(item.UpdatedAt)).FontSize(11).TextColor(pal.TextFaint)
				})
		}
	})
}

// --- 11. Agent: Instructions, Skills, Threads, Git ---

func (p *Pages) renderSettingsInstructions(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	cardBox(c, "inst-editor-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Global Instructions (AGENTS.md / CLAUDE.md)").FontSize(13).Bold().TextColor(pal.Text)
			primaryActionButton(c, "inst-save", "checkmark", "Save", func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Instructions saved", "Loaded before first message in every thread")
			})
		})
		ui.TextArea(c.Key("inst-body"), &st.Preferences.GlobalInstructions).FillWidth().Height(150).Placeholder("Write global workspace instructions...")
		theme.Divider(c)
		ui.Text(c, "Live Context Preview").FontSize(11.5).Bold().TextColor(pal.TextMuted)
		preview := st.Preferences.GlobalInstructions
		if strings.TrimSpace(preview) == "" {
			preview = "_No custom global instructions set. Workspace `AGENTS.md` and `CLAUDE.md` files are still discovered automatically._"
		}
		markdown.View(c.Key("inst-preview-md"), preview, &p.MarkdownOpts).FillWidth()
	})
}

func (p *Pages) renderSettingsSkills(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	cardBox(c, "set-skills-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Textf(c, "Discovered Local Skills (%d)", len(st.Skills)).FontSize(13).Bold().TextColor(pal.Text)
			subtleActionButton(c, "set-skills-explore", "compass", "Open Explore Hub", false, func() {
				st.Navigate(state.Route{Kind: state.RouteExplore})
			})
		})
		for i := range st.Skills {
			sk := &st.Skills[i]
			sid := sk.ID
			ui.Row(c.Key("set-sk-"+sid)).FillWidth().Padding(8, 10).Radius(7).Background(pal.Panel).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					ui.Text(c, sk.Name).FontSize(12.5).Bold().TextColor(pal.Text)
					ui.Text(c, nonEmpty(sk.Description, sk.SourcePath)).FontSize(11.5).TextColor(pal.TextMuted)
				})
				renderCheckToggle(c, "set-sk-en-"+sid, sk.Enabled, func() {
					sk.Enabled = !sk.Enabled
				})
			})
		}
	})
}

func (p *Pages) renderSettingsThreads(c *ui.Context, st *state.AppState, q string) {
	ss := &p.Settings
	settingRowCard(c, "th-title-prompt", "Title generation instructions", "Custom prompt guidance used when auto-naming local threads.", "title generation prompt", q, func() {
		ui.TextInput(c.Key("set-title-prompt"), &st.Preferences.TitlePrompt).Width(280).Placeholder("Concise 3-5 word imperative title")
	})
	settingRowCard(c, "th-idle-arch", "Archive idle threads (days)", "Automatically archive settled threads older than this many days.", "archive idle policy threads", q, func() {
		ui.TextInput(c.Key("set-idle-days"), &ss.ArchiveIdleDays).Width(90).Placeholder("30")
	})
	settingRowCard(c, "th-subagents", "Switch to existing thread tab", "Focus an already-open tab instead of duplicating when clicking a thread.", "subagent tab switch thread", q, func() {
		if ui.Switch(c.Key("set-switch-tab"), &st.Preferences.SwitchExistingTab).Changed() {
			persistPrefs(st)
		}
	})
	ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
		primaryActionButton(c, "set-th-save", "checkmark", "Save Thread Settings", func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Thread preferences updated")
		})
	})
}

func (p *Pages) renderSettingsGit(c *ui.Context, st *state.AppState, q string) {
	settingRowCard(c, "git-author", "Commit author name", "Default git author name for commits made from Capy.", "git author commit name", q, func() {
		ui.TextInput(c.Key("set-git-name"), &st.Preferences.UserName).Width(220).Placeholder("Your Name")
	})
	settingRowCard(c, "git-email", "Commit author email", "Default git author email for commits.", "git email commit", q, func() {
		ui.TextInput(c.Key("set-git-email"), &st.Preferences.UserEmail).Width(220).Placeholder("you@example.com")
	})
	settingRowCard(c, "git-branch-pref", "Branch prefix", "Prefix prepended to Capy-created worktree branches (e.g. capy/ or feat/).", "git branch prefix", q, func() {
		ui.TextInput(c.Key("set-git-branch-pref"), &st.Preferences.BranchPref).Width(160).Placeholder("capy/")
	})
	settingRowCard(c, "git-sign", "Sign commits (GPG / SSH)", "Pass -S when committing from Capy.", "git sign gpg ssh", q, func() {
		if ui.Switch(c.Key("set-git-sign"), &st.Preferences.GitSign).Changed() {
			persistPrefs(st)
		}
	})
	ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
		primaryActionButton(c, "set-git-save", "checkmark", "Save Git Settings", func() {
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Saved", "Git & PR settings updated")
		})
	})
}

// --- 12. Issue States ---

func (p *Pages) renderSettingsIssueStates(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings
	if len(st.IssueStates) == 0 {
		st.IssueStates = defaultIssueStates()
	}

	settingRowCard(c, "iss-prefix", "Issue code prefix", "Short uppercase code prefix for local issues (e.g. CAP -> CAP-12).", "issue prefix code kanban", q, func() {
		ui.TextInput(c.Key("set-iss-prefix"), &st.Preferences.IssuePrefix).Width(110).Placeholder("CAP")
		subtleActionButton(c, "set-iss-pref-save", "checkmark", "Save", false, func() {
			st.Preferences.IssuePrefix = strings.ToUpper(strings.TrimSpace(st.Preferences.IssuePrefix))
			persistPrefs(st)
			st.PushToast(state.ToastSuccess, "Prefix updated", st.Preferences.IssuePrefix)
		})
	})

	cardBox(c, "iss-states-crud").Children(func() {
		ui.Text(c, "Kanban Workflow States").FontSize(13).Bold().TextColor(pal.Text)

		for i := range st.IssueStates {
			idx := i
			stDef := st.IssueStates[idx]
			col := stateColor(pal, stDef)
			ui.Row(c.Key("set-ist-"+stDef.ID)).
				FillWidth().
				Padding(8, 10).
				Radius(7).
				Background(pal.Panel).
				Border(1, pal.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Box(c).Size(10, 10).Radius(5).Background(col)
						ui.Text(c, stDef.Name).FontSize(12.5).Bold().TextColor(pal.Text)
						theme.Badge(c, string(stDef.Category), pal.TextMuted, pal.Surface)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
						if idx > 0 {
							subtleActionButton(c, "ist-up-"+stDef.ID, "", "↑", false, func() {
								st.IssueStates[idx-1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx-1]
								normalizeIssueStatePositions(st.IssueStates)
							})
						}
						if idx < len(st.IssueStates)-1 {
							subtleActionButton(c, "ist-dn-"+stDef.ID, "", "↓", false, func() {
								st.IssueStates[idx+1], st.IssueStates[idx] = st.IssueStates[idx], st.IssueStates[idx+1]
								normalizeIssueStatePositions(st.IssueStates)
							})
						}
						if len(st.IssueStates) > 1 {
							theme.IconButton(c.Key("ist-del-"+stDef.ID), "xmark", "Delete state", false).OnClick(func() {
								st.IssueStates = slices.Delete(st.IssueStates, idx, idx+1)
								normalizeIssueStatePositions(st.IssueStates)
							})
						}
					})
				})
		}

		// Add new state row
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Margin(6, 0, 0, 0).Children(func() {
			ui.TextInput(c.Key("ist-new-name"), &ss.NewStateName).Grow(1).Placeholder("New state name (e.g. In Review)")
			ui.Segmented(c.Key("ist-new-cat"), &ss.NewStateCat, "Backlog", "Unstarted", "Started", "Done", "Canceled").Label("Category")
			primaryActionButton(c, "ist-new-add", "plus", "Add State", func() {
				name := strings.TrimSpace(ss.NewStateName)
				if name == "" {
					return
				}
				cats := []protocol.IssueStateCategory{
					protocol.IssueCategoryBacklog,
					protocol.IssueCategoryUnstarted,
					protocol.IssueCategoryStarted,
					protocol.IssueCategoryCompleted,
					protocol.IssueCategoryCanceled,
				}
				st.IssueStates = append(st.IssueStates, protocol.IssueState{
					ID:       nextLocalID("st"),
					Name:     name,
					Category: cats[ss.NewStateCat],
					Color:    nonEmpty(ss.NewStateHex, "#6366F1"),
					Position: len(st.IssueStates),
				})
				ss.NewStateName = ""
			})
		})
	})
}

func normalizeIssueStatePositions(states []protocol.IssueState) {
	for i := range states {
		states[i].Position = i
	}
}

// --- 13. Usage & Cost Dashboard (MyGo v0.10.0 ui/chart) ---

func (p *Pages) renderSettingsUsage(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	ss := &p.Settings

	usage := st.Usage
	if usage == nil {
		usage = defaultLocalUsageSummary()
	}

	// Summary KPI cards
	ui.Row(c.Key("usage-kpis")).FillWidth().Gap(10).Children(func() {
		renderUsageKPI(c, "kpi-runs", "Total Runs", fmt.Sprintf("%d", usage.TotalRuns), "Local CLI turns", pal.Accent)
		renderUsageKPI(c, "kpi-tokens", "Total Tokens", formatCompactNumber(usage.TotalTokens), fmt.Sprintf("In %s · Out %s", formatCompactNumber(usage.InputTokens), formatCompactNumber(usage.OutputTokens)), pal.Info)
		renderUsageKPI(c, "kpi-cost", "Estimated Cost", fmt.Sprintf("$%.2f", usage.EstimatedCostUSD), "Local BYOK / CLI estimate", pal.Success)
	})

	days := usage.ByDay
	if len(days) == 0 {
		days = defaultLocalUsageSummary().ByDay
	}

	labels := make([]string, len(days))
	tokenVals := make([]float64, len(days))
	runVals := make([]float64, len(days))
	var maxTokens, maxRuns float64 = 1000, 5
	for i, d := range days {
		labels[i] = nonEmpty(d.Label, d.Key)
		tokenVals[i] = float64(d.TotalTokens)
		runVals[i] = float64(d.Runs)
		if tokenVals[i] > maxTokens {
			maxTokens = tokenVals[i]
		}
		if runVals[i] > maxRuns {
			maxRuns = runVals[i]
		}
	}

	// Chart 1: Daily Token Activity Bar Chart (ui/chart)
	cardBox(c, "usage-tokens-chart-card").Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Daily Token Consumption").FontSize(13.5).Bold().TextColor(pal.Text)
			if ss.SelectedDayIdx >= 0 && ss.SelectedDayIdx < len(days) {
				sel := days[ss.SelectedDayIdx]
				theme.Badge(c, fmt.Sprintf("%s: %s tokens ($%.2f)", nonEmpty(sel.Label, sel.Key), formatCompactNumber(sel.TotalTokens), sel.EstimatedCostUSD), pal.Accent, pal.AccentSoft)
			}
		})

		xBand := chart.NewBand(labels...).Padding(0.30, 0.15)
		yLinear := chart.NewLinear(0, maxTokens).Nice(4)
		yLinear.Format = func(v float64) string { return formatCompactNumber(int64(v)) }

		xs := make([]float32, len(days))
		for i := range days {
			xs[i] = xBand.At(i)
		}

		chart.Plot(c.Key("usage-bar-plot"), chart.Axes{
			Left:   yLinear.Ticks(4),
			Bottom: xBand.Ticks(),
			Label: func(_ chart.Side, tk chart.Tick) {
				ui.Text(c, tk.Label).FontSize(10.5).TextColor(pal.TextMuted).NoWrap()
			},
		}, func(area ui.Element) {
			area.Draw(func(painter *ui.Painter, r ui.Rect) {
				for _, tk := range yLinear.Ticks(4) {
					yy := chart.Y(r, tk.At)
					painter.Line(r.X, yy, r.X+r.W, yy, 1, pal.Hairline)
				}
			})
			chart.Select(c, area, &ss.SelectedDayIdx, xs, func(i int) string {
				return fmt.Sprintf("%s: %s tokens", labels[i], formatCompactNumber(int64(tokenVals[i])))
			})
			for i, v := range tokenVals {
				barCol := pal.Accent
				if i == ss.SelectedDayIdx {
					barCol = pal.AccentHover
				}
				chart.Rect(c, xBand.Band(i), yLinear.Span(0, v)).
					Background(barCol).
					Radius(4)
			}
			if idx := ss.SelectedDayIdx; idx >= 0 && idx < len(xs) {
				chart.RuleX(c, xs[idx], 1).Background(pal.BorderStrong)
			}
		}).FillWidth().Height(190).Gap(8)
	})

	// Chart 2: Daily Agent Runs Trend Area + Line Chart (ui/chart)
	cardBox(c, "usage-runs-chart-card").Children(func() {
		ui.Text(c, "Agent Run Activity Trend").FontSize(13.5).Bold().TextColor(pal.Text)

		xBand := chart.NewBand(labels...).Padding(0.25, 0.15)
		yRuns := chart.NewLinear(0, maxRuns).Nice(4)
		xs := make([]float32, len(days))
		ys := make([]float32, len(days))
		for i, v := range runVals {
			xs[i] = xBand.At(i)
			ys[i] = yRuns.At(v)
		}

		chart.Plot(c.Key("usage-line-plot"), chart.Axes{
			Left:   yRuns.Ticks(4),
			Bottom: xBand.Ticks(),
			Label: func(_ chart.Side, tk chart.Tick) {
				ui.Text(c, tk.Label).FontSize(10.5).TextColor(pal.TextMuted).NoWrap()
			},
		}, func(area ui.Element) {
			area.Draw(func(painter *ui.Painter, r ui.Rect) {
				for _, tk := range yRuns.Ticks(4) {
					yy := chart.Y(r, tk.At)
					painter.Line(r.X, yy, r.X+r.W, yy, 1, pal.Hairline)
				}
				if len(xs) >= 2 {
					painter.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), pal.Success.Alpha(0.18))
					painter.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2, pal.Success)
				}
			})
			for i := range xs {
				chart.Point(c, xs[i], ys[i], 7, 7).Radius(4).Background(pal.Success)
			}
		}).FillWidth().Height(165).Gap(8)
	})

	// Breakdown by Model
	if len(usage.ByModel) > 0 {
		cardBox(c, "usage-by-model").Children(func() {
			ui.Text(c, "Breakdown by Model").FontSize(13).Bold().TextColor(pal.Text)
			for _, bm := range usage.ByModel {
				ui.Row(c.Key("umod-"+bm.Key)).FillWidth().Padding(8, 10).Radius(7).Background(pal.Panel).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, nonEmpty(bm.Label, bm.Key)).FontSize(12.5).Bold().TextColor(pal.Text)
					ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
						theme.Badge(c, fmt.Sprintf("%d runs", bm.Runs), pal.TextMuted, pal.Surface)
						theme.Badge(c, formatCompactNumber(bm.TotalTokens)+" tok", pal.Info, pal.InfoSoft)
						ui.Textf(c, "$%.2f", bm.EstimatedCostUSD).FontSize(12).Font("monospace").Bold().TextColor(pal.Success)
					})
				})
			}
		})
	}
}

func renderUsageKPI(c *ui.Context, key, title, value, sub string, accent ui.Color) {
	pal := theme.Current(c)
	ui.Column(c.Key(key)).
		Grow(1).
		Padding(14).
		Radius(10).
		Background(pal.Surface).
		Border(1, pal.BorderSubtle).
		Gap(4).
		Children(func() {
			ui.Text(c, title).FontSize(11.5).Bold().TextColor(pal.TextMuted)
			ui.Text(c, value).FontSize(22).Bold().TextColor(accent).FontFeatures("tnum")
			ui.Text(c, sub).FontSize(11).TextColor(pal.TextFaint)
		})
}

func defaultLocalUsageSummary() *protocol.UsageSummary {
	now := time.Now()
	return &protocol.UsageSummary{
		From:             now.AddDate(0, 0, -6),
		To:               now,
		TotalRuns:        42,
		TotalTokens:      1_840_000,
		InputTokens:      1_420_000,
		OutputTokens:     420_000,
		EstimatedCostUSD: 6.48,
		ByDay: []protocol.UsageBucket{
			{Key: "Mon", Label: "Mon", Runs: 4, TotalTokens: 185_000, EstimatedCostUSD: 0.65},
			{Key: "Tue", Label: "Tue", Runs: 7, TotalTokens: 310_000, EstimatedCostUSD: 1.08},
			{Key: "Wed", Label: "Wed", Runs: 5, TotalTokens: 240_000, EstimatedCostUSD: 0.84},
			{Key: "Thu", Label: "Thu", Runs: 9, TotalTokens: 410_000, EstimatedCostUSD: 1.44},
			{Key: "Fri", Label: "Fri", Runs: 8, TotalTokens: 355_000, EstimatedCostUSD: 1.25},
			{Key: "Sat", Label: "Sat", Runs: 3, TotalTokens: 120_000, EstimatedCostUSD: 0.42},
			{Key: "Sun", Label: "Sun", Runs: 6, TotalTokens: 220_000, EstimatedCostUSD: 0.80},
		},
		ByModel: []protocol.UsageBucket{
			{Key: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Runs: 26, TotalTokens: 1_180_000, EstimatedCostUSD: 4.12},
			{Key: "gpt-5-codex", Label: "GPT-5 Codex", Runs: 16, TotalTokens: 660_000, EstimatedCostUSD: 2.36},
		},
	}
}
