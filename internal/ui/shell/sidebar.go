package shell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func runShellBackend(st *state.AppState, fn func(ctx context.Context) error) {
	if st == nil || st.Backend == nil || fn == nil {
		return
	}
	if st.Window() == nil {
		_ = fn(context.Background())
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = fn(ctx)
	}()
}

func runShellBackendResult(st *state.AppState, work func(ctx context.Context) error, apply func(err error)) {
	runShellBackendResultWithTimeout(st, 20*time.Second, work, apply)
}

func runShellBackendResultWithTimeout(st *state.AppState, timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if st == nil || st.Backend == nil || work == nil {
		return
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			apply(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			st.Dispatch(func() {
				apply(err)
			})
		}
	}()
}

func moveThreadToProject(st *state.AppState, threadID, projectID, mode, baseBranch string) {
	if st == nil || threadID == "" {
		return
	}
	pid := strings.TrimSpace(projectID)
	md := strings.TrimSpace(mode)
	bb := strings.TrimSpace(baseBranch)

	params := protocol.ThreadUpdateParams{
		ID:           threadID,
		ProjectID:    &pid,
		WorktreeMode: &md,
	}
	if bb != "" {
		params.BaseBranch = &bb
	}

	var (
		updated      protocol.Thread
		refreshedWTs []protocol.Worktree
		refreshed    bool
	)
	runShellBackendResult(st, func(ctx context.Context) error {
		th, err := st.Backend.UpdateThread(ctx, params)
		if err != nil {
			return err
		}
		updated = th
		var wtRes protocol.WorktreeListResult
		if werr := st.Backend.Call(ctx, protocol.MethodWorktreeList, protocol.WorktreeListParams{}, &wtRes); werr == nil {
			refreshedWTs = wtRes.Worktrees
			refreshed = true
		}
		return nil
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Failed to move thread", err.Error())
			return
		}
		if updated.ID == "" {
			updated.ID = threadID
		}
		if prev, ok := st.FindThread(threadID); ok {
			if updated.Title == "" {
				updated.Title = prev.Title
			}
			if updated.Kind == "" {
				updated.Kind = prev.Kind
			}
			if updated.Status == "" {
				updated.Status = prev.Status
			}
			if updated.ProjectID == "" && pid != "" {
				updated.ProjectID = pid
			}
			if updated.WorktreeMode == "" && md != "" {
				updated.WorktreeMode = md
			}
		}
		st.UpsertThread(updated)
		if refreshed {
			st.Worktrees = refreshedWTs
		}
		dest := "Scratch"
		if updated.ProjectID != "" {
			if name := sidebarProjectName(st, updated.ProjectID); name != "" {
				dest = name
			} else {
				dest = updated.ProjectID
			}
		}
		st.PushToast(state.ToastSuccess, "Thread moved", dest)
	})
}

func sidebarMoveTargetHosts(st *state.AppState, currentHostID string) []protocol.Host {
	if st == nil {
		return nil
	}
	curRemote := st.IsRemoteHost(currentHostID)
	out := make([]protocol.Host, 0, len(st.Hosts)+1)
	hasLocal := false
	for _, h := range st.Hosts {
		if h.IsLocal || h.Kind == protocol.HostKindLocal || h.ID == "local" {
			hasLocal = true
			if curRemote {
				out = append(out, h)
			}
			continue
		}
		if h.ID == "" || h.ID == currentHostID {
			continue
		}
		if h.Kind == protocol.HostKindSandbox {
			if h.Status != protocol.HostStatusError {
				out = append(out, h)
			}
			continue
		}
		if h.Status == protocol.HostStatusOnline || h.Status == protocol.HostStatusConnecting {
			out = append(out, h)
		}
	}
	if curRemote && !hasLocal {
		out = append([]protocol.Host{{
			ID:        "local",
			Name:      "Local Mac",
			Kind:      protocol.HostKindLocal,
			Transport: protocol.HostTransportLocal,
			Status:    protocol.HostStatusOnline,
			IsLocal:   true,
			Enabled:   true,
		}}, out...)
	}
	return out
}

func sidebarHostSubtitle(h protocol.Host) string {
	if h.IsLocal || h.Kind == protocol.HostKindLocal {
		return "This computer"
	}
	parts := make([]string, 0, 2)
	if h.Sandbox != nil && h.Sandbox.ProviderID != "" {
		parts = append(parts, state.SandboxProviderShortName(h.Sandbox.ProviderID))
	}
	if h.Status != "" {
		parts = append(parts, string(h.Status))
	}
	return strings.Join(parts, " · ")
}

func moveThreadToHost(st *state.AppState, threadID, targetHostID string) {
	if st == nil || threadID == "" || targetHostID == "" {
		return
	}
	params := protocol.ThreadMoveHostParams{
		ThreadID:          threadID,
		TargetHostID:      targetHostID,
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	}
	var res protocol.ThreadMoveHostResult
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadMoveHost, params, &res)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Failed to move thread", err.Error())
			return
		}
		if src, ok := st.FindThread(threadID); ok {
			src.Archived = true
		}
		if res.TargetThread.ID != "" {
			if res.TargetThread.HostID == "" && st.IsRemoteHost(targetHostID) {
				res.TargetThread.HostID = targetHostID
			}
			st.UpsertThread(res.TargetThread)
			st.OpenOrFocusThread(res.TargetThread.ID)
		}
		dest := st.HostDisplayName(targetHostID)
		body := "Moved to " + dest
		if len(res.Warnings) > 0 {
			body += " · Warning: " + strings.Join(res.Warnings, "; ")
		}
		st.PushToast(state.ToastSuccess, "Thread moved", body)
	})
}

func persistShellLayoutPrefs(st *state.AppState) {
	if st == nil {
		return
	}
	st.Preferences.ThemeMode = st.ThemeMode
	st.Preferences.SidebarOpen = st.Sidebar.Open
	st.Preferences.SidebarWidth = st.Sidebar.Width
	st.Preferences.SidebarLayout = string(st.Sidebar.Mode)
	st.Preferences.SidebarGroup = string(st.Sidebar.ThreadGrouping)
	st.Preferences.PagesAtTop = st.Sidebar.NavPosition == state.NavTop
	prefs := st.Preferences
	runShellBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, prefs)
		return err
	})
}

// SettingsRowEntry represents a searchable settings row in SettingsSidebar.
type SettingsRowEntry struct {
	Group    string
	Section  string
	RowID    string
	Title    string
	Keywords string
}

// SettingsSectionDef defines one page in Nova's local SettingsSidebar.
type SettingsSectionDef struct {
	Group string
	Slug  string
	Title string
	Icon  string
	Rows  []SettingsRowEntry
}

// SettingsCatalog returns the local-first Nova settings sections & searchable rows.
func SettingsCatalog() []SettingsSectionDef {
	return []SettingsSectionDef{
		{
			Group: "Personal", Slug: "general", Title: "General", Icon: "slider.horizontal.3",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "general", RowID: "sidebar-layout", Title: "Sidebar layout (Hybrid / Activity / Split)", Keywords: "sidebar captains threads split hybrid activity inbox snooze settle"},
				{Group: "Personal", Section: "general", RowID: "pages-position", Title: "Pages at top or bottom bar", Keywords: "nav pages top bottom"},
				{Group: "Personal", Section: "general", RowID: "external-editor", Title: "Open files in external editor", Keywords: "vscode cursor zed editor"},
				{Group: "Personal", Section: "general", RowID: "submit-behavior", Title: "Enter vs Cmd+Enter submit", Keywords: "enter submit composer"},
				{Group: "Personal", Section: "general", RowID: "gen-prompt-suggestions", Title: "Suggest next prompt", Keywords: "prompt suggestion predict tab ghost autocomplete captain"},
				{Group: "Personal", Section: "general", RowID: "gen-use-rift-worktrees", Title: "Use Rift for worktrees", Keywords: "rift worktree copy-on-write snapshot"},
			},
		},
		{
			Group: "Personal", Slug: "appearance", Title: "Appearance", Icon: "paintbrush",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "appearance", RowID: "themes", Title: "Themes & custom colors", Keywords: "themes presets custom colors palette accent dark light"},
				{Group: "Personal", Section: "appearance", RowID: "theme-mode", Title: "Light / Dark / System mode", Keywords: "dark light system theme themes presets custom colors palette"},
				{Group: "Personal", Section: "appearance", RowID: "code-font", Title: "Code font size", Keywords: "font monospace size"},
				{Group: "Personal", Section: "appearance", RowID: "diff-layout", Title: "Diff view (Split / Unified)", Keywords: "diff split unified"},
			},
		},
		{
			Group: "Personal", Slug: "profile", Title: "Profile", Icon: "person.crop.circle",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "profile", RowID: "git-identity", Title: "Local user name & email", Keywords: "profile author name email"},
			},
		},
		{
			Group: "Personal", Slug: "notifications", Title: "Notifications", Icon: "bell",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "notifications", RowID: "sys-notifs", Title: "System notifications", Keywords: "alerts macos notification"},
				{Group: "Personal", Section: "notifications", RowID: "completion-sound", Title: "Completion sound chime", Keywords: "audio sound chime bloom"},
			},
		},
		{
			Group: "Personal", Slug: "shortcuts", Title: "Shortcuts", Icon: "command",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "shortcuts", RowID: "keybinds", Title: "Keyboard shortcuts", Keywords: "hotkey keybind cmd"},
				{Group: "Personal", Section: "shortcuts", RowID: "option-meta", Title: "Terminal Option-as-Meta", Keywords: "terminal alt meta option"},
			},
		},
		{
			Group: "Personal", Slug: "models", Title: "Models & providers", Icon: "cpu",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "models", RowID: "providers", Title: "Claude & Codex CLI providers", Keywords: "claude codex anthropic openai"},
				{Group: "Personal", Section: "models", RowID: "default-model", Title: "Default model & effort", Keywords: "model effort reasoning"},
				{Group: "Personal", Section: "models", RowID: "compact-at", Title: "Auto-compaction thresholds", Keywords: "context tokens compact"},
				{Group: "Personal", Section: "models", RowID: "busy-delivery", Title: "Messages sent while the agent is working (Steer / Queue)", Keywords: "steer queue busy running follow-up message interrupt send"},
			},
		},
		{
			Group: "Personal", Slug: "projects", Title: "Projects & setup", Icon: "folder",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "projects", RowID: "repos", Title: "Linked local repositories", Keywords: "git repo checkout path"},
				{Group: "Personal", Section: "projects", RowID: "setup-scripts", Title: "Setup scripts & hooks", Keywords: "install run script"},
				{Group: "Personal", Section: "projects", RowID: "env-vars", Title: "Environment variables", Keywords: "env secret keychain"},
			},
		},
		{
			Group: "Personal", Slug: "devices", Title: "Machines & sandboxes", Icon: "laptopcomputer",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "devices", RowID: "active-hub", Title: "Active Hub (Control Server)", Keywords: "hub vps remote server control pair switch local daemon"},
				{Group: "Personal", Section: "devices", RowID: "keep-awake", Title: "Keep awake while running", Keywords: "machines hosts remote ssh tailscale sandbox boat docker daytona sprites e2b keep awake sleep caffeinate worktree"},
				{Group: "Personal", Section: "devices", RowID: "worktree-dir", Title: "Clone & worktree folders", Keywords: "machines worktree clone directory"},
				{Group: "Personal", Section: "devices", RowID: "remote-machines", Title: "Remote computers & Tailscale", Keywords: "machines hosts remote ssh tailscale pair connect peer"},
				{Group: "Personal", Section: "devices", RowID: "sandbox-providers", Title: "Sandbox providers (BYOA/K)", Keywords: "sandbox boat docker daytona sprites e2b api key byok"},
				{Group: "Personal", Section: "devices", RowID: "managed-sandboxes", Title: "Managed sandboxes", Keywords: "sandbox boat docker daytona sprites e2b vm container fork snapshot"},
			},
		},
		{
			Group: "Personal", Slug: "import", Title: "Import sessions", Icon: "square.and.arrow.down",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "import", RowID: "import-cli", Title: "Import Claude Code / Codex sessions", Keywords: "import migrate history"},
			},
		},
		{
			Group: "Agent", Slug: "instructions", Title: "Instructions", Icon: "doc.text",
			Rows: []SettingsRowEntry{
				{Group: "Agent", Section: "instructions", RowID: "agents-md", Title: "Global & AGENTS.md instructions", Keywords: "system prompt rules agents.md"},
			},
		},
		{
			Group: "Agent", Slug: "threads", Title: "Threads", Icon: "bubble.left.and.bubble.right",
			Rows: []SettingsRowEntry{
				{Group: "Agent", Section: "threads", RowID: "title-gen", Title: "Title generation prompt", Keywords: "title auto generate"},
				{Group: "Agent", Section: "threads", RowID: "subagent-limits", Title: "Concurrent subagents & depth", Keywords: "subagent limit concurrency"},
			},
		},
		{
			Group: "Agent", Slug: "git", Title: "Git & pull requests", Icon: "arrow.triangle.branch",
			Rows: []SettingsRowEntry{
				{Group: "Agent", Section: "git", RowID: "branch-prefix", Title: "Branch prefix & signed commits", Keywords: "git branch gpg sign"},
				{Group: "Agent", Section: "git", RowID: "pr-defaults", Title: "Open PRs as draft / ready", Keywords: "pr github gh draft"},
			},
		},
		{
			Group: "Workspace", Slug: "issue-states", Title: "Issue states", Icon: "checklist",
			Rows: []SettingsRowEntry{
				{Group: "Workspace", Section: "issue-states", RowID: "kanban-states", Title: "Custom Kanban columns & prefix", Keywords: "issue kanban states prefix"},
			},
		},
		{
			Group: "Workspace", Slug: "usage", Title: "Usage & cost", Icon: "chart.bar",
			Rows: []SettingsRowEntry{
				{Group: "Workspace", Section: "usage", RowID: "token-usage", Title: "Local token & cost breakdown", Keywords: "usage tokens cost stats"},
			},
		},
	}
}

// LeftSidebar renders Nova's resizable left sidebar, automatically swapping
// between AppSidebar on normal routes and SettingsSidebar on settings routes.
func LeftSidebar(st *state.AppState) ui.Element {
	if st.ActiveRoute().IsSettings() {
		return SettingsSidebar(st)
	}
	return AppSidebar(st)
}

// AppSidebar renders Nova's primary workspace sidebar: 44px header with
// Hybrid/Split mode toggle + Search + New Thread, optional Top Nav,
// collapsible Captains section (in Hybrid mode) above grouped SidebarThreads
// (Flat / Projects / Folders), and Bottom icon nav footer.
func AppSidebar(st *state.AppState) ui.Element {
	c := ui.Current()
	p := theme.Current()

	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	sb := ui.Column().Key("app-sidebar").
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, 8, 0, 8), style.Gap(2), style.Background(p.Chrome))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	act := ui.Local(sb, sidebarActivityStateKey{}, func() sidebarActivityState {
		return sidebarActivityState{rowFx: make(map[string]rowGagFx)}
	})

	sb.Children(func() {
		// 44px Sidebar Header
		ui.Row().Key("sb-header").
			Style(style.Width(style.Fill), style.Height(theme.HeaderHeight), style.Padding(0, 2), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(4), style.NoShrink(true)).
			Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if st.Sidebar.Mode == state.SidebarSplit {
					// Split mode: Nova segmented Threads | Captains toggle (bg-secondary track + bg-card thumb)
					// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Key("sb-split-toggle").
						Style(style.Padding(2), style.Radius(theme.CardRadius), style.Background(p.Hover), style.Gap(2)).
						Children(func() {
							renderMiniSegment("sb-seg-threads", "Threads", st.Sidebar.ActiveSplitTab == state.SplitTabThreads, func() {
								st.Sidebar.ActiveSplitTab = state.SplitTabThreads
							})
							renderMiniSegment("sb-seg-captains", "Captains", st.Sidebar.ActiveSplitTab == state.SplitTabCaptains, func() {
								st.Sidebar.ActiveSplitTab = state.SplitTabCaptains
							})
						})
				} else {
					// Hybrid mode: Nova home logo button
					// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
					brand := ui.ButtonBase().Key("sb-brand").
						Style(style.Height(theme.SizeDefault.Height()), style.Padding(0, theme.Space6), style.Radius(theme.RowRadius), style.Align(style.Center), style.Gap(6), style.Cursor(style.CursorPointer)).
						Transition(theme.HoverFade).
						Label("Nova Home")
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if brand.Hovered() {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						brand.Background(p.Hover)
					}
					brand.OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteNew})
					})
					brand.Children(func() {
						theme.AppLogo(22)
						theme.Label(theme.BodyStrong, "Glitched Nova", p.Text).SingleLine()
					})
				}

				ui.Row().Style(style.Align(style.Center), style.Gap(2)).Children(func() {
					// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
					theme.IconButton(c.Key("sb-search-btn"), "magnifyingglass", "Search (⌘K)", false).
						OnClick(func() {
							st.ToggleCommandPalette(state.CmdModeSearch)
						})
					theme.IconButton(c.Key("sb-new-thread-btn"), "square.and.pencil", "New Thread (⌘N)", false).
						OnClick(func() {
							st.Navigate(state.Route{Kind: state.RouteNew})
						})
				})
			})

		// Optional Top Nav Pages mode
		if st.Sidebar.NavPosition == state.NavTop {
			renderTopNavPages(st)
		}

		// Filter & View Controls row (filter input + grouping/layout popover)
		ui.Row().Key("sb-filter-row").
			Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4), style.Padding(0, 0, theme.Space4, 0), style.NoShrink(true)).
			Children(func() {
				theme.Field(c.Key("sb-thread-filter"), &st.Sidebar.ThreadFilter, theme.FieldSpec{}).
					Bind(&st.Sidebar.FilterInputHandle).
					Placeholder("Filter threads...").
					Grow(1)

				optsBtn := theme.IconButton(c.Key("sb-view-opts"), "ellipsis", "Sidebar display options", false)
				optsBtn.PopoverMenuButton(func(m *ui.Menu) {
					if m.Item("Activity").Radio(st.Sidebar.Mode == state.SidebarModeActivity).Chosen() {
						st.Sidebar.Mode = state.SidebarModeActivity
						persistShellLayoutPrefs(st)
					}
					if m.Item("Hybrid").Radio(st.Sidebar.Mode == state.SidebarHybrid).Chosen() {
						st.Sidebar.Mode = state.SidebarHybrid
						persistShellLayoutPrefs(st)
					}
					if m.Item("Split Threads / Captains").Radio(st.Sidebar.Mode == state.SidebarSplit).Chosen() {
						st.Sidebar.Mode = state.SidebarSplit
						persistShellLayoutPrefs(st)
					}
					m.Separator()
					m.Submenu("Group threads by", func(m *ui.Menu) {
						if m.Item("Flat").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupFlat).Chosen() {
							st.Sidebar.ThreadGrouping = state.GroupFlat
							if st.Sidebar.Mode == state.SidebarModeActivity {
								st.Sidebar.Mode = state.SidebarHybrid
							}
							persistShellLayoutPrefs(st)
						}
						if m.Item("Projects").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupProjects).Chosen() {
							st.Sidebar.ThreadGrouping = state.GroupProjects
							if st.Sidebar.Mode == state.SidebarModeActivity {
								st.Sidebar.Mode = state.SidebarHybrid
							}
							persistShellLayoutPrefs(st)
						}
						if m.Item("Folders").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupFolders).Chosen() {
							st.Sidebar.ThreadGrouping = state.GroupFolders
							if st.Sidebar.Mode == state.SidebarModeActivity {
								st.Sidebar.Mode = state.SidebarHybrid
							}
							persistShellLayoutPrefs(st)
						}
					})
					m.Separator()
					if m.Item("Pages at top").Checked(st.Sidebar.NavPosition == state.NavTop).Chosen() {
						if st.Sidebar.NavPosition == state.NavTop {
							st.Sidebar.NavPosition = state.NavBottom
						} else {
							st.Sidebar.NavPosition = state.NavTop
						}
						persistShellLayoutPrefs(st)
					}
					m.Separator()
					if m.Item("Add project…").Chosen() {
						st.OpenAddProjectModal("", "", nil)
					}
				}, ui.PopoverMenuButtonOptions{
					At:   style.AnchorBottomEnd,
					Self: style.AnchorTopEnd,
				})
			})

		var activityBuckets [4][]protocol.Thread
		if st.Sidebar.Mode == state.SidebarModeActivity {
			activityBuckets = collectActivityBuckets(st, act, filteredSidebarThreads(st))
		}

		// Scrollable Threads / Captains list
		ui.ScrollView().Key("sb-threads-scroll").
			TrackScroll(&st.Sidebar.ScrollState).
			Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Gap(2)).
			Children(func() {
				switch st.Sidebar.Mode {
				case state.SidebarSplit:
					if st.Sidebar.ActiveSplitTab == state.SplitTabCaptains {
						renderSidebarCaptains(st, false)
					} else {
						renderSidebarThreads(st, act)
					}
				case state.SidebarModeActivity:
					// Activity mode keeps Captains at the top and Inbox / Working / Snoozed
					// inside the top scroll area, while Settled is pinned below.
					renderSidebarCaptains(st, true)
					renderSidebarActivity(st, act, activityBuckets)
				default:
					// Hybrid mode keeps Captains completely separate at the top.
					renderSidebarCaptains(st, true)
					renderSidebarThreads(st, act)
				}
			})

		// Pin Settled to the bottom of the Activity sidebar above the footer divider.
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if st.Sidebar.Mode == state.SidebarModeActivity && len(activityBuckets[actCatSettled]) > 0 {
			theme.Divider()
			ui.Column().Key("sb-activity-settled-bottom").
				Style(style.Width(style.Fill), style.Padding(4, 0, 2, 0), style.NoShrink(true)).
				Children(func() {
					renderActivitySection(st, act, activitySettledSection, activityBuckets[actCatSettled])
				})
		}

		theme.Divider()

		// Sidebar Footer (Bottom Icon Nav bar + Settings)
		renderSidebarFooter(st)
	})

	return sb
}

func renderMiniSegment(key, label string, active bool, onClick func()) {
	p := theme.Current()
	// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	btn := ui.ButtonBase().Key(key).
		Style(style.Height(theme.SizeCompact.Height()), style.Padding(0, theme.Space8), style.Radius(theme.ControlRadius), style.Align(style.Center), style.Justify(style.Center)).
		Transition(theme.PressFade).
		Label(label)
	fg := p.TextSecondary
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if active {
		// TODO(mygo 1.0): .Shadow is an attribute now: put s.Shadow(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		btn.Background(p.Thumb).Border(theme.HairlineWidth, p.Border).Shadow(0, 1, 2, 0, p.ShadowKey)
		fg = p.Text
	} else if btn.Hovered() {
		fg = p.Text
	}
	btn.OnClick(onClick)
	btn.Children(func() {
		theme.Label(theme.SmallStrong, label, fg).SingleLine()
	})
}

func navPageMatchesRoute(pageRoute, activeKind state.RouteKind) bool {
	if activeKind == pageRoute {
		return true
	}
	return pageRoute == state.RouteDrive && (activeKind == state.RouteMemory || activeKind == state.RouteExplore)
}

// navPageCount is the count badge a top-nav page shows: open issues, open
// pull requests, and the threads that need you.
func navPageCount(st *state.AppState, route state.RouteKind) int {
	switch route {
	case state.RouteIssues:
		return st.OpenIssuesCount()
	case state.RoutePulls:
		n := 0
		for _, pr := range st.Pulls {
			if pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft {
				n++
			}
		}
		return n
	case state.RouteThreads:
		return len(AttentionThreads(st))
	}
	return 0
}

func renderTopNavPages(st *state.AppState) {
	p := theme.Current()
	activeRoute := st.ActiveRoute()

	ui.Column().Key("sb-top-nav").Style(style.Width(style.Fill), style.Gap(1), style.Padding(0, 0, theme.Space6, 0), style.NoShrink(true)).Children(func() {
		for _, page := range st.Sidebar.NavPages {
			if !page.Visible {
				continue
			}
			pg := page
			isCurrent := navPageMatchesRoute(pg.Route, activeRoute.Kind)
			row := theme.ListRow("topnav-"+pg.ID, theme.ListRowSpec{Height: 30, Selected: isCurrent}).Label(pg.Label)
			fg := p.TextSecondary
			if isCurrent {
				fg = p.Text
			}
			row.OnClick(func() {
				st.Navigate(state.Route{Kind: pg.Route})
			})
			row.Children(func() {
				theme.Icon(pg.Icon, theme.IconRow, fg)
				theme.Label(theme.Body, pg.Label, fg).SingleLine().Grow(1)
				n := navPageCount(st, pg.Route)
				switch {
				case n == 0:
				case pg.Route == state.RouteThreads:
					theme.TonalChip(theme.ToneWarning, fmt.Sprintf("%d", n))
				default:
					theme.CountChip(n)
				}
			})
		}
	})
}

func captainCrewStats(st *state.AppState, capThread protocol.Thread) (crewCount, activeCrew int) {
	seen := make(map[string]struct{})
	for _, th := range st.Threads {
		if th.Archived || th.ID == capThread.ID || th.CaptainID != capThread.ID {
			continue
		}
		seen[th.ID] = struct{}{}
		crewCount++
		if th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusWaiting || th.NeedsAttention {
			activeCrew++
		}
	}
	if capThread.CaptainMeta != nil {
		for _, cid := range capThread.CaptainMeta.CrewIDs {
			if cid == "" || cid == capThread.ID {
				continue
			}
			if _, ok := seen[cid]; !ok {
				seen[cid] = struct{}{}
				crewCount++
			}
		}
	}
	return crewCount, activeCrew
}

// sidebarGroupHeader builds a collapsible group heading in the SectionLabel
// language: caption title, faint tabular count, and a chevron that shows only
// while the heading is hovered or the group is collapsed. Ask Clicked on it.
func sidebarGroupHeader(key, title string, count int, showCount, collapsed bool) ui.Element {
	p := theme.Current()
	// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	hdr := ui.ButtonBase().Key(key).
		Style(style.Height(theme.SizeDefault.Height()), style.Padding(0, theme.Space8), style.Radius(theme.RowRadius), style.Align(style.Center), style.Gap(theme.Space6), style.Cursor(style.CursorPointer)).
		Transition(theme.HoverFade).
		Label(title)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := hdr.Hovered()
	titleColor := p.TextMuted
	if hovered {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		hdr.Background(p.Hover)
		titleColor = p.TextSecondary
	}
	hdr.Children(func() {
		theme.Label(theme.Caption, title, titleColor).SingleLine()
		if showCount {
			theme.Tabular(theme.Label(theme.Caption, fmt.Sprintf("%d", count), p.TextFaint)).SingleLine()
		}
		ui.Box().Style(style.Grow(1))
		if hovered || collapsed {
			chev := "chevron.down"
			if collapsed {
				chev = "chevron.right"
			}
			theme.Icon(chev, 10, p.TextFaint)
		}
	})
	return hdr
}

func renderSidebarCaptains(st *state.AppState, collapsible bool) {
	p := theme.Current()
	filter := strings.ToLower(strings.TrimSpace(st.Sidebar.ThreadFilter))

	totalCaptains := 0
	visible := make([]protocol.Thread, 0, len(st.Captains))
	for _, capThread := range st.Captains {
		if capThread.Archived {
			continue
		}
		totalCaptains++
		if filter != "" {
			hay := capThread.Title + " " + capThread.Code + " " + capThread.Branch
			if capThread.CaptainMeta != nil {
				hay += " " + capThread.CaptainMeta.Alias + " " + capThread.CaptainMeta.Description
			}
			if !strings.Contains(strings.ToLower(hay), filter) {
				continue
			}
		}
		visible = append(visible, capThread)
	}

	const groupKey = "captains"
	collapsed := collapsible && st.Sidebar.CollapsedGroups[groupKey]

	if collapsible {
		ui.Row().Key("sb-captains-hdr").
			Style(style.Width(style.Fill), style.Padding(theme.Space4, 0, 0, 0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(4)).
			Children(func() {
				toggle := sidebarGroupHeader("tgrp-"+groupKey, "Captains", len(visible), totalCaptains > 0, collapsed).Style(style.Grow(1))
				toggle.OnClick(func() {
					if st.Sidebar.CollapsedGroups == nil {
						st.Sidebar.CollapsedGroups = make(map[string]bool)
					}
					st.Sidebar.CollapsedGroups[groupKey] = !collapsed
				})

				theme.Button("sb-new-captain", theme.ButtonSpec{
					Variant: theme.ButtonGhost,
					Size:    theme.SizeCompact,
					Icon:    "plus",
					Tooltip: "New Captain",
					Active:  st.ShowNewCaptainModal,
				}).OnClick(func() {
					st.OpenNewCaptainModal()
				})
			})
	} else {
		theme.SectionLabel(theme.SectionLabelSpec{Title: "Captains", Trailing: func() {
			theme.Button("sb-new-captain", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "plus", Tooltip: "New Captain", Active: st.ShowNewCaptainModal}).
				OnClick(func() { st.OpenNewCaptainModal() })
		}})
	}

	if collapsed {
		return
	}

	if totalCaptains == 0 {
		renderCreateCaptainRow(st)
		return
	}

	if len(visible) == 0 {
		theme.Label(theme.Small, "No captains match filter", p.TextFaint).Padding(theme.Space4, 10)
		return
	}

	for _, capThread := range visible {
		renderCaptainRow(st, capThread)
	}
}

func renderCreateCaptainRow(st *state.AppState) {
	p := theme.Current()
	row := theme.ListRow("sb-create-captain-row", theme.ListRowSpec{Selected: st.ShowNewCaptainModal}).
		Label("Create a Captain…")
	fg := p.TextMuted
	if st.ShowNewCaptainModal || row.Hovered() {
		fg = p.TextSecondary
	}
	row.OnClick(func() {
		st.OpenNewCaptainModal()
	})
	row.Children(func() {
		theme.Icon("sparkles", theme.IconControl, p.AccentInk)
		theme.Label(theme.Body, "Create a Captain…", fg).SingleLine().Grow(1)
	})
}

func deleteCaptainThread(st *state.AppState, captainID, title string) {
	if st == nil || captainID == "" {
		return
	}
	if state.IsPendingLaunchID(captainID) {
		st.DismissPendingLaunch(captainID)
		return
	}
	hostID := ""
	if th, ok := st.FindThread(captainID); ok {
		hostID = strings.TrimSpace(th.HostID)
	}
	isSandboxHost := false
	if hostID != "" {
		if h, ok := st.HostByID(hostID); ok && h.Kind == protocol.HostKindSandbox {
			isSandboxHost = true
		} else {
			for _, sb := range st.Sandboxes {
				if sb.HostID == hostID {
					isSandboxHost = true
					break
				}
			}
		}
	}

	if isSandboxHost {
		var childIDs []string
		for _, th := range st.Threads {
			if th.ID != "" && th.ID != captainID && th.HostID == hostID && (th.CaptainID == captainID || th.ParentThreadID == captainID) {
				childIDs = append(childIDs, th.ID)
			}
		}
		for _, cid := range childIDs {
			st.RemoveThread(cid)
		}
	}
	st.RemoveThread(captainID)

	prunedSandbox := false
	if isSandboxHost && hostID != "" {
		hasRemaining := false
		for _, th := range st.Threads {
			if !th.Archived && th.HostID == hostID {
				hasRemaining = true
				break
			}
		}
		if !hasRemaining {
			for _, cp := range st.Captains {
				if !cp.Archived && cp.HostID == hostID {
					hasRemaining = true
					break
				}
			}
		}
		if !hasRemaining {
			for _, sb := range slices.Clone(st.Sandboxes) {
				if sb.HostID == hostID {
					st.RemoveSandbox(sb.ID)
				}
			}
			st.RemoveHost(hostID)
			prunedSandbox = true
		}
	}

	toastTitle := "Captain deleted"
	if prunedSandbox {
		toastTitle = "Captain and linked sandbox deleted"
	}
	st.PushToast(state.ToastInfo, toastTitle, title)
	runShellBackendResult(st, func(ctx context.Context) error {
		err := st.Backend.DeleteThread(ctx, captainID)
		if errors.Is(err, state.ErrBackendUnavailable) {
			err = st.Backend.Call(ctx, protocol.MethodThreadDelete, protocol.IDParams{ID: captainID}, nil)
		}
		return err
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			st.PushToast(state.ToastError, "Failed to delete Captain", err.Error())
		}
	})
}

func retryCaptainThread(st *state.AppState, capThread protocol.Thread) {
	if st == nil || capThread.ID == "" {
		return
	}
	captainID := capThread.ID
	if pl := st.PendingLaunch(captainID); pl != nil && pl.RetryFn != nil {
		pl.RetryFn()
		return
	}
	delete(st.ThreadErrors, captainID)
	st.SetThreadStatus(captainID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying Captain", capThread.Title)

	if msgID := st.LastUserMessageID(captainID); msgID != "" {
		runShellBackend(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
				ThreadID:  captainID,
				MessageID: msgID,
			}, nil)
		})
		return
	}
	params := protocol.MessageSendParams{
		ThreadID:       captainID,
		Text:           "Retry starting this Captain session and report your status.",
		ProviderID:     capThread.ProviderID,
		ModelID:        capThread.ModelID,
		Effort:         capThread.Effort,
		Speed:          capThread.Speed,
		PermissionMode: protocol.PermissionFullAccess,
	}
	runShellBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.SendMessage(ctx, params)
		if errors.Is(err, state.ErrBackendUnavailable) {
			return st.Backend.Call(ctx, protocol.MethodMessageSend, params, nil)
		}
		return err
	})
}

func renderCaptainRow(st *state.AppState, capThread protocol.Thread) {
	c := ui.Current()
	p := theme.Current()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == capThread.ID
	crewCount, activeCrew := captainCrewStats(st, capThread)

	title := capThread.Title
	if title == "" {
		title = "Untitled captain"
	}

	isError := capThread.Status == protocol.ThreadStatusError
	errMsg := ""
	if isError {
		errMsg = st.ThreadErrorMessage(capThread)
	}

	row := ui.Row().Key("crow-cap-"+capThread.ID).
		Style(style.Width(style.Fill), style.Padding(0, theme.Space6, 0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.Cursor(style.CursorPointer), style.NoShrink(true))
	theme.StyleListRow(row, p, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: isSelected, AccentBar: true})

	needsAttention := capThread.NeedsAttention || capThread.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(capThread.ID)) > 0
	if isError {
		tipDetail := errMsg
		if tipDetail == "" {
			tipDetail = "Captain run failed."
		}
		row.Tooltip(tipDetail + "\n" + state.ErrorRecoveryHint(errMsg))
	} else if needsAttention {
		row.Tooltip(st.AttentionTooltip(capThread))
	}

	fg := p.TextSecondary
	if capThread.UnreadCount > 0 || isSelected {
		fg = p.Text
	}

	captainID := capThread.ID
	pendingLaunch := st.PendingLaunch(captainID)
	isPending := state.IsPendingLaunchID(captainID)
	row.PopoverMenu(func(m *ui.Menu) {
		if m.Item("Open in New Tab").Chosen() {
			st.NewTab(state.Route{Kind: state.RouteThread, ID: captainID})
		}
		if !isPending {
			if m.Item("Rename…").Chosen() {
				st.BeginThreadRename(captainID, state.RenameSurfaceSidebar)
			}
		}
		if isError {
			if m.Item("Retry").Chosen() {
				retryCaptainThread(st, capThread)
				st.OpenOrFocusThread(captainID)
			}
		}
		if !isPending {
			if m.Item("Demote to Thread").Chosen() {
				st.Captains = slices.DeleteFunc(st.Captains, func(t protocol.Thread) bool { return t.ID == captainID })
				if th, ok := st.FindThread(captainID); ok {
					th.Kind = protocol.ThreadKindThread
					th.CaptainMeta = nil
				}
				runShellBackend(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodCaptainDemote, protocol.IDParams{ID: captainID}, nil)
				})
				st.PushToast(state.ToastInfo, "Captain demoted", "Converted back to a standard thread")
			}
			m.Separator()
			if m.Item("Archive").Danger().Chosen() {
				for i := range st.Captains {
					if st.Captains[i].ID == captainID {
						st.Captains[i].Archived = true
					}
				}
				for i := range st.Threads {
					if st.Threads[i].ID == captainID {
						st.Threads[i].Archived = true
					}
				}
				runShellBackend(st, func(ctx context.Context) error {
					return st.Backend.ArchiveThread(ctx, captainID, true)
				})
			}
		} else {
			m.Separator()
		}
		if m.Item("Delete").Danger().Chosen() {
			deleteCaptainThread(st, captainID, title)
		}
	})

	renaming := st.Rename.Editing(captainID, state.RenameSurfaceSidebar)
	row.Children(func() {
		// While renaming, a plain row hosts the field so its clicks don't open the thread.
		var openBtn ui.Element
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if renaming {
			openBtn = ui.Row().Key("crow-cap-edit-" + captainID)
		} else {
			openBtn = ui.ButtonBase().Key("crow-cap-open-" + captainID).
				Style(style.Cursor(style.CursorPointer)).
				Label(title).
				OnClick(func() {
					st.OpenOrFocusThread(captainID)
				})
		}
		openBtn.Grow(1).
			Shrink(1).
			FillHeight().
			AlignItems(style.Center).
			Gap(8)

		openBtn.Children(func() {
			// Captain avatar face
			// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().
				Size(24, 24).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), style.Background(p.Hover), style.NoShrink(true)).
				Children(func() {
					if capThread.CaptainMeta != nil && capThread.CaptainMeta.AvatarEmoji != "" {
						theme.Label(theme.Body, capThread.CaptainMeta.AvatarEmoji, p.Text).SingleLine()
					} else {
						theme.Icon("sparkles", 13, p.AccentInk)
					}
				})

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				// Line 1: Title + status spinner/dot
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					if renaming {
						spec := theme.BodyStrong.Spec()
						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
						theme.InlineEdit(c.Key("crow-cap-rename-"+captainID), &st.Rename.Draft, theme.InlineEditOptions{
							Label:      "Captain name",
							MaxLength:  state.MaxThreadTitleLen,
							FontSize:   spec.Size,
							FontWeight: spec.Weight,
							OnCommit:   st.CommitThreadRename,
							OnCancel:   func() { st.CancelThreadRenameFor(captainID, state.RenameSurfaceSidebar) },
						})
					} else {
						theme.Label(theme.BodyStrong, title, fg).SingleLine().Grow(1).Shrink(1)
					}
					// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					switch {
					case capThread.Status == protocol.ThreadStatusWorking:
						theme.Spinner(12, p.AccentInk)
					case isError:
						theme.Dot(p.Danger)
					case needsAttention:
						theme.Dot(p.Warning)
					case capThread.UnreadCount > 0:
						// TODO(mygo 1.0): .Border(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Size(7, 7).Style(style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
					}
				})

				// Line 2: Status/crew subtitle
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					switch {
					case pendingLaunch != nil && !pendingLaunch.Failed:
						stepLbl := st.ActivePendingStepLabel(captainID)
						if stepLbl == "" {
							stepLbl = "Setting up…"
						}
						theme.Label(theme.Small, stepLbl, p.AccentInk).SingleLine()
					case needsAttention:
						theme.Label(theme.Small, st.AttentionLabel(capThread), p.WarningInk).SingleLine()
					case isError:
						sub := "Error · Click for options"
						if summary := state.CompactErrorSummary(errMsg, 44); summary != "" {
							sub = "Error · " + summary
						}
						theme.Label(theme.Small, sub, p.DangerInk).SingleLine()
					case crewCount > 0 && (activeCrew > 0 || capThread.Status == protocol.ThreadStatusWorking):
						theme.Label(theme.Small, fmt.Sprintf("%d crew", crewCount), p.TextMuted).SingleLine()
						theme.Dot(p.Success)
					case crewCount > 0:
						theme.Label(theme.Small, fmt.Sprintf("%d crew", crewCount), p.TextMuted).SingleLine()
					case capThread.Status == protocol.ThreadStatusWorking:
						theme.Label(theme.Small, "Active", p.AccentInk).SingleLine()
					default:
						sub := "Captain"
						if capThread.CaptainMeta != nil && capThread.CaptainMeta.Alias != "" {
							sub = "@" + capThread.CaptainMeta.Alias
						}
						theme.Label(theme.Small, sub, p.TextMuted).SingleLine()
					}
				})
			})
		})

		if isError {
			delBtn := theme.Button("crow-cap-del-"+captainID, theme.ButtonSpec{
				Variant: theme.ButtonDanger,
				Size:    theme.SizeCompact,
				Icon:    "trash",
				Tooltip: "Delete " + title,
			})
			delBtn.OnClick(func() {
				deleteCaptainThread(st, captainID, title)
			})
		}
	})
}

func filteredSidebarThreads(st *state.AppState) []protocol.Thread {
	filter := strings.ToLower(strings.TrimSpace(st.Sidebar.ThreadFilter))
	filtered := make([]protocol.Thread, 0, len(st.Threads))
	for _, th := range st.Threads {
		if th.Archived || th.Kind == protocol.ThreadKindCaptain {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(th.Title+" "+th.Code+" "+th.Branch), filter) {
			continue
		}
		filtered = append(filtered, th)
	}
	return filtered
}

func renderSidebarThreads(st *state.AppState, act *sidebarActivityState) {
	p := theme.Current()
	filter := strings.ToLower(strings.TrimSpace(st.Sidebar.ThreadFilter))
	filtered := filteredSidebarThreads(st)

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(filtered) == 0 {
		msg := "No threads yet"
		if filter != "" {
			msg = "No threads match filter"
		}
		ui.Column().Style(style.Width(style.Fill), style.Padding(16, 10), style.Gap(6)).Children(func() {
			theme.Label(theme.Small, msg, p.TextSecondary)
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Keycap("⌘N")
				theme.Label(theme.Small, "Start a conversation", p.TextMuted)
			})
			if st.Sidebar.ThreadGrouping == state.GroupProjects && filter == "" {
				renderSidebarAddProjectButton(st)
			}
		})
		return
	}

	switch st.Sidebar.ThreadGrouping {
	case state.GroupProjects:
		renderThreadsByProject(st, act, filtered)
	case state.GroupFolders:
		renderThreadsByFolder(st, act, filtered)
	default:
		renderThreadsFlat(st, act, filtered)
	}
}

func renderThreadsFlat(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) {
	var pinned, asks, working, settled, automations, recent []protocol.Thread
	for _, th := range threads {
		switch {
		case th.Pinned:
			pinned = append(pinned, th)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			asks = append(asks, th)
		case th.Status == protocol.ThreadStatusWorking:
			working = append(working, th)
		case th.Kind == protocol.ThreadKindAutomation:
			automations = append(automations, th)
		case th.Settled || th.Disposition == protocol.DispositionSettled:
			settled = append(settled, th)
		default:
			recent = append(recent, th)
		}
	}

	renderThreadGroup(st, act, "pinned", "Pinned", pinned)
	renderThreadGroup(st, act, "asks", "Needs you", asks)
	renderThreadGroup(st, act, "working", "Working", working)
	renderThreadGroup(st, act, "recent", "Recent", recent)
	renderThreadGroup(st, act, "settled", "Settled", settled)
	renderThreadGroup(st, act, "automations", "Automations", automations)
}

func renderThreadsByProject(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) {
	byProj := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byProj[th.ProjectID] = append(byProj[th.ProjectID], th)
	}
	for _, proj := range st.Projects {
		list := byProj[proj.ID]
		if len(list) == 0 {
			continue
		}
		renderThreadGroupWithMenu(st, act, "proj-"+proj.ID, proj.Name, list, func(m *ui.Menu) {
			buildProjectGroupMenu(m, st, proj.ID)
		})
		delete(byProj, proj.ID)
	}
	// Threads whose project was removed (or isn't loaded) fall back to Scratch
	// so they never silently disappear from the grouped view. A single pass
	// over threads keeps the incoming sort order.
	var scratch []protocol.Thread
	for _, th := range threads {
		if !slices.ContainsFunc(st.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID }) {
			scratch = append(scratch, th)
		}
	}
	if len(scratch) > 0 {
		renderThreadGroup(st, act, "proj-none", "Scratch", scratch)
	}
	renderSidebarAddProjectButton(st)
}

func renderSidebarAddProjectButton(st *state.AppState) {
	p := theme.Current()
	addBtn := theme.ListRow("sb-add-project-btn", theme.ListRowSpec{Height: theme.SizeDefault.Height()}).
		Margin(theme.Space4, 0, 0, 0).
		Label("+ Add project")
	addBtn.OnClick(func() {
		st.OpenAddProjectModal("", "", nil)
	})
	fg := p.TextMuted
	if addBtn.Hovered() {
		fg = p.TextSecondary
	}
	addBtn.Children(func() {
		theme.Icon("folder.badge.plus", theme.IconControl, fg)
		theme.Label(theme.Small, "+ Add project", fg).SingleLine()
	})
}

// DragSidebarThread is the typed drag payload for moving a thread between
// sidebar folders (or unfiling it) via drag-and-drop.
type DragSidebarThread struct {
	ThreadID string
}

func moveThreadToFolder(st *state.AppState, threadID, targetFolderID string) {
	if st == nil || threadID == "" {
		return
	}
	th, ok := st.FindThread(threadID)
	if !ok {
		return
	}
	prevFolderID := th.FolderID
	if prevFolderID == targetFolderID {
		return
	}
	// Optimistic local state update across both Threads and Captains caches.
	th.FolderID = targetFolderID
	for i := range st.Threads {
		if st.Threads[i].ID == threadID {
			st.Threads[i].FolderID = targetFolderID
		}
	}
	for i := range st.Captains {
		if st.Captains[i].ID == threadID {
			st.Captains[i].FolderID = targetFolderID
		}
	}

	if targetFolderID != "" {
		runShellBackend(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodFolderAssign, protocol.FolderThreadParams{
				FolderID: targetFolderID,
				ThreadID: threadID,
			}, nil)
		})
	} else if prevFolderID != "" {
		runShellBackend(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodFolderUnassign, protocol.FolderThreadParams{
				FolderID: prevFolderID,
				ThreadID: threadID,
			}, nil)
		})
	}
}

func renderThreadsByFolder(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) {
	knownFolder := make(map[string]bool, len(st.Folders))
	for _, fld := range st.Folders {
		knownFolder[fld.ID] = true
	}
	byFolder := make(map[string][]protocol.Thread)
	for _, th := range threads {
		fid := th.FolderID
		if fid != "" && !knownFolder[fid] {
			fid = ""
		}
		byFolder[fid] = append(byFolder[fid], th)
	}
	for _, fld := range st.Folders {
		renderFolderDropSection(st, act, fld.ID, "fld-"+fld.ID, fld.Name, byFolder[fld.ID])
	}
	renderFolderDropSection(st, act, "", "fld-none", "Unfiled", byFolder[""])
}

func renderFolderDropSection(st *state.AppState, act *sidebarActivityState, folderID, groupKey, title string, items []protocol.Thread) {
	p := theme.Current()
	collapsed := st.Sidebar.CollapsedGroups[groupKey]

	sec := ui.Column().Key("fld-drop-"+groupKey).
		Style(style.Width(style.Fill), style.Radius(theme.RowRadius), style.Gap(1))

	// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if _, over := ui.DragOver[DragSidebarThread](sec); over {
		// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		sec.Background(p.AccentSoft).Border(theme.HairlineWidth, p.Accent)
	}
	// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if dropped, ok := ui.Drop[DragSidebarThread](sec); ok && dropped.ThreadID != "" {
		moveThreadToFolder(st, dropped.ThreadID, folderID)
	}

	sec.Children(func() {
		hdr := sidebarGroupHeader("tgrp-"+groupKey, title, len(items), true, collapsed).Style(style.Width(style.Fill))
		hdr.OnClick(func() {
			if st.Sidebar.CollapsedGroups == nil {
				st.Sidebar.CollapsedGroups = make(map[string]bool)
			}
			st.Sidebar.CollapsedGroups[groupKey] = !collapsed
		})

		if collapsed {
			return
		}
		if len(items) == 0 {
			theme.Label(theme.Small, "Drop threads here", p.TextFaint).Padding(theme.Space4, 10, theme.Space6, 30)
			return
		}
		for _, th := range items {
			renderThreadRow(st, act, th, groupKey)
		}
	})
}

func buildProjectGroupMenu(m *ui.Menu, st *state.AppState, projectID string) {
	if m.Item("Project settings…").Chosen() {
		st.Sidebar.SettingsProjectID = projectID
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	}
	m.Separator()
	if m.Item("Remove project…").Chosen() {
		ConfirmRemoveProject(st, projectID)
	}
}

func renderThreadGroup(st *state.AppState, act *sidebarActivityState, groupKey, title string, items []protocol.Thread) {
	renderThreadGroupWithMenu(st, act, groupKey, title, items, nil)
}

func renderThreadGroupWithMenu(st *state.AppState, act *sidebarActivityState, groupKey, title string, items []protocol.Thread, menu func(m *ui.Menu)) {
	if len(items) == 0 {
		return
	}
	collapsed := st.Sidebar.CollapsedGroups[groupKey]

	hdr := sidebarGroupHeader("tgrp-"+groupKey, title, len(items), true, collapsed).
		Style(style.Width(style.Fill), style.Margin(theme.Space6, 0, 0, 0))
	hdr.OnClick(func() {
		if st.Sidebar.CollapsedGroups == nil {
			st.Sidebar.CollapsedGroups = make(map[string]bool)
		}
		st.Sidebar.CollapsedGroups[groupKey] = !collapsed
	})
	if menu != nil {
		hdr.PopoverMenu(menu)
	}

	if collapsed {
		return
	}
	for _, th := range items {
		renderThreadRow(st, act, th, groupKey)
	}
}

func sidebarProjectName(st *state.AppState, projectID string) string {
	if projectID == "" {
		return ""
	}
	for _, pr := range st.Projects {
		if pr.ID == projectID {
			return pr.Name
		}
	}
	return ""
}

func formatRelativeTime(now, ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	default:
		return fmt.Sprintf("%dw", int(d/(7*24*time.Hour)))
	}
}

// sidebarStatusGlyph draws the fixed 16px leading status column of a thread
// row: spinner while running, amber dot when it needs you, danger dot when it
// failed, check when settled, hollow dot when idle and unread.
func sidebarStatusGlyph(th protocol.Thread, needsAttention bool) {
	p := theme.Current()
	ui.Row().Size(theme.IconRow, theme.IconRow).Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		switch {
		case th.Status == protocol.ThreadStatusError:
			theme.Dot(p.Danger)
		case needsAttention:
			theme.Dot(p.Warning)
		case th.Status == protocol.ThreadStatusWorking:
			theme.Spinner(12, p.AccentInk)
		case th.Settled || th.Disposition == protocol.DispositionSettled:
			theme.Icon("checkmark", 10, p.TextFaint)
		case th.UnreadCount > 0:
			// TODO(mygo 1.0): .Border(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Size(7, 7).Style(style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
		}
	})
}

// sidebarDiffStat draws "+n -n" in tabular small figures.
func sidebarDiffStat(ds *protocol.DiffStat) {
	if ds == nil || (ds.Additions == 0 && ds.Deletions == 0) {
		return
	}
	p := theme.Current()
	ui.Row().Style(style.Align(style.Center), style.Gap(3), style.NoShrink(true)).Children(func() {
		if ds.Additions > 0 {
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("+%d", ds.Additions), p.DiffAdd)).SingleLine()
		}
		if ds.Deletions > 0 {
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("-%d", ds.Deletions), p.DiffDel)).SingleLine()
		}
	})
}

func renderThreadRow(st *state.AppState, act *sidebarActivityState, th protocol.Thread, groupKey string) {
	c := ui.Current()
	p := theme.Current()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == th.ID
	unread := th.UnreadCount > 0

	title := th.Title
	if title == "" {
		title = "Untitled thread"
	}

	row := ui.ButtonBase().Key("trow-"+groupKey+"-"+th.ID).
		Style(style.Width(style.Fill), style.Padding(0, theme.Space8, 0, theme.Space4), style.Align(style.Center), style.Gap(theme.Space6), style.Cursor(style.CursorPointer), style.NoShrink(true)).
		Label(title).
		Drag(DragSidebarThread{ThreadID: th.ID})
	theme.StyleListRow(row, p, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: isSelected, AccentBar: true})

	needsAttention := th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0)
	if needsAttention {
		row.Tooltip(st.AttentionTooltip(th))
	}

	// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
	if row.Dragging() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		row.Style(ui.LiveOpacity(0.45))
	}

	titleColor := p.TextSecondary
	if unread || isSelected {
		titleColor = p.Text
	}
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := row.Hovered()

	threadID := th.ID
	row.OnClick(func() {
		st.OpenOrFocusThread(threadID)
	})

	now := c.Now()
	curCat := classifyActivityThread(st, th, now)
	row.PopoverMenu(func(m *ui.Menu) {
		buildThreadContextMenu(m, st, act, th, curCat)
	})

	ts := th.UpdatedAt
	if th.LastMessageAt != nil && !th.LastMessageAt.IsZero() {
		ts = *th.LastMessageAt
	}
	relTime := formatRelativeTime(now, ts)
	projName := sidebarProjectName(st, th.ProjectID)

	row.Children(func() {
		sidebarStatusGlyph(th, needsAttention)
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Label(theme.BodyStrong, title, titleColor).SingleLine().Grow(1).Shrink(1)
				// Hover swaps the time for the row's actions. The button stays
				// built so its menu survives the pointer leaving the row, and
				// takes no input at rest so a click there opens the thread.
				more := theme.Button("trow-more-"+groupKey+"-"+th.ID, theme.ButtonSpec{
					Variant: theme.ButtonGhost,
					Size:    theme.SizeCompact,
					Icon:    "ellipsis",
					Tooltip: "Thread actions",
				}).Size(20, 16).Absolute().Right(0).Top(0)
				more.PopoverMenuButton(func(m *ui.Menu) {
					buildThreadContextMenu(m, st, act, th, curCat)
				}, ui.PopoverMenuButtonOptions{At: style.AnchorBottomEnd, Self: style.AnchorTopEnd})
				showMore := hovered
				if !showMore {
					more.Style(ui.LiveOpacity(0)).IgnoreInput(true)
				}
				if relTime != "" {
					age := theme.Tabular(theme.Label(theme.Small, relTime, p.TextFaint)).SingleLine().Shrink(0)
					if showMore {
						age.Style(ui.LiveOpacity(0))
					}
				}
			})

			// The meta line: project and branch, or the reason the thread needs you.
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
				if th.Pinned {
					theme.Icon("pin", 10, p.TextFaint)
				} else if th.Kind == protocol.ThreadKindAutomation {
					theme.Icon("bolt", 10, p.TextFaint)
				}

				subText := ""
				subColor := p.TextMuted
				pendingLaunch := st.PendingLaunch(th.ID)
				switch {
				case pendingLaunch != nil && !pendingLaunch.Failed:
					subText = st.ActivePendingStepLabel(th.ID)
					if subText == "" {
						subText = "Setting up…"
					}
					subColor = p.AccentInk
				case needsAttention:
					subText = st.AttentionLabel(th)
					subColor = p.WarningInk
				case th.Status == protocol.ThreadStatusError:
					subText = "Failed"
					if pendingLaunch != nil {
						if stepLbl := st.ActivePendingStepLabel(th.ID); stepLbl != "" && stepLbl != "Setup failed" {
							subText = "Failed · " + stepLbl
						}
					}
					subColor = p.DangerInk
				case th.Branch != "" && projName != "":
					subText = projName + " · " + th.Branch
				case th.Branch != "":
					subText = th.Branch
				case projName != "":
					subText = projName
				case th.Kind == protocol.ThreadKindAutomation:
					subText = "Automation"
				default:
					subText = "Local"
				}
				theme.Label(theme.Small, subText, subColor).SingleLine().Grow(1).Shrink(1)

				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if th.HostID != "" && st.IsRemoteHost(th.HostID) {
					// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Key("trow-host-"+th.ID).
						Style(style.Padding(0, 5), style.Height(16), style.Radius(theme.PillRadius), style.Background(p.Hover), style.Align(style.Center), style.NoShrink(true)).
						Children(func() {
							theme.Label(theme.Caption, st.HostDisplayName(th.HostID), p.TextMuted).SingleLine()
						})
				}

				sidebarDiffStat(th.DiffStat)
			})
		})
	})
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func snoozeThread(st *state.AppState, act *sidebarActivityState, svc ui.Services, threadID string, opt snoozeOption, from activityCategory, now time.Time, reduceMotion bool) {
	if st == nil || threadID == "" {
		return
	}
	until := opt.until(now)
	title := ""
	if cur, ok := st.FindThread(threadID); ok {
		title = cur.Title
		u := until
		cur.Disposition = protocol.DispositionSnoozed
		cur.SnoozedUntil = &u
		cur.Settled = false
	}
	for i := range st.Threads {
		if st.Threads[i].ID == threadID {
			u := until
			st.Threads[i].Disposition = protocol.DispositionSnoozed
			st.Threads[i].SnoozedUntil = &u
			st.Threads[i].Settled = false
		}
	}
	if act != nil {
		act.snoozeFor = ""
		if !reduceMotion {
			if act.rowFx == nil {
				act.rowFx = make(map[string]rowGagFx)
			}
			act.rowFx[threadID] = newRowGag(gagSnooze, now, from)
			svc.Invalidate()
		}
	}
	st.PushToast(state.ToastInfo, "Sleeping until "+lowerSnoozeWhen(opt.label)+" 💤", title)

	disp := protocol.DispositionSnoozed
	u := until
	params := protocol.ThreadUpdateParams{
		ID:           threadID,
		Disposition:  &disp,
		SnoozedUntil: &u,
	}
	var updated protocol.Thread
	runShellBackendResult(st, func(ctx context.Context) error {
		th, err := st.Backend.UpdateThread(ctx, params)
		if err != nil {
			return err
		}
		updated = th
		return nil
	}, func(err error) {
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Failed to snooze thread", err.Error())
			}
			return
		}
		if updated.ID != "" {
			if prev, ok := st.FindThread(threadID); ok {
				if updated.Title == "" {
					updated.Title = prev.Title
				}
				if updated.Kind == "" {
					updated.Kind = prev.Kind
				}
				if updated.Status == "" {
					updated.Status = prev.Status
				}
				if updated.ProjectID == "" {
					updated.ProjectID = prev.ProjectID
				}
			}
			if updated.Disposition == "" {
				updated.Disposition = protocol.DispositionSnoozed
			}
			if updated.SnoozedUntil == nil {
				u2 := until
				updated.SnoozedUntil = &u2
			}
			st.UpsertThread(updated)
		}
	})
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func settleThread(st *state.AppState, act *sidebarActivityState, svc ui.Services, threadID string, from activityCategory, now time.Time, reduceMotion bool) {
	if st == nil || threadID == "" {
		return
	}
	title := ""
	if cur, ok := st.FindThread(threadID); ok {
		title = cur.Title
		cur.Disposition = protocol.DispositionSettled
		cur.Settled = true
		cur.SnoozedUntil = nil
	}
	for i := range st.Threads {
		if st.Threads[i].ID == threadID {
			st.Threads[i].Disposition = protocol.DispositionSettled
			st.Threads[i].Settled = true
			st.Threads[i].SnoozedUntil = nil
		}
	}
	if act != nil {
		if act.snoozeFor == threadID {
			act.snoozeFor = ""
		}
		if !reduceMotion {
			if act.rowFx == nil {
				act.rowFx = make(map[string]rowGagFx)
			}
			act.rowFx[threadID] = newRowGag(gagSettle, now, from)
			svc.Invalidate()
		}
	}
	st.PushToast(state.ToastSuccess, "Settled. Phew.", title)

	disp := protocol.DispositionSettled
	params := protocol.ThreadUpdateParams{
		ID:          threadID,
		Disposition: &disp,
		ClearSnooze: true,
	}
	var updated protocol.Thread
	runShellBackendResult(st, func(ctx context.Context) error {
		th, err := st.Backend.UpdateThread(ctx, params)
		if err != nil {
			return err
		}
		updated = th
		return nil
	}, func(err error) {
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Failed to settle thread", err.Error())
			}
			return
		}
		if updated.ID != "" {
			if prev, ok := st.FindThread(threadID); ok {
				if updated.Title == "" {
					updated.Title = prev.Title
				}
				if updated.Kind == "" {
					updated.Kind = prev.Kind
				}
				if updated.Status == "" {
					updated.Status = prev.Status
				}
				if updated.ProjectID == "" {
					updated.ProjectID = prev.ProjectID
				}
			}
			if updated.Disposition == "" {
				updated.Disposition = protocol.DispositionSettled
			}
			updated.Settled = true
			updated.SnoozedUntil = nil
			st.UpsertThread(updated)
		}
	})
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func reopenThread(st *state.AppState, act *sidebarActivityState, svc ui.Services, threadID string, from activityCategory, now time.Time, reduceMotion bool) {
	if st == nil || threadID == "" {
		return
	}
	if cur, ok := st.FindThread(threadID); ok {
		cur.Disposition = protocol.DispositionOpen
		cur.Settled = false
		cur.SnoozedUntil = nil
	}
	for i := range st.Threads {
		if st.Threads[i].ID == threadID {
			st.Threads[i].Disposition = protocol.DispositionOpen
			st.Threads[i].Settled = false
			st.Threads[i].SnoozedUntil = nil
		}
	}
	if act != nil {
		if act.snoozeFor == threadID {
			act.snoozeFor = ""
		}
		if !reduceMotion {
			if act.rowFx == nil {
				act.rowFx = make(map[string]rowGagFx)
			}
			act.rowFx[threadID] = newRowGag(gagUndo, now, from)
			svc.Invalidate()
		}
	}

	disp := protocol.DispositionOpen
	params := protocol.ThreadUpdateParams{
		ID:          threadID,
		Disposition: &disp,
		ClearSnooze: true,
	}
	var updated protocol.Thread
	runShellBackendResult(st, func(ctx context.Context) error {
		th, err := st.Backend.UpdateThread(ctx, params)
		if err != nil {
			return err
		}
		updated = th
		return nil
	}, func(err error) {
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Failed to reopen thread", err.Error())
			}
			return
		}
		if updated.ID != "" {
			if prev, ok := st.FindThread(threadID); ok {
				if updated.Title == "" {
					updated.Title = prev.Title
				}
				if updated.Kind == "" {
					updated.Kind = prev.Kind
				}
				if updated.Status == "" {
					updated.Status = prev.Status
				}
				if updated.ProjectID == "" {
					updated.ProjectID = prev.ProjectID
				}
			}
			if updated.Disposition == "" {
				updated.Disposition = protocol.DispositionOpen
			}
			updated.Settled = false
			updated.SnoozedUntil = nil
			st.UpsertThread(updated)
		}
	})
}

func buildThreadContextMenu(m *ui.Menu, st *state.AppState, act *sidebarActivityState, th protocol.Thread, curCat activityCategory) {
	c := ui.Current()
	threadID := th.ID
	now := c.Now()
	reduceMotion := c.Preferences().ReduceMotion
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	svc := c.Services()

	if m.Item("Open in New Tab").Chosen() {
		st.NewTab(state.Route{Kind: state.RouteThread, ID: threadID})
	}
	if state.IsPendingLaunchID(threadID) {
		if pl := st.PendingLaunch(threadID); pl != nil && pl.Failed && pl.RetryFn != nil {
			if m.Item("Retry").Chosen() {
				pl.RetryFn()
				st.OpenOrFocusThread(threadID)
			}
		}
		m.Separator()
		if m.Item("Delete").Danger().Chosen() {
			st.DismissPendingLaunch(threadID)
		}
		return
	}
	m.Separator()

	// Glitched Snooze / Settle / Back to inbox actions available in all modes.
	m.Submenu("Snooze", func(sub *ui.Menu) {
		for _, opt := range snoozeOptions {
			o := opt
			if sub.Item(o.emoji + " " + o.label).Subtitle(o.joke).Chosen() {
				snoozeThread(st, act, svc, threadID, o, curCat, now, reduceMotion)
			}
		}
	})
	if curCat == actCatSnoozed || curCat == actCatSettled {
		if m.Item("Back to inbox").Chosen() {
			reopenThread(st, act, svc, threadID, curCat, now, reduceMotion)
		}
	}
	if curCat != actCatSettled {
		if m.Item("Mark settled").Chosen() {
			settleThread(st, act, svc, threadID, curCat, now, reduceMotion)
		}
	}

	m.Separator()
	m.Submenu("Move to Project", func(m *ui.Menu) {
		for _, pr := range st.Projects {
			proj := pr
			m.Submenu(proj.Name, func(sub *ui.Menu) {
				if sub.Item("New worktree").
					Radio(th.ProjectID == proj.ID && th.WorktreeMode == "worktree").
					Chosen() {
					moveThreadToProject(st, threadID, proj.ID, "worktree", proj.DefaultBranch)
				}
				if sub.Item("Current checkout").
					Radio(th.ProjectID == proj.ID && th.WorktreeMode == "checkout").
					Chosen() {
					moveThreadToProject(st, threadID, proj.ID, "checkout", proj.DefaultBranch)
				}
			})
		}
		if th.Kind != protocol.ThreadKindCaptain {
			if len(st.Projects) > 0 {
				m.Separator()
			}
			if m.Item("Scratch (no project)").Radio(th.ProjectID == "").Chosen() {
				moveThreadToProject(st, threadID, "", "scratch", "")
			}
		} else if len(st.Projects) == 0 {
			m.Item("No projects").Disabled(true)
		}
	})
	if targets := sidebarMoveTargetHosts(st, th.HostID); len(targets) > 0 {
		m.Submenu("Move to Machine / Sandbox", func(sub *ui.Menu) {
			for _, target := range targets {
				dst := target
				name := dst.Name
				if name == "" {
					name = st.HostDisplayName(dst.ID)
				}
				if sub.Item(name).Subtitle(sidebarHostSubtitle(dst)).Chosen() {
					moveThreadToHost(st, threadID, dst.ID)
				}
			}
		})
	}
	if len(st.Folders) > 0 {
		m.Submenu("Move to Folder", func(m *ui.Menu) {
			for _, fld := range st.Folders {
				fid := fld.ID
				if m.Item(fld.Name).Radio(th.FolderID == fid).Chosen() {
					moveThreadToFolder(st, threadID, fid)
				}
			}
			m.Separator()
			if m.Item("Unfiled").Radio(th.FolderID == "").Chosen() {
				moveThreadToFolder(st, threadID, "")
			}
		})
	}
	pinLabel := "Pin Thread"
	if th.Pinned {
		pinLabel = "Unpin Thread"
	}
	if m.Item(pinLabel).Chosen() {
		if cur, ok := st.FindThread(threadID); ok {
			pinned := !cur.Pinned
			cur.Pinned = pinned
			runShellBackend(st, func(ctx context.Context) error {
				return st.Backend.PinThread(ctx, threadID, pinned)
			})
		}
	}
	m.Separator()
	if m.Item("Archive").Danger().Chosen() {
		if cur, ok := st.FindThread(threadID); ok {
			cur.Archived = true
			runShellBackend(st, func(ctx context.Context) error {
				return st.Backend.ArchiveThread(ctx, threadID, true)
			})
		}
	}
}

type activitySectionSpec struct {
	cat              activityCategory
	key              string
	title            string
	emptyText        string
	svgName          string
	color            style.Color
	collapsible      bool
	defaultCollapsed bool
	pulsingDot       bool
}

var activitySections = []activitySectionSpec{
	{
		cat:         actCatInbox,
		key:         "activity-inbox",
		title:       "Inbox",
		emptyText:   "Inbox zero. Nothing needs you.",
		svgName:     "inbox",
		color:       activityTintInbox,
		collapsible: false,
	},
	{
		cat:              actCatWorking,
		key:              "activity-working",
		title:            "Working",
		color:            activityTintWorking,
		collapsible:      true,
		defaultCollapsed: false,
		pulsingDot:       true,
	},
	{
		cat:              actCatSnoozed,
		key:              "activity-snoozed",
		title:            "Snoozed",
		svgName:          "clock",
		color:            activityTintSnooze,
		collapsible:      true,
		defaultCollapsed: true,
	},
}

var activitySettledSection = activitySectionSpec{
	cat:              actCatSettled,
	key:              "activity-settled",
	title:            "Settled",
	svgName:          "check-circle",
	color:            activityTintSettle,
	collapsible:      true,
	defaultCollapsed: true,
}

func collectActivityBuckets(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) [4][]protocol.Thread {
	c := ui.Current()
	now := c.Now()
	pruneAndScheduleGags(act, now)

	var buckets [4][]protocol.Thread
	var nextWake time.Time
	for _, th := range threads {
		if th.Disposition == protocol.DispositionSnoozed && th.SnoozedUntil != nil && now.Before(*th.SnoozedUntil) {
			if nextWake.IsZero() || th.SnoozedUntil.Before(nextWake) {
				nextWake = *th.SnoozedUntil
			}
		}
		cat := shownActivityCategory(st, act, th, now)
		buckets[cat] = append(buckets[cat], th)
	}
	if !nextWake.IsZero() {
		if d := nextWake.Sub(now); d > 0 {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(d)
		}
	}
	return buckets
}

func renderSidebarActivity(st *state.AppState, act *sidebarActivityState, buckets [4][]protocol.Thread) {
	ui.Column().Key("sb-activity-root").Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
		for _, spec := range activitySections {
			items := buckets[spec.cat]
			if len(items) == 0 && spec.cat != actCatInbox {
				continue
			}
			renderActivitySection(st, act, spec, items)
		}
	})
}

func renderActivitySection(st *state.AppState, act *sidebarActivityState, spec activitySectionSpec, items []protocol.Thread) {
	c := ui.Current()
	p := theme.Current()
	collapsed := false
	if spec.collapsible {
		if v, ok := st.Sidebar.CollapsedGroups[spec.key]; ok {
			collapsed = v
		} else {
			collapsed = spec.defaultCollapsed
		}
	}

	ui.Column().Key("act-sec-"+spec.key).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
		var hdr ui.Element
		if spec.collapsible {
			// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
			hdr = ui.ButtonBase().Key("act-hdr-"+spec.key).
				Style(style.Width(style.Fill), style.Height(theme.SizeDefault.Height()), style.Padding(0, theme.Space8), style.Radius(theme.RowRadius), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Cursor(style.CursorPointer)).
				Transition(theme.HoverFade).
				Label(spec.title)
			if hdr.Hovered() {
				hdr.Background(p.Hover)
			}
			hdr.OnClick(func() {
				if st.Sidebar.CollapsedGroups == nil {
					st.Sidebar.CollapsedGroups = make(map[string]bool)
				}
				st.Sidebar.CollapsedGroups[spec.key] = !collapsed
			})
		} else {
			// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			hdr = ui.Row().Key("act-hdr-"+spec.key).
				Style(style.Width(style.Fill), style.Height(theme.SizeDefault.Height()), style.Padding(0, theme.Space8), style.Align(style.Center), style.Justify(style.SpaceBetween))
		}

		hdr.Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				if spec.pulsingDot {
					// TODO(mygo 1.0): .Background(spec.color) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					dot := ui.Box().Key("act-working-dot").
						Size(6, 6).
						Style(style.Radius(3), style.Background(spec.color), style.NoShrink(true))
					if !c.Preferences().ReduceMotion {
						// TODO(mygo 1.0): animations keyed on an element are gone: ui.Keyframes(frames, options…), made once; play again with its Play (see docs/ui/migration.md#animation)
						op := dot.Keyframes("working-pulse", []ui.Keyframe{
							{Value: 1},
							{At: 900 * time.Millisecond, Value: 0.35, Ease: theme.EaseInOut},
						}, ui.KeyframeOptions{
							Repeat:    ui.RepeatForever,
							Alternate: true,
						})
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						dot.Style(ui.LiveOpacity(op))
					}
				} else if svg := theme.GlitchedSVG(spec.svgName); svg != nil {
					// TODO(mygo 1.0): .TextColor(spec.color) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(svg).Style(style.FontSize(12), style.TextColor(spec.color))
				}
				theme.Label(theme.Caption, spec.title, p.TextMuted).SingleLine()
				if len(items) > 0 {
					theme.Tabular(theme.Label(theme.Caption, fmt.Sprintf("%d", len(items)), p.TextFaint)).SingleLine()
				}
			})

			if spec.collapsible {
				chev := "chevron.down"
				if collapsed {
					chev = "chevron.right"
				}
				theme.Icon(chev, 10, p.TextFaint)
			}
		})

		if collapsed {
			return
		}

		if len(items) == 0 && spec.emptyText != "" {
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.Label(c.Key("act-empty-"+spec.key), theme.Small, spec.emptyText, p.TextFaint).
				Padding(theme.Space4, 10, theme.Space6, 10)
			return
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if spec.cat == actCatSettled {
			ui.ScrollView().Key("act-settled-scroll").
				Style(style.Width(style.Fill), style.MaxHeight(220), style.Gap(2)).
				Children(func() {
					for _, th := range items {
						renderActivityRow(st, act, th, spec)
					}
				})
			return
		}

		for _, th := range items {
			renderActivityRow(st, act, th, spec)
		}
	})
}

func renderActivityRow(st *state.AppState, act *sidebarActivityState, th protocol.Thread, spec activitySectionSpec) {
	c := ui.Current()
	p := theme.Current()
	now := c.Now()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == th.ID
	unread := th.UnreadCount > 0

	title := th.Title
	if title == "" {
		title = "Untitled thread"
	}

	fx, playing := activeGag(act, th.ID, now)

	hovered := false
	snoozeOpen := act != nil && act.snoozeFor == th.ID
	row := ui.Row().Key("act-row-"+spec.key+"-"+th.ID).
		Style(style.Width(style.Fill), style.Padding(0, theme.Space6, 0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space6), style.Cursor(style.CursorPointer), style.NoShrink(true)).
		Drag(DragSidebarThread{ThreadID: th.ID})
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered = row.Hovered()
	theme.StyleListRow(row, p, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: isSelected, AccentBar: true})
	if snoozeOpen && !isSelected {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		row.Background(p.Hover)
	}

	needsAttention := th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0)
	if needsAttention {
		row.Tooltip(st.AttentionTooltip(th))
	}

	// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
	if row.Dragging() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		row.Style(ui.LiveOpacity(0.45))
	}
	if playing {
		applyRowGag(row, fx)
	}

	titleColor := p.TextSecondary
	if unread || isSelected {
		titleColor = p.Text
	}

	row.PopoverMenu(func(m *ui.Menu) {
		buildThreadContextMenu(m, st, act, th, spec.cat)
	})

	threadID := th.ID
	projName := sidebarProjectName(st, th.ProjectID)
	ts := th.UpdatedAt
	if th.LastMessageAt != nil && !th.LastMessageAt.IsZero() {
		ts = *th.LastMessageAt
	}

	row.Children(func() {
		// Left clickable body: tile + title (+ subtle project subtitle)
		openBtn := ui.ButtonBase().Key("act-open-"+th.ID).
			Style(style.Grow(1), style.Shrink(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(8), style.Cursor(style.CursorPointer)).
			Label(title)
		openBtn.OnClick(func() {
			st.OpenOrFocusThread(threadID)
		})
		openBtn.Children(func() {
			renderActivityRowTile(st, th, fx, playing)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				theme.Label(theme.BodyStrong, title, titleColor).SingleLine()
				if pl := st.PendingLaunch(th.ID); pl != nil && !pl.Failed {
					stepLbl := st.ActivePendingStepLabel(th.ID)
					if stepLbl == "" {
						stepLbl = "Setting up…"
					}
					theme.Label(theme.Small, stepLbl, p.AccentInk).SingleLine()
				} else if needsAttention {
					theme.Label(theme.Small, st.AttentionLabel(th), p.WarningInk).SingleLine()
				} else if projName != "" || th.Branch != "" {
					sub := projName
					if th.Branch != "" {
						if sub != "" {
							sub += " · " + th.Branch
						} else {
							sub = th.Branch
						}
					}
					theme.Label(theme.Small, sub, p.TextMuted).SingleLine()
				}
			})
		})

		// Right side: hover quick actions OR snooze/status/time mark
		if hovered || snoozeOpen {
			renderActivityRowQuickActions(st, act, th, spec.cat)
		} else {
			renderActivityRowMark(st, th, spec.cat, isSelected, now, ts)
		}
	})
}

func renderActivityRowTile(st *state.AppState, th protocol.Thread, fx rowGagFx, playing bool) {
	p := theme.Current()
	wrap := ui.Box().Key("act-tile-wrap-" + th.ID).Style(style.NoShrink(true))
	wrap.Children(func() {
		var tile ui.Element
		if th.ProviderID != "" {
			tile = theme.ProviderTile(th.ProviderID, 20)
		} else {
			tileColor := p.Accent
			if th.Kind == protocol.ThreadKindAutomation {
				tileColor = activityTintWorking
			}
			// TODO(mygo 1.0): .LinearGradient(ui.LinearGradient{From: tileColor.Mix(style.Hex("#ffffff"), 0.12), To: tileColor.Mix(style.Hex("#000000"), 0.16), Angle: 135, Oklab: true}) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LinearGradient(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			tile = ui.Row().
				Size(20, 20).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), ui.GradientFill(ui.LinearGradient{
					From:  tileColor.Mix(style.Hex("#ffffff"), 0.12),
					To:    tileColor.Mix(style.Hex("#000000"), 0.16),
					Angle: 135,
					Oklab: true,
				}), style.NoShrink(true)).
				Children(func() {
					if svg := theme.GlitchedSVG("sparkles"); svg != nil {
						// TODO(mygo 1.0): .TextColor(p.AccentText) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Icon(svg).Style(style.FontSize(12), style.TextColor(p.AccentText))
					}
				})
		}
		if playing {
			applyTileGag(tile, fx)
		}
		// Subtle status badge on corner of tile
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0):
			// TODO(mygo 1.0): .Background(p.Warning) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Border(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().
				Size(8, 8).
				Style(style.Radius(4), style.Background(p.Warning), style.BorderWidth(1.5), style.BorderColor(p.Chrome), style.Position(style.Absolute), style.Right(-2), style.Bottom(-2))
		case th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "":
			// TODO(mygo 1.0): .Border(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().
				Size(8, 8).
				Style(style.Radius(4), style.Background(activityTintWorking), style.BorderWidth(1.5), style.BorderColor(p.Chrome), style.Position(style.Absolute), style.Right(-2), style.Bottom(-2))
		}
		if playing {
			renderFloatGag(fx)
		}
	})
	if playing && fx.kind == gagSettle {
		applyBurstGag(wrap, fx)
	}
}

func renderActivityRowMark(st *state.AppState, th protocol.Thread, cat activityCategory, selected bool, now, ts time.Time) {
	p := theme.Current()
	dim := p.TextFaint
	if selected {
		dim = p.TextMuted
	}
	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	switch {
	case th.Status == protocol.ThreadStatusError:
		theme.Dot(p.Danger)
	case cat == actCatSnoozed:
		ui.Row().Style(style.Gap(3), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			if svg := theme.GlitchedSVG("clock"); svg != nil {
				ui.Icon(svg).Style(style.FontSize(10.5), style.TextColor(activityTintSnooze))
			}
			theme.Tabular(theme.Label(theme.Small, formatSnoozeRemaining(th.SnoozedUntil, now), dim)).SingleLine()
		})
	case cat == actCatWorking:
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0) {
			theme.Label(theme.SmallStrong, "Needs you", p.WarningInk).SingleLine().Shrink(0)
		} else {
			theme.Spinner(11, activityTintWorking)
		}
	case th.UnreadCount > 0:
		// TODO(mygo 1.0): .Border(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Size(7, 7).Style(style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
	default:
		if rel := formatRelativeTime(now, ts); rel != "" {
			theme.Tabular(theme.Label(theme.Small, rel, dim)).SingleLine().Shrink(0)
		}
	}
}

func renderActivityRowQuickActions(st *state.AppState, act *sidebarActivityState, th protocol.Thread, cat activityCategory) {
	c := ui.Current()
	p := theme.Current()
	now := c.Now()
	reduceMotion := c.Preferences().ReduceMotion
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	svc := c.Services()
	threadID := th.ID

	ui.Row().Key("act-qa-"+threadID).Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if cat == actCatSnoozed || cat == actCatSettled {
			// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
			backBtn := ui.ButtonBase().Key("act-qa-undo-"+threadID).
				Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), style.Cursor(style.CursorPointer)).
				Tooltip("Back to inbox").
				Label("Back to inbox").
				Transition(theme.HoverFade)
			fg := p.TextMuted
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if backBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				backBtn.Background(activityTintBack.Alpha(0.16))
				fg = activityTintBack
			}
			backBtn.OnClick(func() {
				reopenThread(st, act, svc, threadID, cat, now, reduceMotion)
			})
			backBtn.Children(func() {
				if svg := theme.GlitchedSVG("undo"); svg != nil {
					// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(fg))
				}
			})
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if cat == actCatInbox || cat == actCatWorking {
			snoozeOpen := act != nil && act.snoozeFor == threadID
			snoozeBtn := ui.ButtonBase().Key("act-qa-snooze-"+threadID).
				Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), style.Cursor(style.CursorPointer)).
				Tooltip("Snooze").
				Label("Snooze").
				Transition(theme.HoverFade)
			fg := p.TextMuted
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if snoozeOpen || snoozeBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				snoozeBtn.Background(activityTintSnooze.Alpha(0.16))
				fg = activityTintSnooze
			}
			snoozeBtn.OnClick(func() {
				if act == nil {
					return
				}
				if act.snoozeFor == threadID {
					act.snoozeFor = ""
				} else {
					act.snoozeFor = threadID
				}
			})
			snoozeBtn.Children(func() {
				if svg := theme.GlitchedSVG("clock"); svg != nil {
					// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(fg))
				}
			})

			if snoozeOpen {
				renderSnoozePopover(st, act, snoozeBtn, threadID, cat)
			}
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if cat != actCatSettled {
			settleBtn := ui.ButtonBase().Key("act-qa-settle-"+threadID).
				Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), style.Cursor(style.CursorPointer)).
				Tooltip("Mark settled").
				Label("Mark settled").
				Transition(theme.HoverFade)
			fg := p.TextMuted
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if settleBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				settleBtn.Background(activityTintSettle.Alpha(0.16))
				fg = activityTintSettle
			}
			settleBtn.OnClick(func() {
				settleThread(st, act, svc, threadID, cat, now, reduceMotion)
			})
			settleBtn.Children(func() {
				if svg := theme.GlitchedSVG("check-circle"); svg != nil {
					// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(fg))
				}
			})
		}
	})
}

func renderSnoozePopover(st *state.AppState, act *sidebarActivityState, anchor ui.Element, threadID string, from activityCategory) {
	c := ui.Current()
	p := theme.Current()
	now := c.Now()
	reduceMotion := c.Preferences().ReduceMotion
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	svc := c.Services()
	open := true

	// TODO(mygo 1.0): ui.PopoverBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	ui.PopoverBase(anchor, &open, func(panel ui.Element) {
		theme.PopoverSurface(panel, p).
			Width(210).
			Padding(theme.Space6).
			Gap(2).
			Transition(theme.Enter(theme.EnterPop))

		theme.Label(theme.Caption, "Snooze until", p.TextMuted).Padding(theme.Space4, theme.Space8)

		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, opt := range snoozeOptions {
			o := opt
			item := theme.ListRow("snooze-opt-"+o.label, theme.ListRowSpec{Height: theme.RowHeightTwoLine - 4}).
				Label(o.emoji + " " + o.label)
			item.OnClick(func() {
				snoozeThread(st, act, svc, threadID, o, from, now, reduceMotion)
			})
			item.Children(func() {
				theme.Label(theme.Body, o.emoji, p.Text).SingleLine().Shrink(0)
				ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
					theme.Label(theme.BodyStrong, o.label, p.Text).SingleLine()
					theme.Label(theme.Small, o.joke, p.TextMuted).SingleLine()
				})
			})
		}
	}).Key("act-snooze-pop-" + threadID)

	if !open && act != nil && act.snoozeFor == threadID {
		act.snoozeFor = ""
	}
}

func renderSidebarFooterIconButton(key, icon, label string, active bool, width float32, onClick func()) ui.Element {
	btn, fg := sidebarFooterButtonBase(key, active, width)
	if label != "" {
		btn.Tooltip(label).Label(label)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		theme.Icon(icon, theme.IconRow, fg)
	})
	return btn
}

// sidebarFooterButtonBase styles a footer icon button for its state and
// returns the icon colour that goes with it. The current page keeps a fill
// and full text color so it reads at a glance.
func sidebarFooterButtonBase(key string, active bool, width float32) (ui.Element, style.Color) {
	p := theme.Current()
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	btn := ui.ButtonBase().Key(key).
		Size(width, theme.SizeDefault.Height()).
		Style(style.Radius(theme.ControlRadius), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true)).Transition(theme.HoverFade)

	fg := p.TextMuted
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case active:
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		btn.Background(p.Active)
		fg = p.Text
	case btn.Pressed():
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		btn.Background(p.SurfacePressed)
		fg = p.Text
	case btn.Hovered():
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		btn.Background(p.Hover)
		fg = p.TextSecondary
	}
	return btn, fg
}

func renderSidebarFooter(st *state.AppState) {
	p := theme.Current()
	activeRoute := st.ActiveRoute()

	ui.Row().Key("sb-footer").
		Style(style.Width(style.Fill), style.Height(40), style.Padding(6, 0, 6, 0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(4), style.NoShrink(true)).
		Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if st.Sidebar.NavPosition == state.NavBottom {
				var primary, overflow []state.NavPage
				for _, page := range st.Sidebar.NavPages {
					if !page.Visible || page.Route == state.RouteNew {
						continue
					}
					if len(primary) < 5 {
						primary = append(primary, page)
					} else {
						overflow = append(overflow, page)
					}
				}
				overflowActive := false
				for _, pg := range overflow {
					if navPageMatchesRoute(pg.Route, activeRoute.Kind) {
						overflowActive = true
						break
					}
				}

				ui.Row().Key("sb-bottom-nav").
					Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).
					Children(func() {
						for _, page := range primary {
							pg := page
							renderSidebarFooterIconButton("bnav-"+pg.ID, pg.Icon, pg.Label, navPageMatchesRoute(pg.Route, activeRoute.Kind), theme.SizeDefault.Height(), func() {
								st.Navigate(state.Route{Kind: pg.Route})
							})
						}
						if len(overflow) > 0 {
							moreBtn := renderSidebarFooterIconButton("bnav-more", "ellipsis", "More pages", overflowActive, theme.SizeDefault.Height(), nil)
							moreBtn.PopoverMenuButton(func(m *ui.Menu) {
								for _, page := range overflow {
									pg := page
									if m.Item(pg.Label).Checked(navPageMatchesRoute(pg.Route, activeRoute.Kind)).Chosen() {
										st.Navigate(state.Route{Kind: pg.Route})
									}
								}
							}, ui.PopoverMenuButtonOptions{
								At:   style.AnchorTopStart,
								Self: style.AnchorBottomStart,
							})
						}
						renderSidebarUsageButton(st)
					})
			} else {
				theme.Label(theme.Small, "Local Workspace", p.TextMuted).Padding(0, theme.Space6)
			}

			ui.Row().Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).Children(func() {
				if st.Sidebar.NavPosition != state.NavBottom {
					renderSidebarUsageButton(st)
				}
				renderSidebarFooterIconButton("sb-settings-btn", "gearshape", "Settings (⌘,)", activeRoute.IsSettings(), theme.SizeDefault.Height(), func() {
					st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
				})
			})
		})
}

// SettingsSidebar replaces AppSidebar on settings routes and provides live
// row-level search across every local Nova setting section.
func SettingsSidebar(st *state.AppState) ui.Element {
	c := ui.Current()
	p := theme.Current()
	activeSection := st.Sidebar.ActiveSettingsSection
	if activeSection == "" {
		activeSection = "general"
	}
	query := strings.ToLower(strings.TrimSpace(st.Sidebar.SettingsSearch))
	catalog := SettingsCatalog()

	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	sb := ui.Column().Key("settings-sidebar").
		Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, theme.Space8, theme.Space8, theme.Space8), style.Gap(theme.Space4), style.Background(p.Chrome))

	sb.Children(func() {
		// 44px header with back-to-workspace button
		ui.Row().Key("ssb-header").
			Style(style.Width(style.Fill), style.Height(theme.HeaderHeight), style.Padding(0, 2), style.Align(style.Center), style.Gap(4), style.NoShrink(true)).
			Children(func() {
				backBtn := theme.ButtonFrame("ssb-back", theme.ButtonGhost, theme.SizeDefault, false).
					Padding(0, theme.Space6).
					Tooltip("Back to Workspace").
					Label("Settings")
				backFg := p.TextMuted
				if backBtn.Hovered() {
					backFg = p.Text
				}
				backBtn.OnClick(func() {
					if !st.Back() || st.ActiveRoute().IsSettings() {
						st.Navigate(state.Route{Kind: state.RouteNew})
					}
				})
				backBtn.Children(func() {
					theme.Icon("chevron.left", theme.IconControl, backFg)
					theme.Label(theme.BodyStrong, "Settings", p.Text).SingleLine()
				})
			})

		// Crisp live row-level settings search input
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		theme.Field(c.Key("ssb-search"), &st.Sidebar.SettingsSearch, theme.FieldSpec{}).
			Bind(&st.Sidebar.SettingsSearchHand).
			Placeholder("Search settings...").
			FillWidth()

		ui.ScrollView().Key("ssb-list").
			Style(style.Grow(1), style.Width(style.Fill), style.Gap(2)).
			Children(func() {
				if query != "" {
					renderSettingsSearchResults(st, catalog, query)
					return
				}
				lastGroup := ""
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, sec := range catalog {
					if sec.Group != lastGroup {
						if lastGroup != "" {
							ui.Box().Style(style.Height(theme.Space6), style.NoShrink(true))
						}
						lastGroup = sec.Group
						theme.SectionLabel(theme.SectionLabelSpec{Title: sec.Group})
					}
					s := sec
					isActive := activeSection == s.Slug
					btn := theme.ListRow("ssec-"+s.Slug, theme.ListRowSpec{Height: 30, Selected: isActive}).Label(s.Title)
					fg := p.TextSecondary
					if isActive {
						fg = p.Text
					}
					btn.OnClick(func() {
						st.Sidebar.ActiveSettingsSection = s.Slug
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: s.Slug})
					})
					btn.Children(func() {
						theme.Icon(s.Icon, theme.IconRow, fg)
						theme.Label(theme.Body, s.Title, fg).SingleLine()
					})
				}
			})
	})

	return sb
}

func renderSettingsSearchResults(st *state.AppState, catalog []SettingsSectionDef, query string) {
	p := theme.Current()
	matches := 0
	for _, sec := range catalog {
		for _, row := range sec.Rows {
			hay := strings.ToLower(sec.Title + " " + row.Title + " " + row.Keywords)
			if !strings.Contains(hay, query) {
				continue
			}
			matches++
			r := row
			secTitle := sec.Title
			btn := theme.ListRow("srow-"+r.Section+"-"+r.RowID, theme.ListRowSpec{Height: theme.RowHeightTwoLine}).Label(r.Title)
			btn.OnClick(func() {
				st.Sidebar.ActiveSettingsSection = r.Section
				st.Navigate(state.Route{
					Kind:    state.RouteSettings,
					Section: r.Section,
					SubPath: r.RowID,
				})
			})
			btn.Children(func() {
				ui.Column().Style(style.Gap(2)).Children(func() {
					theme.Label(theme.Body, r.Title, p.Text).SingleLine()
					theme.Label(theme.Small, secTitle, p.TextMuted).SingleLine()
				})
			})
		}
	}
	if matches == 0 {
		theme.Label(theme.Small, "No matching settings", p.TextMuted).Padding(theme.Space12, theme.Space8)
	}
}
