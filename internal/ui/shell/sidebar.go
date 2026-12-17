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
			st.Touch(state.DomainData)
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
			st.Touch(state.DomainThreads)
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
	st.Preferences.PagesDocked = st.Sidebar.NavPosition == state.NavDock
	st.SavePreferences(st.Preferences)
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
				{Group: "Personal", Section: "general", RowID: "gen-prompt-suggestions", Title: "Suggest next prompt", Keywords: "prompt suggestion predict tab ghost autocomplete captain"},
				{Group: "Personal", Section: "general", RowID: "gen-floating-browser", Title: "Auto-show floating browser", Keywords: "browser floating popover picture agent preview pane dock"},
				{Group: "Personal", Section: "general", RowID: "gen-use-rift-worktrees", Title: "Use Rift for worktrees", Keywords: "rift worktree copy-on-write snapshot"},
			},
		},
		{
			Group: "Personal", Slug: "appearance", Title: "Appearance", Icon: "paintbrush",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "appearance", RowID: "app-motion", Title: "Reduce motion", Keywords: "animations effects accessibility"},
				{Group: "Personal", Section: "appearance", RowID: "app-compact", Title: "Compact timeline", Keywords: "density spacing messages"},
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
				{Group: "Personal", Section: "models", RowID: "default-model", Title: "Default model & effort", Keywords: "default provider model effort reasoning"},
				{Group: "Personal", Section: "models", RowID: "compact-at", Title: "Auto-compaction thresholds", Keywords: "context tokens compact"},
				{Group: "Personal", Section: "models", RowID: "busy-delivery", Title: "Messages sent while the agent is working (Steer / Queue)", Keywords: "steer queue busy running follow-up message interrupt send"},
			},
		},
		{
			Group: "Personal", Slug: "accounts", Title: "Account pool", Icon: "person.2",
			Rows: []SettingsRowEntry{
				{Group: "Personal", Section: "accounts", RowID: "pool", Title: "Account pool routing", Keywords: "account pool proxy failover rotate subscription quota limit"},
				{Group: "Personal", Section: "accounts", RowID: "routing-mode", Title: "Routing mode (Sequential / Weekly reset / Load balance)", Keywords: "weekly reset sequential priority routing mode quota load balance spread concurrency"},
				{Group: "Personal", Section: "accounts", RowID: "claude-accounts", Title: "Claude accounts", Keywords: "claude anthropic oauth api key max pro login"},
				{Group: "Personal", Section: "accounts", RowID: "codex-accounts", Title: "Codex accounts", Keywords: "codex openai chatgpt device login"},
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
				{Group: "Personal", Section: "devices", RowID: "machines", Title: "Machines & active hub", Keywords: "hub vps remote server control pair switch local daemon machines hosts ssh tailscale connect peer"},
				{Group: "Personal", Section: "devices", RowID: "keep-awake", Title: "Keep awake while running", Keywords: "machines hosts remote ssh tailscale sandbox boat docker daytona sprites e2b keep awake sleep caffeinate worktree"},
				{Group: "Personal", Section: "devices", RowID: "worktree-dir", Title: "Clone & worktree folders", Keywords: "machines worktree clone directory"},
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
	isSettings := ui.NewMemo(func() bool {
		st.Track(state.DomainNav)
		return st.ActiveRoute().IsSettings()
	})
	return ui.Column().Key("nova-sidebar-panel").
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Show(isSettings.Get, func() {
				SettingsSidebar(st)
			}, func() {
				AppSidebar(st)
			})
		})
}

// Reserve a separate drag area above the sidebar title when the native
// window buttons occupy this corner. The title keeps its left edge at every
// sidebar width, including during the wordmark's test sequence.
func sidebarHeader(key string) ui.Element {
	bar := ui.Current().TitleBar()
	return ui.Row().Key(key).DragWindow().Style(
		style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true),
		style.Dynamic(func() style.Attr {
			b := bar.Get()
			var top float32
			if b.Left > 0 {
				top = max(0, b.Bottom-theme.Space8+theme.Space4)
			}
			return style.Of(
				style.Height(theme.HeaderHeight-2*theme.HairlineWidth+top),
				style.Padding(top, theme.Space2, 0, theme.Space2),
			)
		}),
	)
}

// sidebarWordmark runs a local visual test. It never changes navigation.
func sidebarWordmark(p theme.Palette, compact func() bool) {
	c := ui.Current()
	brand := ui.ButtonBase().Key("sb-brand").
		Style(style.Height(theme.HeaderHeight-2*theme.HairlineWidth), style.Shrink(1), style.MinWidth(0),
			style.Padding(0, theme.Space2), style.Radius(theme.RowRadius), style.Align(style.Center),
			style.Gap(theme.Space8), style.Cursor(style.CursorPointer), style.Background(style.Transparent)).
		Label("Glitched Nova")

	const (
		idle = iota
		checking
		failed
		passed
		reduced
	)
	phase := ui.NewSignal(idle)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	brand.OnClick(func() {
		if phase.Peek() != idle {
			return
		}
		reset := func() { phase.Set(idle) }
		if c.Preferences().ReduceMotion {
			phase.Set(reduced)
			cancel = c.After(2300*time.Millisecond, reset)
			return
		}
		phase.Set(checking)
		cancel = c.After(850*time.Millisecond, func() {
			phase.Set(failed)
			cancel = c.After(1320*time.Millisecond, func() {
				phase.Set(passed)
				cancel = c.After(1230*time.Millisecond, reset)
			})
		})
	})
	brand.Children(func() {
		// Only two scan lines shift inside the mark. Its frame stays fixed.
		const size = 26
		logo := ui.Box().Key("sb-logo").Style(style.Width(size), style.Height(size), style.NoShrink(true))
		splice := ui.NewAnimated(0, ui.Animation{})
		ui.Watch(phase.Get, func(v, _ int) {
			if (v == checking || v == passed) && !c.Preferences().ReduceMotion {
				splice.Play([]ui.Keyframe{
					{Value: 0}, {At: 45 * time.Millisecond, Value: 3},
					{At: 95 * time.Millisecond, Value: -3}, {At: 145 * time.Millisecond, Value: 1.5},
					{At: 215 * time.Millisecond, Value: 0},
				})
			}
		})
		ui.Effect(func() { splice.Get(); logo.Repaint() })
		logo.Draw(func(painter *ui.Painter, r ui.Rect) {
			bmp := theme.AppLogoBitmap()
			if bmp == nil {
				return
			}
			painter.Image(bmp, r, ui.FillBox)
			dx := splice.Peek()
			if dx == 0 || painter.Preferences().ReduceMotion {
				return
			}
			for _, y := range []float32{.24, .62} {
				band := ui.Rect{X: r.X, Y: r.Y + r.H*y, W: r.W, H: r.H * .17}
				painter.Clip(band, 0, func() {
					shift := r
					shift.X += dx
					painter.Image(bmp, shift, ui.FillBox)
				})
				dx = -dx
			}
		})
		ui.Column().Style(style.MinWidth(0), style.Shrink(1)).Children(func() {
			theme.Title.Apply(ui.Text(func() string {
				if v := phase.Get(); v == checking || v == failed {
					return "Fixed Nova"
				}
				return "Glitched Nova"
			})).Style(style.TextColor(p.Text), style.SingleLine(true))
			ui.Dynamic(func() {
				i := phase.Get()
				if i == idle {
					return
				}
				result, ink := "0 glitches found", p.TextSecondary
				switch i {
				case failed:
					result, ink = "Expected 1. Reverting…", p.DangerInk
					if compact() {
						result = "Expected 1. Undo."
					}
				case passed:
					result, ink = "1 test passed", p.SuccessInk
				case reduced:
					result, ink = "1 glitch. As expected.", p.SuccessInk
					if compact() {
						result = "1 glitch. Passed."
					}
				}
				line := theme.Label(theme.Caption, result, ink).Style(style.Font("monospace"), style.LetterSpacing(-.3), style.SingleLine(true))
				if !c.Preferences().ReduceMotion {
					line.Style(theme.Enter(theme.EnterPop))
				}
			})
		})
	})
}

// AppSidebar renders Nova's primary workspace sidebar: 44px header with
// Hybrid/Split mode toggle + Search + New Thread, optional Top Nav,
// collapsible Captains section (in Hybrid mode) above grouped SidebarThreads
// (Flat / Projects / Folders), and Bottom icon nav footer.
func AppSidebar(st *state.AppState) ui.Element {
	c := ui.Current()
	act := newSidebarActivityState()
	var snoozeCancel func()
	ui.OnCleanup(func() {
		act.stopTimer()
		if snoozeCancel != nil {
			snoozeCancel()
			snoozeCancel = nil
		}
	})

	ui.Watch(func() uint64 {
		st.Track(state.DomainSidebar)
		_ = act.version.Get()
		if st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping != state.GroupStatusProjects {
			return 0
		}
		return st.Track(state.DomainThreads) + 1
	}, func(v, _ uint64) {
		if snoozeCancel != nil {
			snoozeCancel()
			snoozeCancel = nil
		}
		if v == 0 {
			return
		}
		now := c.Now()
		var nextWake time.Time
		for _, th := range filteredSidebarThreads(st) {
			if th.Disposition == protocol.DispositionSnoozed && th.SnoozedUntil != nil && now.Before(*th.SnoozedUntil) {
				if nextWake.IsZero() || th.SnoozedUntil.Before(nextWake) {
					nextWake = *th.SnoozedUntil
				}
			}
		}
		if !nextWake.IsZero() {
			if d := nextWake.Sub(now); d > 0 {
				snoozeCancel = c.After(d, func() {
					snoozeCancel = nil
					act.bump()
				})
			}
		}
	})

	sb := theme.TideGlass(ui.Column().Key("app-sidebar")).
		Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Padding(0, theme.Space8, theme.Space4, theme.Space8),
			style.Gap(2),
			style.Overflow(style.Clip),
		)

	isSplit := ui.NewMemo(func() bool {
		st.Track(state.DomainSidebar)
		return st.Sidebar.Mode == state.SidebarSplit
	})
	showTopNav := ui.NewMemo(func() bool {
		st.Track(state.DomainSidebar)
		return st.Sidebar.NavPosition == state.NavTop
	})
	showBottomNav := ui.NewMemo(func() bool {
		st.Track(state.DomainSidebar)
		return st.Sidebar.NavPosition == state.NavBottom
	})
	useUsageStrip := ui.NewMemo(func() bool {
		st.Track(state.DomainSidebar, state.DomainData)
		return sidebarUsageUsesStrip(st)
	})

	sb.Children(func() {
		header := sidebarHeader("sb-header")
		size := header.Size()
		header.Style(style.Justify(style.SpaceBetween), style.MarginBottom(theme.Space6)).
			Children(func() {
				ui.Show(isSplit.Get, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainSidebar, state.DomainTheme)
						p := theme.Current()
						// Split mode: Nova segmented Threads | Captains toggle (bg-secondary track + bg-card thumb)
						ui.Row().Key("sb-split-toggle").
							Style(style.Padding(2), style.Radius(theme.CardRadius), style.Background(p.Hover), style.Gap(2)).
							Children(func() {
								renderMiniSegment("sb-seg-threads", "Threads", st.Sidebar.ActiveSplitTab == state.SplitTabThreads, func() {
									st.Sidebar.ActiveSplitTab = state.SplitTabThreads
									st.Touch(state.DomainSidebar)
								})
								renderMiniSegment("sb-seg-captains", "Captains", st.Sidebar.ActiveSplitTab == state.SplitTabCaptains, func() {
									st.Sidebar.ActiveSplitTab = state.SplitTabCaptains
									st.Touch(state.DomainSidebar)
								})
							})
					})
				}, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainTheme)
						sidebarWordmark(theme.Current(), func() bool { return size.Get().Width < 224 })
					})
				})

				theme.IconButton("square.and.pencil", "New Thread (⌘N)", false).Key("sb-new-thread-btn").OnClick(func() {
					st.Navigate(state.Route{Kind: state.RouteNew})
				})
			})

		// Optional Top Nav Pages mode
		ui.Show(showTopNav.Get, func() {
			renderNavPages(st, false)
		})

		// Filter & View Controls row (filter input + grouping/layout popover)
		filterSig := ui.NewSignal(st.Sidebar.ThreadFilter)
		ui.Watch(func() string {
			st.Track(state.DomainSidebar)
			return st.Sidebar.ThreadFilter
		}, func(v, _ string) {
			if filterSig.Peek() != v {
				filterSig.Set(v)
			}
		})
		ui.Watch(filterSig.Get, func(v, prev string) {
			if v != prev && st.Sidebar.ThreadFilter != v {
				st.Sidebar.ThreadFilter = v
				st.Touch(state.DomainSidebar)
			}
		})

		ui.Row().Key("sb-filter-row").
			Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4), style.Padding(0, 0, theme.Space4, 0), style.NoShrink(true)).
			Children(func() {
				theme.FieldFrame(ui.Row(), theme.Palette{}, theme.SizeDefault).Style(style.Grow(1), style.MinWidth(0), style.Height(35), style.Radius(theme.CardRadius), style.Padding(0, theme.Space6, 0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space6), style.Background(func() style.Color { return theme.Current().Hover })).Children(func() {
					theme.Icon("magnifyingglass", 13, style.Palette.TextMuted)
					filterField := theme.Field(filterSig, theme.FieldSpec{Bare: true}).Placeholder("Search")
					filterField.Key("sb-thread-filter").Label("Filter threads...").Style(style.Grow(1), style.MinWidth(0))
					st.Sidebar.FilterInputHandle = filterField.Element
					theme.ButtonFrame("sb-search-btn", theme.ButtonGhost, theme.SizeCompact, false).Style(style.Padding(0, theme.Space2)).Label("Search (⌘K)").Tooltip("Search threads and commands").OnClick(func() { st.ToggleCommandPalette(state.CmdModeSearch) }).Children(func() {
						theme.Label(theme.Caption, "⌘ K", style.Palette.TextMuted)
					})
				})

				ui.Dynamic(func() {
					st.Track(state.DomainTheme)
					optsBtn := theme.IconButton("ellipsis", "Sidebar display options", false).Key("sb-view-opts")
					optsBtn.PopoverMenuButton(func(m *ui.Menu) {
						m.Item("Activity").Radio(st.Sidebar.Mode == state.SidebarModeActivity).OnClick(func() {
							st.Sidebar.Mode = state.SidebarModeActivity
							persistShellLayoutPrefs(st)
							st.Touch(state.DomainSidebar)
						})
						m.Item("Hybrid").Radio(st.Sidebar.Mode == state.SidebarHybrid).OnClick(func() {
							st.Sidebar.Mode = state.SidebarHybrid
							persistShellLayoutPrefs(st)
							st.Touch(state.DomainSidebar)
						})
						m.Item("Split Threads / Captains").Radio(st.Sidebar.Mode == state.SidebarSplit).OnClick(func() {
							st.Sidebar.Mode = state.SidebarSplit
							persistShellLayoutPrefs(st)
							st.Touch(state.DomainSidebar)
						})
						m.Separator()
						m.Submenu("Group threads by", func(m *ui.Menu) {
							m.Item("Status & projects").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupStatusProjects).OnClick(func() {
								st.Sidebar.ThreadGrouping = state.GroupStatusProjects
								if st.Sidebar.Mode == state.SidebarModeActivity {
									st.Sidebar.Mode = state.SidebarHybrid
								}
								persistShellLayoutPrefs(st)
								st.Touch(state.DomainSidebar)
							})
							m.Item("Flat").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupFlat).OnClick(func() {
								st.Sidebar.ThreadGrouping = state.GroupFlat
								if st.Sidebar.Mode == state.SidebarModeActivity {
									st.Sidebar.Mode = state.SidebarHybrid
								}
								persistShellLayoutPrefs(st)
								st.Touch(state.DomainSidebar)
							})
							m.Item("Projects").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupProjects).OnClick(func() {
								st.Sidebar.ThreadGrouping = state.GroupProjects
								if st.Sidebar.Mode == state.SidebarModeActivity {
									st.Sidebar.Mode = state.SidebarHybrid
								}
								persistShellLayoutPrefs(st)
								st.Touch(state.DomainSidebar)
							})
							m.Item("Folders").Radio(st.Sidebar.Mode != state.SidebarModeActivity && st.Sidebar.ThreadGrouping == state.GroupFolders).OnClick(func() {
								st.Sidebar.ThreadGrouping = state.GroupFolders
								if st.Sidebar.Mode == state.SidebarModeActivity {
									st.Sidebar.Mode = state.SidebarHybrid
								}
								persistShellLayoutPrefs(st)
								st.Touch(state.DomainSidebar)
							})
						})
						m.Separator()
						m.Item("Pages at top").Checked(st.Sidebar.NavPosition == state.NavTop).OnClick(func() {
							if st.Sidebar.NavPosition == state.NavTop {
								st.Sidebar.NavPosition = state.NavBottom
							} else {
								st.Sidebar.NavPosition = state.NavTop
							}
							persistShellLayoutPrefs(st)
							st.Touch(state.DomainSidebar)
						})
						m.Separator()
						m.Item("Page dock").Checked(st.Sidebar.NavPosition == state.NavDock).OnClick(func() {
							st.Sidebar.NavPosition = state.NavDock
							persistShellLayoutPrefs(st)
							st.Touch(state.DomainSidebar)
						})
						m.Item("Add project…").OnClick(func() {
							st.OpenAddProjectModal("", "", nil)
						})
					}, ui.PopoverMenuButtonOptions{
						Placement: ui.Placement{Side: ui.SideBottom, Align: style.End},
					})
				})
			})

		// Scrollable Threads / Captains list
		ui.ScrollView().Key("sb-threads-scroll").
			TrackScroll(st.Sidebar.EnsureScrollState()).
			Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Gap(2)).
			Children(func() {
				// Only the mode and split tab remake the list's sections, so
				// background updates leave the Captains rows, and a rename
				// field in one, in place.
				type listLayout struct {
					mode state.SidebarMode
					tab  state.SplitSidebarTab
				}
				ui.DynamicOn(func() listLayout {
					st.Track(state.DomainSidebar)
					return listLayout{mode: st.Sidebar.Mode, tab: st.Sidebar.ActiveSplitTab}
				}, func(l listLayout) {
					split := l.mode == state.SidebarSplit
					if split && l.tab == state.SplitTabCaptains {
						renderSidebarCaptains(st, false)
						return
					}
					if !split {
						// Keep priority rows above Captains without rebuilding a
						// Captain rename field on each background update.
						ui.Dynamic(func() {
							st.Track(state.DomainSidebar)
							if st.Sidebar.Mode != state.SidebarHybrid || st.Sidebar.ThreadGrouping != state.GroupStatusProjects {
								return
							}
							st.Track(state.DomainThreads, state.DomainData, state.DomainNav, state.DomainTheme)
							_ = act.version.Get()
							for _, g := range sidebarGroupedThreads(st, filteredSidebarThreads(st), c.Now()) {
								if g.priority() {
									renderThreadGroup(st, act, g.key, g.title, g.threads)
								}
							}
						})
						renderSidebarCaptains(st, true)
					}
					ui.Dynamic(func() {
						st.Track(state.DomainSidebar, state.DomainThreads, state.DomainData, state.DomainNav, state.DomainTheme)
						if l.mode != state.SidebarModeActivity {
							renderSidebarThreads(st, act)
							return
						}
						// Inbox / Working / Snoozed stay in the top scroll area;
						// Settled is pinned below.
						_ = act.version.Get()
						pruneAndScheduleGags(c, act, c.Now())
						renderSidebarActivity(st, act, collectActivityBuckets(st, act, filteredSidebarThreads(st)))
					})
				})
			})

		// Pin Settled to the bottom of the Activity sidebar above the footer divider.
		ui.Dynamic(func() {
			st.Track(state.DomainSidebar, state.DomainThreads, state.DomainData, state.DomainNav, state.DomainTheme)
			if st.Sidebar.Mode != state.SidebarModeActivity {
				return
			}
			_ = act.version.Get()
			activityBuckets := collectActivityBuckets(st, act, filteredSidebarThreads(st))
			if len(activityBuckets[actCatSettled]) == 0 {
				return
			}
			theme.Divider()
			ui.Column().Key("sb-activity-settled-bottom").
				Style(style.Width(style.Fill), style.Padding(4, 0, 2, 0), style.NoShrink(true)).
				Children(func() {
					renderActivitySection(st, act, activitySettledSection, activityBuckets[actCatSettled])
				})
		})

		ui.Show(func() bool { st.Track(state.DomainSidebar); return st.Sidebar.NavPosition == state.NavDock }, func() {
			theme.Divider()
			renderNavPages(st, true)
		})
		ui.Show(useUsageStrip.Get, func() {
			renderSidebarUsageStrip(st)
		})

		theme.Divider()

		// Sidebar Footer (Bottom Icon Nav bar + Settings)
		renderSidebarFooter(st, showBottomNav.Get, useUsageStrip.Get)
	})

	return sb
}

func renderMiniSegment(key, label string, active bool, onClick func()) {
	p := theme.Current()
	hovered := ui.NewSignal(false)
	attrs := []style.Attr{
		style.Height(theme.SizeCompact.Height()),
		style.Padding(0, theme.Space4),
		style.Radius(theme.ControlRadius),
		style.Align(style.Center),
		style.Justify(style.Center),
		theme.PressFade,
	}
	if active {
		attrs = append(attrs,
			style.Background(p.Thumb),
			style.BorderWidth(theme.HairlineWidth),
			style.BorderColor(p.Border),
			style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 2, Spread: 0, Color: p.ShadowKey}),
		)
	} else {
		attrs = append(attrs, style.Background(style.Transparent))
	}
	btn := ui.ButtonBase().Key(key).
		Style(attrs...).
		Label(label).
		OnHover(func(in bool) { hovered.Set(in) })
	btn.OnClick(onClick)
	btn.Children(func() {
		fg := p.TextSecondary
		if active {
			fg = p.Text
		}
		theme.Label(theme.SmallStrong, label, fg).Style(
			style.SingleLine(true),
			style.TextColor(func() style.Color {
				if active || hovered.Get() {
					return p.Text
				}
				return p.TextSecondary
			}),
		)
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

func renderNavPages(st *state.AppState, docked bool) {
	key := "sb-top-nav"
	if docked {
		key = "sb-page-dock"
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(1), style.Padding(0, 0, theme.Space6, 0), style.NoShrink(true)).Children(func() {
		ui.Dynamic(func() {
			st.Track(state.DomainNav, state.DomainData, state.DomainThreads, state.DomainSidebar, state.DomainTheme)
			p := theme.Current()
			activeRoute := st.ActiveRoute()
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
					theme.Label(theme.Body, pg.Label, fg).Style(style.SingleLine(true), style.Grow(1))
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
	})
}

// captainCrewStats counts a Captain's crew, how many of them are working and
// which of them need the user, using the same resolution as the Overview
// "Captain crew" card.
func captainCrewStats(st *state.AppState, capThread protocol.Thread) (crewCount, workingCrew int, needYou []protocol.Thread) {
	crew, unresolved := st.CaptainCrew(capThread)
	for _, th := range crew {
		if state.CrewWorking(th) {
			workingCrew++
		}
		if st.NeedsYou(th) {
			needYou = append(needYou, th)
		}
	}
	return len(crew) + unresolved, workingCrew, needYou
}

// crewNeedsYouLabel is the Captain row subtitle while crew, not the Captain
// itself, wait on the user.
func crewNeedsYouLabel(n int) string {
	if n == 1 {
		return "Crew needs you"
	}
	return fmt.Sprintf("%d crew need you", n)
}

// crewNeedsYouTooltip names the crew waiting on the user and what each asks.
func crewNeedsYouTooltip(st *state.AppState, needYou []protocol.Thread) string {
	lines := make([]string, 0, len(needYou))
	for _, th := range needYou {
		title := th.Title
		if title == "" {
			title = th.ID
		}
		lines = append(lines, title+": "+st.AttentionLabel(th))
	}
	return strings.Join(lines, "\n")
}

// captainCrewSubtitle is the Captain row's crew line: "3 crew", or
// "3 crew · 1 working" while any crew member is working.
func captainCrewSubtitle(crewCount, workingCrew int) string {
	if workingCrew > 0 {
		return fmt.Sprintf("%d crew · %d working", crewCount, workingCrew)
	}
	return fmt.Sprintf("%d crew", crewCount)
}

// sidebarGroupHeader builds a collapsible group heading in the SectionLabel
// language: caption title, faint tabular count, and a chevron that shows only
// while the heading is hovered or the group is collapsed. Ask Clicked on it.
func sidebarGroupHeader(key, title string, count int, showCount, collapsed bool) ui.Element {
	p := theme.Current()
	hovered := ui.NewSignal(false)
	hdr := ui.ButtonBase().Key(key).
		Style(
			style.Height(theme.SizeDefault.Height()),
			style.Padding(0, theme.Space8),
			style.Radius(theme.RowRadius),
			style.Align(style.Center),
			style.Gap(theme.Space6),
			style.Cursor(style.CursorPointer),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.Hover)),
			theme.HoverFade,
		).
		Label(title).
		OnHover(func(in bool) { hovered.Set(in) })
	hdr.Children(func() {
		if strings.HasPrefix(key, "tgrp-proj-") {
			theme.Icon("cube", theme.IconControl, p.AccentInk)
		}
		theme.Label(theme.SmallStrong, title, p.TextMuted).Style(style.Grow(1),
			style.SingleLine(true),
			style.TextColor(func() style.Color {
				if hovered.Get() {
					return p.TextSecondary
				}
				return p.TextMuted
			}),
		)
		if showCount {
			theme.Tabular(theme.Label(theme.Caption, fmt.Sprintf("%d", count), p.TextFaint)).Style(style.SingleLine(true))
		}
		ui.Show(func() bool { return hovered.Get() || collapsed }, func() {
			chev := "chevron.down"
			if collapsed {
				chev = "chevron.right"
			}
			theme.Icon(chev, 10, p.TextFaint)
		})
	})
	return hdr
}

// sidebarCaptains returns the unarchived Captains matching the sidebar
// filter, and how many are unarchived.
func sidebarCaptains(st *state.AppState) (visible []protocol.Thread, total int) {
	filter := strings.ToLower(strings.TrimSpace(st.Sidebar.ThreadFilter))
	visible = make([]protocol.Thread, 0, len(st.Captains))
	for _, capThread := range st.Captains {
		if capThread.Archived {
			continue
		}
		total++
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
	return state.ApplySidebarThreadOrder(visible, st.Preferences.SidebarThreadOrder), total
}

const captainsGroupKey = "captains"

func renderSidebarCaptains(st *state.AppState, collapsible bool) {
	ui.Dynamic(func() {
		st.Track(state.DomainSidebar, state.DomainThreads, state.DomainData, state.DomainNav, state.DomainTheme)
		renderSidebarCaptainsHeader(st, collapsible)
	})
	// Rows are keyed by Captain ID so an update keeps every row, and a
	// row being renamed keeps its field and focus.
	ui.For(func() []string {
		st.Track(state.DomainSidebar, state.DomainThreads, state.DomainData)
		if collapsible && st.Sidebar.CollapsedGroups[captainsGroupKey] {
			return nil
		}
		visible, _ := sidebarCaptains(st)
		ids := make([]string, len(visible))
		for i, capThread := range visible {
			ids[i] = capThread.ID
		}
		return ids
	}, func(id string) string { return id }, func(id string) {
		ui.Show(func() bool {
			st.Track(state.DomainThreads)
			return st.Rename.Editing(id, state.RenameSurfaceSidebar)
		}, func() {
			// Made once: updates while renaming must not remake the field.
			ui.Untrack(func() struct{} {
				if capThread, ok := findCaptain(st, id); ok {
					renderCaptainRow(st, capThread, nil)
				}
				return struct{}{}
			})
		}, func() {
			ui.Dynamic(func() {
				st.Track(state.DomainSidebar, state.DomainThreads, state.DomainData, state.DomainNav, state.DomainTheme)
				if capThread, ok := findCaptain(st, id); ok {
					visible, _ := sidebarCaptains(st)
					renderCaptainRow(st, capThread, threadIDsOf(visible))
				}
			})
		})
	})
}

func findCaptain(st *state.AppState, id string) (protocol.Thread, bool) {
	for _, capThread := range st.Captains {
		if capThread.ID == id {
			return capThread, true
		}
	}
	return protocol.Thread{}, false
}

// renderSidebarCaptainsHeader renders the Captains header, and in place of
// rows the create row or the no-match note.
func renderSidebarCaptainsHeader(st *state.AppState, collapsible bool) {
	p := theme.Current()
	visible, totalCaptains := sidebarCaptains(st)

	collapsed := collapsible && st.Sidebar.CollapsedGroups[captainsGroupKey]

	if collapsible {
		ui.Row().Key("sb-captains-hdr").
			Style(style.Width(style.Fill), style.Padding(theme.Space4, 0, 0, 0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(4)).
			Children(func() {
				toggle := sidebarGroupHeader("tgrp-"+captainsGroupKey, "Captains", len(visible), totalCaptains > 0, collapsed).Style(style.Grow(1))
				toggle.OnClick(func() {
					if st.Sidebar.CollapsedGroups == nil {
						st.Sidebar.CollapsedGroups = make(map[string]bool)
					}
					st.Sidebar.CollapsedGroups[captainsGroupKey] = !collapsed
					st.Touch(state.DomainSidebar)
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

	switch {
	case collapsed:
	case totalCaptains == 0:
		renderCreateCaptainRow(st)
	case len(visible) == 0:
		theme.Label(theme.Small, "No captains match filter", p.TextFaint).Style(style.Padding(theme.Space4, 10))
	}
}

func renderCreateCaptainRow(st *state.AppState) {
	p := theme.Current()
	hovered := ui.NewSignal(false)
	row := theme.ListRow("sb-create-captain-row", theme.ListRowSpec{Selected: st.ShowNewCaptainModal}).
		Label("Create a Captain…").
		OnHover(func(in bool) { hovered.Set(in) })
	row.OnClick(func() {
		st.OpenNewCaptainModal()
	})
	row.Children(func() {
		theme.Icon("sparkles", theme.IconControl, p.AccentInk)
		theme.Label(theme.Body, "Create a Captain…", p.TextMuted).Style(
			style.SingleLine(true),
			style.Grow(1),
			style.TextColor(func() style.Color {
				if st.ShowNewCaptainModal || hovered.Get() {
					return p.TextSecondary
				}
				return p.TextMuted
			}),
		)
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

// renderCaptainRow renders a Captain row. groupIDs are the visible
// Captains' IDs; a row being renamed takes no drops.
func renderCaptainRow(st *state.AppState, capThread protocol.Thread, groupIDs []string) {
	p := theme.Current()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == capThread.ID
	crewCount, workingCrew, crewNeedYou := captainCrewStats(st, capThread)

	title := capThread.Title
	if title == "" {
		title = "Untitled captain"
	}

	isError := capThread.Status == protocol.ThreadStatusError
	errMsg := ""
	if isError {
		errMsg = st.ThreadErrorMessage(capThread)
	}

	dragging := ui.NewSignal(false)
	row := ui.Row().Key("crow-cap-"+capThread.ID).
		Style(style.Width(style.Fill), style.Padding(0, theme.Space6, 0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.Cursor(style.CursorPointer), style.NoShrink(true),
			style.Opacity(func() float32 {
				if dragging.Get() {
					return 0.45
				}
				return 1
			}))
	dragSidebarThread(row, DragSidebarThread{ThreadID: capThread.ID, GroupKey: captainsGroupKey, FolderID: capThread.FolderID, IsCaptain: true}, dragging)
	styleThreadLink(st, row, p, capThread.ID, isSelected)

	captainNeedsYou := st.NeedsYou(capThread)
	needsAttention := captainNeedsYou || len(crewNeedYou) > 0
	attentionLabel := ""
	if captainNeedsYou {
		attentionLabel = st.AttentionLabel(capThread)
	} else if needsAttention {
		attentionLabel = crewNeedsYouLabel(len(crewNeedYou))
	}
	if isError {
		tipDetail := errMsg
		if tipDetail == "" {
			tipDetail = "Captain run failed."
		}
		row.Tooltip(tipDetail + "\n" + state.ErrorRecoveryHint(errMsg))
	} else if captainNeedsYou {
		row.Tooltip(st.AttentionTooltip(capThread))
	} else if needsAttention {
		row.Tooltip(crewNeedsYouTooltip(st, crewNeedYou))
	}

	fg := p.TextSecondary
	if capThread.UnreadCount > 0 || isSelected {
		fg = p.Text
	}

	captainID := capThread.ID
	pendingLaunch := st.PendingLaunch(captainID)
	isPending := state.IsPendingLaunchID(captainID)
	row.PopoverMenu(func(m *ui.Menu) {
		m.Item("Open in New Tab").OnClick(func() {
			st.NewTab(state.Route{Kind: state.RouteThread, ID: captainID})
		})
		if !isPending {
			m.Item("Rename…").OnClick(func() {
				st.BeginThreadRename(captainID, state.RenameSurfaceSidebar)
			})
		}
		if isError {
			m.Item("Retry").OnClick(func() {
				retryCaptainThread(st, capThread)
				st.OpenOrFocusThread(captainID)
			})
		}
		if !isPending {
			m.Item("Demote to Thread").OnClick(func() {
				st.Captains = slices.DeleteFunc(st.Captains, func(t protocol.Thread) bool { return t.ID == captainID })
				if th, ok := st.FindThread(captainID); ok {
					th.Kind = protocol.ThreadKindThread
					th.CaptainMeta = nil
				}
				st.Touch(state.DomainThreads)
				runShellBackend(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodCaptainDemote, protocol.IDParams{ID: captainID}, nil)
				})
				st.PushToast(state.ToastInfo, "Captain demoted", "Converted back to a standard thread")
			})
			m.Separator()
			m.Item("Archive").Danger().OnClick(func() {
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
				st.Touch(state.DomainThreads)
				runShellBackend(st, func(ctx context.Context) error {
					return st.Backend.ArchiveThread(ctx, captainID, true)
				})
			})
		} else {
			m.Separator()
		}
		m.Item("Delete").Danger().OnClick(func() {
			deleteCaptainThread(st, captainID, title)
		})
	})

	renaming := st.Rename.Editing(captainID, state.RenameSurfaceSidebar)
	if !renaming {
		attachSidebarReorderTarget(st, row, sidebarReorderTarget{threadID: captainID, groupKey: captainsGroupKey, isCaptain: true, groupIDs: groupIDs})
	}
	row.Children(func() {
		// While renaming, a plain row hosts the field so its clicks don't open the thread.
		var openBtn ui.Element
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
		openBtn.Style(style.Grow(1), style.Shrink(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(8))

		openBtn.Children(func() {
			// Captain avatar face
			ui.Row().
				Style(style.Width(24), style.Height(24), style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.ControlRadius), style.Background(p.Hover), style.NoShrink(true)).
				Children(func() {
					if capThread.CaptainMeta != nil && capThread.CaptainMeta.AvatarEmoji != "" {
						theme.Label(theme.Body, capThread.CaptainMeta.AvatarEmoji, p.Text).Style(style.SingleLine(true))
					} else {
						theme.Icon("sparkles", 13, p.AccentInk)
					}
				})

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				// Line 1: Title + status spinner/dot
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					if renaming {
						spec := theme.BodyStrong.Spec()
						draftSig := ui.NewSignal(st.Rename.Draft)
						ui.Watch(draftSig.Get, func(v, prev string) {
							if v != prev {
								st.Rename.Draft = v
							}
						})
						theme.InlineEdit(draftSig, theme.InlineEditOptions{
							Label:      "Captain name",
							MaxLength:  state.MaxThreadTitleLen,
							FontSize:   spec.Size,
							FontWeight: spec.Weight,
							OnCommit:   st.CommitThreadRename,
							OnCancel:   func() { st.CancelThreadRenameFor(captainID, state.RenameSurfaceSidebar) },
						}).Key("crow-cap-rename-" + captainID)
					} else {
						theme.Label(theme.BodyStrong, title, fg).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1))
					}
					switch {
					case capThread.Status == protocol.ThreadStatusWorking:
						theme.WorkingMeter(theme.IconRow)
					case isError:
						theme.Dot(p.Danger)
					case needsAttention:
						theme.Dot(p.Warning)
					case capThread.UnreadCount > 0:
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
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
						theme.Label(theme.Small, stepLbl, p.AccentInk).Style(style.SingleLine(true))
					case captainNeedsYou:
						theme.Label(theme.Small, attentionLabel, p.WarningInk).Style(style.SingleLine(true))
					case isError:
						sub := "Error · Click for options"
						if summary := state.CompactErrorSummary(errMsg, 44); summary != "" {
							sub = "Error · " + summary
						}
						theme.Label(theme.Small, sub, p.DangerInk).Style(style.SingleLine(true))
					case needsAttention:
						// Crew-only needs-you ranks below the Captain's own error.
						theme.Label(theme.Small, attentionLabel, p.WarningInk).Style(style.SingleLine(true))
					case crewCount > 0:
						theme.Label(theme.Small, captainCrewSubtitle(crewCount, workingCrew), p.TextMuted).Style(style.SingleLine(true))
					case capThread.Status == protocol.ThreadStatusWorking:
						theme.Label(theme.Small, "Active", p.AccentInk).Style(style.SingleLine(true))
					default:
						sub := "Captain"
						if capThread.CaptainMeta != nil && capThread.CaptainMeta.Alias != "" {
							sub = "@" + capThread.CaptainMeta.Alias
						}
						theme.Label(theme.Small, sub, p.TextMuted).Style(style.SingleLine(true))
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
	return state.ApplySidebarThreadOrder(filtered, st.Preferences.SidebarThreadOrder)
}

func renderSidebarThreads(st *state.AppState, act *sidebarActivityState) {
	p := theme.Current()
	filter := strings.ToLower(strings.TrimSpace(st.Sidebar.ThreadFilter))
	filtered := filteredSidebarThreads(st)

	if len(filtered) == 0 {
		msg := "No threads yet. Enjoy the silence."
		if filter != "" {
			msg = "No threads match filter"
		}
		ui.Column().Style(style.Width(style.Fill), style.Padding(16, 10), style.Gap(6)).Children(func() {
			theme.Label(theme.Small, msg, p.TextSecondary)
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Keycap("⌘N")
				theme.Label(theme.Small, "Start a conversation", p.TextMuted)
			})
			if (st.Sidebar.ThreadGrouping == state.GroupProjects || st.Sidebar.ThreadGrouping == state.GroupStatusProjects) && filter == "" {
				renderSidebarAddProjectButton(st)
			}
		})
		return
	}

	switch st.Sidebar.ThreadGrouping {
	case state.GroupProjects, state.GroupStatusProjects:
		_ = act.version.Get()
		renderThreadsByProject(st, act, filtered)
	case state.GroupFolders:
		renderThreadsByFolder(st, act, filtered)
	default:
		renderThreadsFlat(st, act, filtered)
	}
}

func renderThreadsFlat(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) {
	for _, g := range sidebarFlatGroups(threads) {
		renderThreadGroup(st, act, g.key, g.title, g.threads)
	}
}

func renderThreadsByProject(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread) {
	projects := false
	for _, g := range sidebarGroupedThreads(st, threads, ui.Current().Now()) {
		if st.Sidebar.Mode == state.SidebarHybrid && st.Sidebar.ThreadGrouping == state.GroupStatusProjects && g.priority() {
			continue
		}
		if st.Sidebar.ThreadGrouping == state.GroupStatusProjects && !projects && strings.HasPrefix(g.key, "proj-") {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Projects"}).Style(style.Margin(theme.Space8, 0, 0, 0))
			projects = true
		}
		if g.projectID != "" {
			projID := g.projectID
			renderThreadGroupWithMenu(st, act, g.key, g.title, g.threads, func(m *ui.Menu) {
				buildProjectGroupMenu(m, st, projID)
			})
		} else {
			renderThreadGroup(st, act, g.key, g.title, g.threads)
		}
	}
	renderSidebarAddProjectButton(st)
}

func renderSidebarAddProjectButton(st *state.AppState) {
	p := theme.Current()
	hovered := ui.NewSignal(false)
	addBtn := theme.ListRow("sb-add-project-btn", theme.ListRowSpec{Height: theme.SizeDefault.Height()}).
		Style(style.Margin(theme.Space4, 0, 0, 0)).
		Label("+ Add project").
		OnHover(func(in bool) { hovered.Set(in) })
	addBtn.OnClick(func() {
		st.OpenAddProjectModal("", "", nil)
	})
	addBtn.Children(func() {
		ui.Dynamic(func() {
			fg := p.TextMuted
			if hovered.Get() {
				fg = p.TextSecondary
			}
			theme.Icon("folder.badge.plus", theme.IconControl, fg)
		})
		theme.Label(theme.Small, "+ Add project", p.TextMuted).Style(
			style.SingleLine(true),
			style.TextColor(func() style.Color {
				if hovered.Get() {
					return p.TextSecondary
				}
				return p.TextMuted
			}),
		)
	})
}

// DragSidebarThread is the drag payload of sidebar thread and captain rows.
type DragSidebarThread = state.DragSidebarThread

// dragSidebarThread makes row drag payload to folders, rows and composers,
// and sets dragging while it does. Pending launches have no thread to drag
// yet.
func dragSidebarThread(row ui.Element, payload DragSidebarThread, dragging *ui.Signal[bool]) {
	if state.IsPendingLaunchID(payload.ThreadID) {
		return
	}
	row.Drag(payload).
		OnDragging(func(d bool) { dragging.Set(d) })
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
	st.Touch(state.DomainThreads)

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
	for _, g := range sidebarFolderGroups(st, threads) {
		renderFolderDropSection(st, act, g.folderID, g.key, g.title, g.threads)
	}
}

func renderFolderDropSection(st *state.AppState, act *sidebarActivityState, folderID, groupKey, title string, items []protocol.Thread) {
	p := theme.Current()
	collapsed := st.Sidebar.CollapsedGroups[groupKey]
	dragOver := ui.NewSignal(false)

	sec := ui.Column().Key("fld-drop-"+groupKey).
		Style(
			style.Width(style.Fill),
			style.Radius(theme.RowRadius),
			style.Gap(1),
			style.Background(func() style.Color {
				if dragOver.Get() {
					return p.AccentSoft
				}
				return style.Transparent
			}),
			style.BorderWidth(func() float32 {
				if dragOver.Get() {
					return theme.HairlineWidth
				}
				return 0
			}),
			style.BorderColor(p.Accent),
		).
		OnDragOver(func(_ DragSidebarThread, over bool) {
			dragOver.Set(over)
		}).
		OnDrop(func(dropped DragSidebarThread, _ ui.Point) {
			dragOver.Set(false)
			if dropped.ThreadID != "" {
				moveThreadToFolder(st, dropped.ThreadID, folderID)
			}
		})

	sec.Children(func() {
		hdr := sidebarGroupHeader("tgrp-"+groupKey, title, len(items), true, collapsed).Style(style.Width(style.Fill))
		hdr.OnClick(func() {
			if st.Sidebar.CollapsedGroups == nil {
				st.Sidebar.CollapsedGroups = make(map[string]bool)
			}
			st.Sidebar.CollapsedGroups[groupKey] = !collapsed
			st.Touch(state.DomainSidebar)
		})

		if collapsed {
			return
		}
		if len(items) == 0 {
			theme.Label(theme.Small, "Drop threads here", p.TextFaint).Style(style.Padding(theme.Space4, 10, theme.Space6, 30))
			return
		}
		target := sidebarReorderTarget{groupKey: groupKey, folderID: folderID, crossGroup: true, groupIDs: threadIDsOf(items)}
		for _, th := range items {
			renderThreadRow(st, act, th, target)
		}
	})
}

func buildProjectGroupMenu(m *ui.Menu, st *state.AppState, projectID string) {
	m.Item("Project settings…").OnClick(func() {
		st.Sidebar.SettingsProjectID = projectID
		st.Touch(state.DomainSidebar)
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	})
	m.Separator()
	m.Item("Remove project…").OnClick(func() {
		ConfirmRemoveProject(st, projectID)
	})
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
		st.Touch(state.DomainSidebar)
	})
	if menu != nil {
		hdr.PopoverMenu(menu)
	}

	if collapsed {
		return
	}
	target := sidebarReorderTarget{groupKey: groupKey, groupIDs: threadIDsOf(items)}
	for _, th := range items {
		renderThreadRow(st, act, th, target)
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
	ui.Row().Style(style.Width(theme.IconRow), style.Height(theme.IconRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		switch {
		case th.Status == protocol.ThreadStatusError:
			theme.Dot(p.Danger)
		case needsAttention:
			theme.Icon("hand.raised", theme.IconControl, p.WarningInk)
		case th.Status == protocol.ThreadStatusWorking:
			theme.WorkingMeter(theme.IconRow)
		case th.Settled || th.Disposition == protocol.DispositionSettled:
			theme.Icon("checkmark.circle", theme.IconControl, p.SuccessInk)
		case th.UnreadCount > 0:
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
		default:
			theme.Icon("checkmark.circle", 13, p.TextMuted)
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
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("+%d", ds.Additions), p.DiffAdd)).Style(style.SingleLine(true))
		}
		if ds.Deletions > 0 {
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("-%d", ds.Deletions), p.DiffDel)).Style(style.SingleLine(true))
		}
	})
}

// renderThreadRow renders th as a row of the group target names.
func renderThreadRow(st *state.AppState, act *sidebarActivityState, th protocol.Thread, target sidebarReorderTarget) {
	c := ui.Current()
	groupKey := target.groupKey
	target.threadID = th.ID
	p := theme.Current()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == th.ID
	unread := th.UnreadCount > 0

	title := th.Title
	if title == "" {
		title = "Untitled thread"
	}

	hovered := ui.NewSignal(false)
	dragging := ui.NewSignal(false)

	row := ui.ButtonBase().Key("trow-"+groupKey+"-"+th.ID).
		Style(
			style.Width(style.Fill),
			style.Padding(0, theme.Space8, 0, theme.Space4),
			style.Align(style.Center),
			style.Gap(theme.Space6),
			style.Cursor(style.CursorPointer),
			style.NoShrink(true),
			style.Opacity(func() float32 {
				if dragging.Get() {
					return 0.45
				}
				return 1
			}),
		).
		Label(title).
		OnHover(func(in bool) { hovered.Set(in) })
	dragSidebarThread(row, DragSidebarThread{ThreadID: th.ID, GroupKey: groupKey, FolderID: target.folderID}, dragging)
	attachSidebarReorderTarget(st, row, target)
	styleThreadLink(st, row, p, th.ID, isSelected)
	compact := st.Sidebar.ThreadGrouping == state.GroupStatusProjects && st.PendingLaunch(th.ID) == nil && th.Status != protocol.ThreadStatusError && th.DiffStat == nil && !st.IsRemoteHost(th.HostID)
	if compact {
		row.Style(style.Height(34))
		if strings.HasPrefix(groupKey, "proj-") {
			row.Style(style.Padding(0, theme.Space8, 0, theme.Space20))
		}
	}

	needsAttention := th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0)
	if needsAttention {
		row.Tooltip(st.AttentionTooltip(th))
	}

	titleColor := p.TextSecondary
	if unread || isSelected {
		titleColor = p.Text
	}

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
	if groupKey == "snoozed" {
		relTime = formatSnoozeRemaining(th.SnoozedUntil, now)
	}
	projName := sidebarProjectName(st, th.ProjectID)

	row.Children(func() {
		if groupKey == "snoozed" {
			theme.Icon("clock", theme.IconControl, p.WarningInk)
		} else {
			sidebarStatusGlyph(th, needsAttention)
		}
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Label(theme.BodyStrong, title, titleColor).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1))
				// Hover swaps the time for the row's actions. The button stays
				// mounted so its menu survives the pointer leaving the row, and
				// takes no input at rest so a click there opens the thread.
				more := theme.Button("trow-more-"+groupKey+"-"+th.ID, theme.ButtonSpec{
					Variant: theme.ButtonGhost,
					Size:    theme.SizeCompact,
					Icon:    "ellipsis",
					Tooltip: "Thread actions",
				}).Style(
					style.Width(20),
					style.Height(16),
					style.Position(style.Absolute),
					style.Right(0),
					style.Top(0),
					style.Opacity(func() float32 {
						if hovered.Get() {
							return 1
						}
						return 0
					}),
				).IgnoreInput(func() bool { return !hovered.Get() })
				more.PopoverMenuButton(func(m *ui.Menu) {
					buildThreadContextMenu(m, st, act, th, curCat)
				}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Side: ui.SideBottom, Align: style.End}})
				if relTime != "" {
					theme.Tabular(theme.Label(theme.Small, relTime, p.TextFaint)).Style(
						style.SingleLine(true),
						style.Shrink(0),
						style.Opacity(func() float32 {
							if hovered.Get() {
								return 0
							}
							return 1
						}),
					)
				}
			})

			if compact {
				return
			}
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
				theme.Label(theme.Small, subText, subColor).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1))

				if th.HostID != "" && st.IsRemoteHost(th.HostID) {
					ui.Row().Key("trow-host-"+th.ID).
						Style(style.Padding(0, 5), style.Height(16), style.Radius(theme.PillRadius), style.Background(p.Hover), style.Align(style.Center), style.NoShrink(true)).
						Children(func() {
							theme.Label(theme.Caption, st.HostDisplayName(th.HostID), p.TextMuted).Style(style.SingleLine(true))
						})
				}

				sidebarDiffStat(th.DiffStat)
			})
		})
	})

	if th.Kind != protocol.ThreadKindCaptain {
		seen := map[string]bool{th.ID: true}
		for _, sub := range st.SubagentsForParent(th.ID) {
			renderSubagentRow(st, groupKey, sub, 0, seen)
		}
	}
}

const maxSidebarSubagentDepth = 3

// renderSubagentRow renders a subagent as a compact row indented under its
// parent thread's row, with a connector rule and its live status, recursing
// up to maxSidebarSubagentDepth levels for nested child subagents.
func renderSubagentRow(st *state.AppState, groupKey string, sub protocol.Thread, depth int, seen map[string]bool) {
	if sub.ID == "" || seen[sub.ID] {
		return
	}
	seen[sub.ID] = true
	p := theme.Current()
	activeRoute := st.ActiveRoute()
	isSelected := activeRoute.Kind == state.RouteThread && activeRoute.ID == sub.ID
	title := sub.Title
	if title == "" {
		title = "Subagent"
	}
	needsAttention := sub.NeedsAttention || sub.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(sub.ID)) > 0
	titleColor := p.TextSecondary
	if isSelected {
		titleColor = p.Text
	}
	// A subagent that stopped working is done: show the settled check.
	glyph := sub
	if glyph.Status == protocol.ThreadStatusIdle && glyph.ActiveRunID == "" {
		glyph.Settled = true
	}

	subID := sub.ID
	indent := float32(14 + depth*12)
	ui.Row().Key("trow-sub-indent-"+groupKey+"-"+sub.ID).
		Style(style.Width(style.Fill), style.Padding(0, 0, 0, indent), style.NoShrink(true)).
		Children(func() {
			row := ui.ButtonBase().Key("trow-sub-"+groupKey+"-"+sub.ID).
				Style(
					style.Width(style.Fill),
					style.Padding(0, theme.Space8, 0, theme.Space4),
					style.Align(style.Center),
					style.Gap(theme.Space6),
					style.Cursor(style.CursorPointer),
					style.NoShrink(true),
				).
				Label(title).
				OnClick(func() { st.OpenOrFocusThread(subID) })
			theme.StyleListRow(row, p, theme.ListRowSpec{Height: 26, Selected: isSelected})
			if needsAttention {
				row.Tooltip(st.AttentionTooltip(sub))
			}
			row.Children(func() {
				ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(p.Hairline), style.NoShrink(true))
				sidebarStatusGlyph(glyph, needsAttention)
				theme.Label(theme.Small, title, titleColor).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1))
			})
		})

	if depth+1 < maxSidebarSubagentDepth {
		for _, child := range st.SubagentsForParent(sub.ID) {
			renderSubagentRow(st, groupKey, child, depth+1, seen)
		}
	}
}

func snoozeThread(st *state.AppState, act *sidebarActivityState, threadID string, opt snoozeOption, from activityCategory, now time.Time) {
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
	st.Touch(state.DomainThreads)
	if act != nil {
		act.snoozeFor.Set("")
		playGag(act, threadID, gagSnooze, from)
	}
	st.PushToastEffect(state.ToastInfo, state.ToastSleep, "Sleeping until "+lowerSnoozeWhen(opt.label), title, "z-index: 1", "z-index: 2", "z-index: 3")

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

func settleThread(st *state.AppState, act *sidebarActivityState, threadID string, from activityCategory) {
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
	st.Touch(state.DomainThreads)
	if act != nil {
		if act.snoozeFor.Peek() == threadID {
			act.snoozeFor.Set("")
		}
		playGag(act, threadID, gagSettle, from)
	}
	st.PushToastEffect(state.ToastSuccess, state.ToastStamp, "Settled.", title, "FINAL", "FINAL_FINAL", "FINAL_FINAL_v2")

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

func reopenThread(st *state.AppState, act *sidebarActivityState, threadID string, from activityCategory) {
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
	st.Touch(state.DomainThreads)
	if act != nil {
		if act.snoozeFor.Peek() == threadID {
			act.snoozeFor.Set("")
		}
		playGag(act, threadID, gagUndo, from)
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

	m.Item("Open in New Tab").OnClick(func() {
		st.NewTab(state.Route{Kind: state.RouteThread, ID: threadID})
	})
	if state.IsPendingLaunchID(threadID) {
		if pl := st.PendingLaunch(threadID); pl != nil && pl.Failed && pl.RetryFn != nil {
			m.Item("Retry").OnClick(func() {
				pl.RetryFn()
				st.OpenOrFocusThread(threadID)
			})
		}
		m.Separator()
		m.Item("Delete").Danger().OnClick(func() {
			st.DismissPendingLaunch(threadID)
		})
		return
	}
	m.Separator()

	// Glitched Snooze / Settle / Back to inbox actions available in all modes.
	m.Submenu("Snooze", func(sub *ui.Menu) {
		for _, opt := range snoozeOptions {
			o := opt
			sub.Item(o.emoji + " " + o.label).Subtitle(o.joke).OnClick(func() {
				snoozeThread(st, act, threadID, o, curCat, now)
			})
		}
	})
	if curCat == actCatSnoozed || curCat == actCatSettled {
		m.Item("Back to inbox").OnClick(func() {
			reopenThread(st, act, threadID, curCat)
		})
	}
	if curCat != actCatSettled {
		m.Item("Mark settled").OnClick(func() {
			settleThread(st, act, threadID, curCat)
		})
	}

	m.Separator()
	m.Submenu("Move to Project", func(m *ui.Menu) {
		for _, pr := range st.Projects {
			proj := pr
			m.Submenu(proj.Name, func(sub *ui.Menu) {
				sub.Item("New worktree").
					Radio(th.ProjectID == proj.ID && th.WorktreeMode == "worktree").
					OnClick(func() {
						moveThreadToProject(st, threadID, proj.ID, "worktree", proj.DefaultBranch)
					})
				sub.Item("Current checkout").
					Radio(th.ProjectID == proj.ID && th.WorktreeMode == "checkout").
					OnClick(func() {
						moveThreadToProject(st, threadID, proj.ID, "checkout", proj.DefaultBranch)
					})
			})
		}
		if th.Kind != protocol.ThreadKindCaptain {
			if len(st.Projects) > 0 {
				m.Separator()
			}
			m.Item("Scratch (no project)").Radio(th.ProjectID == "").OnClick(func() {
				moveThreadToProject(st, threadID, "", "scratch", "")
			})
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
				sub.Item(name).Subtitle(sidebarHostSubtitle(dst)).OnClick(func() {
					moveThreadToHost(st, threadID, dst.ID)
				})
			}
		})
	}
	if len(st.Folders) > 0 {
		m.Submenu("Move to Folder", func(m *ui.Menu) {
			for _, fld := range st.Folders {
				fid := fld.ID
				m.Item(fld.Name).Radio(th.FolderID == fid).OnClick(func() {
					moveThreadToFolder(st, threadID, fid)
				})
			}
			m.Separator()
			m.Item("Unfiled").Radio(th.FolderID == "").OnClick(func() {
				moveThreadToFolder(st, threadID, "")
			})
		})
	}
	pinLabel := "Pin Thread"
	if th.Pinned {
		pinLabel = "Unpin Thread"
	}
	m.Item(pinLabel).OnClick(func() {
		if cur, ok := st.FindThread(threadID); ok {
			pinned := !cur.Pinned
			cur.Pinned = pinned
			st.Touch(state.DomainThreads)
			runShellBackend(st, func(ctx context.Context) error {
				return st.Backend.PinThread(ctx, threadID, pinned)
			})
		}
	})
	m.Separator()
	m.Item("Archive").Danger().OnClick(func() {
		if cur, ok := st.FindThread(threadID); ok {
			cur.Archived = true
			st.Touch(state.DomainThreads)
			runShellBackend(st, func(ctx context.Context) error {
				return st.Backend.ArchiveThread(ctx, threadID, true)
			})
		}
	})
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
	return collectActivityBucketsAt(st, act, threads, ui.Current().Now())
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
	collapsed := activitySectionCollapsed(st, spec)

	ui.Column().Key("act-sec-"+spec.key).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
		var hdr ui.Element
		if spec.collapsible {
			hdr = ui.ButtonBase().Key("act-hdr-"+spec.key).
				Style(
					style.Width(style.Fill),
					style.Height(theme.SizeDefault.Height()),
					style.Padding(0, theme.Space8),
					style.Radius(theme.RowRadius),
					style.Align(style.Center),
					style.Justify(style.SpaceBetween),
					style.Cursor(style.CursorPointer),
					style.Background(style.Transparent),
					style.Hover(style.Background(p.Hover)),
					theme.HoverFade,
				).
				Label(spec.title)
			hdr.OnClick(func() {
				if st.Sidebar.CollapsedGroups == nil {
					st.Sidebar.CollapsedGroups = make(map[string]bool)
				}
				st.Sidebar.CollapsedGroups[spec.key] = !collapsed
				st.Touch(state.DomainSidebar)
			})
		} else {
			hdr = ui.Row().Key("act-hdr-"+spec.key).
				Style(style.Width(style.Fill), style.Height(theme.SizeDefault.Height()), style.Padding(0, theme.Space8), style.Align(style.Center), style.Justify(style.SpaceBetween))
		}

		hdr.Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				if spec.pulsingDot {
					dotAttrs := []style.Attr{
						style.Width(6),
						style.Height(6),
						style.Radius(3),
						style.Background(spec.color),
						style.NoShrink(true),
					}
					ui.Show(func() bool { return !c.Preferences().ReduceMotion }, func() {
						op := ui.Keyframes([]ui.Keyframe{
							{Value: 1},
							{At: 900 * time.Millisecond, Value: 0.35, Ease: theme.EaseInOut},
						}, ui.KeyframeOptions{
							Repeat:    ui.RepeatForever,
							Alternate: true,
						})
						ui.Box().Key("act-working-dot").Style(append(slices.Clone(dotAttrs), ui.LiveOpacity(op))...)
					}, func() {
						ui.Box().Key("act-working-dot").Style(dotAttrs...)
					})
				} else if svg := theme.GlitchedSVG(spec.svgName); svg != nil {
					ui.Icon(svg).Style(style.FontSize(12), style.TextColor(spec.color))
				}
				theme.Label(theme.Caption, spec.title, p.TextMuted).Style(style.SingleLine(true))
				if len(items) > 0 {
					theme.Tabular(theme.Label(theme.Caption, fmt.Sprintf("%d", len(items)), p.TextFaint)).Style(style.SingleLine(true))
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
			theme.Label(theme.Small, spec.emptyText, p.TextFaint).
				Key("act-empty-" + spec.key).
				Style(style.Padding(theme.Space4, 10, theme.Space6, 10))
			return
		}

		groupIDs := threadIDsOf(items)
		if spec.cat == actCatSettled {
			ui.ScrollView().Key("act-settled-scroll").
				Style(style.Width(style.Fill), style.MaxHeight(220), style.Gap(2)).
				Children(func() {
					for _, th := range items {
						renderActivityRow(st, act, th, spec, groupIDs)
					}
				})
			return
		}

		for _, th := range items {
			renderActivityRow(st, act, th, spec, groupIDs)
		}
	})
}

func renderActivityRow(st *state.AppState, act *sidebarActivityState, th protocol.Thread, spec activitySectionSpec, groupIDs []string) {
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

	hovered := ui.NewSignal(false)
	dragging := ui.NewSignal(false)
	threadID := th.ID
	snoozeOpen := func() bool {
		return act != nil && act.snoozeFor.Get() == threadID
	}

	row := ui.Row().Key("act-row-"+spec.key+"-"+th.ID).
		Style(
			style.Width(style.Fill),
			style.Padding(0, theme.Space6, 0, theme.Space8),
			style.Align(style.Center),
			style.Gap(theme.Space6),
			style.Cursor(style.CursorPointer),
			style.NoShrink(true),
		).
		OnHover(func(in bool) { hovered.Set(in) })
	dragSidebarThread(row, DragSidebarThread{ThreadID: th.ID, GroupKey: spec.key}, dragging)
	attachSidebarReorderTarget(st, row, sidebarReorderTarget{threadID: th.ID, groupKey: spec.key, groupIDs: groupIDs})
	styleThreadLink(st, row, p, th.ID, isSelected)
	if !isSelected {
		row.Style(
			style.Background(func() style.Color {
				if snoozeOpen() || hovered.Get() {
					return p.Hover
				}
				return style.Transparent
			}),
		)
	}
	row.Style(style.Opacity(func() float32 {
		if dragging.Get() {
			return 0.45
		}
		return 1
	}))

	needsAttention := th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0)
	if needsAttention {
		row.Tooltip(st.AttentionTooltip(th))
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
				theme.Label(theme.BodyStrong, title, titleColor).Style(style.SingleLine(true))
				if pl := st.PendingLaunch(th.ID); pl != nil && !pl.Failed {
					stepLbl := st.ActivePendingStepLabel(th.ID)
					if stepLbl == "" {
						stepLbl = "Setting up…"
					}
					theme.Label(theme.Small, stepLbl, p.AccentInk).Style(style.SingleLine(true))
				} else if needsAttention {
					theme.Label(theme.Small, st.AttentionLabel(th), p.WarningInk).Style(style.SingleLine(true))
				} else if projName != "" || th.Branch != "" {
					sub := projName
					if th.Branch != "" {
						if sub != "" {
							sub += " · " + th.Branch
						} else {
							sub = th.Branch
						}
					}
					theme.Label(theme.Small, sub, p.TextMuted).Style(style.SingleLine(true))
				}
			})
		})

		// Right side: hover quick actions OR snooze/status/time mark
		ui.Show(func() bool {
			return hovered.Get() || snoozeOpen()
		}, func() {
			renderActivityRowQuickActions(st, act, th, spec.cat)
		}, func() {
			renderActivityRowMark(st, th, spec.cat, isSelected, now, ts)
		})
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
			tile = ui.Row().
				Style(
					style.Width(20),
					style.Height(20),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Radius(theme.ControlRadius),
					ui.GradientFill(ui.LinearGradient{
						From:  tileColor.Mix(style.Hex("#ffffff"), 0.12),
						To:    tileColor.Mix(style.Hex("#000000"), 0.16),
						Angle: 135,
						Oklab: true,
					}),
					style.NoShrink(true),
				).
				Children(func() {
					if svg := theme.GlitchedSVG("sparkles"); svg != nil {
						ui.Icon(svg).Style(style.FontSize(12), style.TextColor(p.AccentText))
					}
				})
		}
		if playing {
			applyTileGag(tile, fx)
		}
		// Subtle status badge on corner of tile
		switch {
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0):
			ui.Box().
				Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(p.Warning), style.BorderWidth(1.5), style.BorderColor(p.Chrome), style.Position(style.Absolute), style.Right(-2), style.Bottom(-2))
		case th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "":
			ui.Box().
				Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(activityTintWorking), style.BorderWidth(1.5), style.BorderColor(p.Chrome), style.Position(style.Absolute), style.Right(-2), style.Bottom(-2))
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
	p := ui.Untrack(theme.Current)
	dim := p.TextFaint
	if selected {
		dim = p.TextMuted
	}
	switch {
	case th.Status == protocol.ThreadStatusError:
		theme.Dot(p.Danger)
	case cat == actCatSnoozed:
		ui.Row().Style(style.Gap(3), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			if svg := theme.GlitchedSVG("clock"); svg != nil {
				ui.Icon(svg).Style(style.FontSize(10.5), style.TextColor(activityTintSnooze))
			}
			theme.Tabular(theme.Label(theme.Small, formatSnoozeRemaining(th.SnoozedUntil, now), dim)).Style(style.SingleLine(true))
		})
	case cat == actCatWorking:
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || (st != nil && len(st.PendingRequestsFor(th.ID)) > 0) {
			theme.Label(theme.SmallStrong, "Needs you", p.WarningInk).Style(style.SingleLine(true), style.Shrink(0))
		} else {
			theme.WorkingMeter(theme.IconRow)
		}
	case th.UnreadCount > 0:
		ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.BorderWidth(1.5), style.BorderColor(p.Accent), style.NoShrink(true))
	default:
		if rel := formatRelativeTime(now, ts); rel != "" {
			theme.Tabular(theme.Label(theme.Small, rel, dim)).Style(style.SingleLine(true), style.Shrink(0))
		}
	}
}

func renderActivityRowQuickActions(st *state.AppState, act *sidebarActivityState, th protocol.Thread, cat activityCategory) {
	p := ui.Untrack(theme.Current)
	threadID := th.ID

	ui.Row().Key("act-qa-"+threadID).Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).Children(func() {
		if cat == actCatSnoozed || cat == actCatSettled {
			backHover := ui.NewSignal(false)
			backBtn := ui.ButtonBase().Key("act-qa-undo-"+threadID).
				Style(
					style.Width(theme.SizeCompact.Height()),
					style.Height(theme.SizeCompact.Height()),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Radius(theme.ControlRadius),
					style.Cursor(style.CursorPointer),
					style.Background(func() style.Color {
						if backHover.Get() {
							return activityTintBack.Alpha(0.16)
						}
						return style.Transparent
					}),
					theme.HoverFade,
				).
				Tooltip("Back to inbox").
				Label("Back to inbox").
				OnHover(func(in bool) { backHover.Set(in) })
			backBtn.OnClick(func() {
				reopenThread(st, act, threadID, cat)
			})
			backBtn.Children(func() {
				if svg := theme.GlitchedSVG("undo"); svg != nil {
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(func() style.Color {
						if backHover.Get() {
							return activityTintBack
						}
						return p.TextMuted
					}))
				}
			})
		}

		if cat == actCatInbox || cat == actCatWorking {
			snoozeHover := ui.NewSignal(false)
			openSig := ui.NewSignal(act != nil && act.snoozeFor.Peek() == threadID)
			ui.Watch(func() bool {
				return act != nil && act.snoozeFor.Get() == threadID
			}, func(v, _ bool) {
				if openSig.Peek() != v {
					openSig.Set(v)
				}
			})
			ui.Watch(openSig.Get, func(v, prev bool) {
				if act == nil || v == prev {
					return
				}
				if v {
					act.snoozeFor.Set(threadID)
				} else if act.snoozeFor.Peek() == threadID {
					act.snoozeFor.Set("")
				}
			})

			snoozeBtn := ui.ButtonBase().Key("act-qa-snooze-"+threadID).
				Style(
					style.Width(theme.SizeCompact.Height()),
					style.Height(theme.SizeCompact.Height()),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Radius(theme.ControlRadius),
					style.Cursor(style.CursorPointer),
					style.Background(func() style.Color {
						if openSig.Get() || snoozeHover.Get() {
							return activityTintSnooze.Alpha(0.16)
						}
						return style.Transparent
					}),
					theme.HoverFade,
				).
				Tooltip("Snooze").
				Label("Snooze").
				OnHover(func(in bool) { snoozeHover.Set(in) })
			snoozeBtn.OnClick(func() {
				openSig.Update(func(v bool) bool { return !v })
			})
			snoozeBtn.Children(func() {
				if svg := theme.GlitchedSVG("clock"); svg != nil {
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(func() style.Color {
						if openSig.Get() || snoozeHover.Get() {
							return activityTintSnooze
						}
						return p.TextMuted
					}))
				}
			})
			renderSnoozePopover(st, act, snoozeBtn, openSig, threadID, cat)
		}

		if cat != actCatSettled {
			settleHover := ui.NewSignal(false)
			settleBtn := ui.ButtonBase().Key("act-qa-settle-"+threadID).
				Style(
					style.Width(theme.SizeCompact.Height()),
					style.Height(theme.SizeCompact.Height()),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Radius(theme.ControlRadius),
					style.Cursor(style.CursorPointer),
					style.Background(func() style.Color {
						if settleHover.Get() {
							return activityTintSettle.Alpha(0.16)
						}
						return style.Transparent
					}),
					theme.HoverFade,
				).
				Tooltip("Mark settled").
				Label("Mark settled").
				OnHover(func(in bool) { settleHover.Set(in) })
			settleBtn.OnClick(func() {
				settleThread(st, act, threadID, cat)
			})
			settleBtn.Children(func() {
				if svg := theme.GlitchedSVG("check-circle"); svg != nil {
					ui.Icon(svg).Style(style.FontSize(13), style.TextColor(func() style.Color {
						if settleHover.Get() {
							return activityTintSettle
						}
						return p.TextMuted
					}))
				}
			})
		}
	})
}

func renderSnoozePopover(st *state.AppState, act *sidebarActivityState, anchor ui.Element, openSig *ui.Signal[bool], threadID string, from activityCategory) {
	c := ui.Current()
	p := ui.Untrack(theme.Current)

	ui.PopoverBase(anchor, openSig, func(panel ui.Element) {
		panel.Key("act-snooze-pop-"+threadID).Style(
			style.Width(210),
			style.Padding(theme.Space6),
			style.Gap(2),
			theme.Enter(theme.EnterPop),
		)
		theme.PopoverSurface(panel, theme.Palette{})

		panel.Children(func() {
			theme.Label(theme.Caption, "Snooze until", p.TextMuted).Style(style.Padding(theme.Space4, theme.Space8))

			for _, opt := range snoozeOptions {
				o := opt
				item := theme.ListRow("snooze-opt-"+o.label, theme.ListRowSpec{Height: theme.RowHeightTwoLine - 4}).
					Label(o.emoji + " " + o.label)
				item.OnClick(func() {
					openSig.Set(false)
					snoozeThread(st, act, threadID, o, from, c.Now())
				})
				item.Children(func() {
					theme.Label(theme.Body, o.emoji, p.Text).Style(style.SingleLine(true), style.Shrink(0))
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						theme.Label(theme.BodyStrong, o.label, p.Text).Style(style.SingleLine(true))
						theme.Label(theme.Small, o.joke, p.TextMuted).Style(style.SingleLine(true))
					})
				})
			}
		})
	})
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
	attrs := []style.Attr{
		style.Width(width),
		style.Height(theme.SizeDefault.Height()),
		style.Radius(theme.ControlRadius),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Cursor(style.CursorPointer),
		style.NoShrink(true),
		theme.HoverFade,
	}
	fg := p.TextMuted
	if active {
		attrs = append(attrs, style.Background(p.Active))
		fg = p.Text
	} else {
		attrs = append(attrs,
			style.Background(style.Transparent),
			style.Hover(style.Background(p.Hover)),
			style.Pressed(style.Background(p.SurfacePressed)),
		)
	}
	btn := ui.ButtonBase().Key(key).Style(attrs...)
	return btn, fg
}

func renderSidebarFooter(st *state.AppState, showBottomNav, useUsageStrip func() bool) {
	ui.Row().Key("sb-footer").
		Style(style.Width(style.Fill), style.Height(40), style.Padding(6, 0, 6, 0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(4), style.NoShrink(true)).
		Children(func() {
			ui.Show(showBottomNav, func() {
				ui.Row().Key("sb-bottom-nav").
					Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).
					Children(func() {
						ui.Dynamic(func() {
							st.Track(state.DomainNav, state.DomainSidebar, state.DomainTheme)
							activeRoute := st.ActiveRoute()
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
										m.Item(pg.Label).Checked(navPageMatchesRoute(pg.Route, activeRoute.Kind)).OnClick(func() {
											st.Navigate(state.Route{Kind: pg.Route})
										})
									}
								}, ui.PopoverMenuButtonOptions{
									Placement: ui.Placement{Side: ui.SideTop, Align: style.Start},
								})
							}
						})
					})
			}, func() {
				ui.Dynamic(func() {
					st.Track(state.DomainTheme)
					p := theme.Current()
					st.Track(state.DomainSidebar, state.DomainConnection)
					if st.Sidebar.NavPosition == state.NavDock {
						renderConnectionBadge(st)
						ui.Spacer()
						theme.Button("sb-usage-page", theme.ButtonSpec{Icon: "chart.bar", Label: "Usage", Variant: theme.ButtonGhost, Size: theme.SizeCompact}).OnClick(func() { st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"}) })
						return
					}
					theme.Label(theme.Small, "Local Workspace", p.TextMuted).Style(style.Padding(0, theme.Space6), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				})
			})

			ui.Row().Style(style.Align(style.Center), style.Gap(2), style.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return !useUsageStrip() }, func() {
					renderSidebarUsageFooterRow(st)
				})
				ui.Dynamic(func() {
					st.Track(state.DomainNav, state.DomainSidebar, state.DomainTheme)
					activeRoute := st.ActiveRoute()
					renderSidebarFooterIconButton("sb-settings-btn", "gearshape", "Settings (⌘,)", activeRoute.IsSettings(), theme.SizeDefault.Height(), func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
					})
				})
			})
		})
}

// SettingsSidebar replaces AppSidebar on settings routes and provides live
// row-level search across every local Nova setting section.
func SettingsSidebar(st *state.AppState) ui.Element {
	catalog := SettingsCatalog()

	sb := theme.TideGlass(ui.Column().Key("settings-sidebar")).
		Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Padding(0, theme.Space8, theme.Space8, theme.Space8),
			style.Gap(theme.Space4), style.Overflow(style.Clip),
		)

	searchSig := ui.NewSignal(st.Sidebar.SettingsSearch)
	ui.Watch(func() string {
		st.Track(state.DomainSidebar)
		return st.Sidebar.SettingsSearch
	}, func(v, _ string) {
		if searchSig.Peek() != v {
			searchSig.Set(v)
		}
	})
	ui.Watch(searchSig.Get, func(v, prev string) {
		if v != prev && st.Sidebar.SettingsSearch != v {
			st.Sidebar.SettingsSearch = v
			st.Touch(state.DomainSidebar)
		}
	})

	sb.Children(func() {
		header := sidebarHeader("ssb-header")
		header.Style(style.MarginBottom(theme.Space4)).
			Children(func() {
				ui.Dynamic(func() {
					st.Track(state.DomainTheme)
					p := theme.Current()
					backHovered := ui.NewSignal(false)
					backBtn := theme.ButtonFrame("ssb-back", theme.ButtonGhost, theme.SizeDefault, false).
						Style(style.Padding(0, theme.Space6)).
						Tooltip("Back to Workspace").
						Label("Settings").
						OnHover(func(in bool) { backHovered.Set(in) })
					backBtn.OnClick(func() {
						if !st.Back() || st.ActiveRoute().IsSettings() {
							st.Navigate(state.Route{Kind: state.RouteNew})
						}
					})
					backBtn.Children(func() {
						ui.Dynamic(func() {
							backFg := p.TextMuted
							if backHovered.Get() {
								backFg = p.Text
							}
							theme.Icon("chevron.left", theme.IconControl, backFg)
						})
						theme.Label(theme.Title, "Settings", p.Text).Style(style.SingleLine(true))
					})
				})
			})

		// Crisp live row-level settings search input
		searchField := theme.Field(searchSig, theme.FieldSpec{}).
			Placeholder("Search settings…")
		searchField.Key("ssb-search").Style(style.Width(style.Fill), style.Height(34), style.Radius(theme.CardRadius), style.Background(func() style.Color { return theme.Current().Hover }))
		st.Sidebar.SettingsSearchHand = searchField.Element

		ui.ScrollView().Key("ssb-list").
			Style(style.Grow(1), style.Width(style.Fill), style.Gap(2)).
			Children(func() {
				ui.Dynamic(func() {
					st.Track(state.DomainSidebar, state.DomainNav, state.DomainTheme)
					p := theme.Current()
					activeSection := st.Sidebar.ActiveSettingsSection
					if activeSection == "" {
						activeSection = "general"
					}
					query := strings.ToLower(strings.TrimSpace(st.Sidebar.SettingsSearch))
					if query != "" {
						renderSettingsSearchResults(st, catalog, query)
						return
					}
					lastGroup := ""
					for _, sec := range catalog {
						if sec.Group != lastGroup {
							if lastGroup != "" {
								ui.Box().Style(style.Height(theme.Space6), style.NoShrink(true))
							}
							lastGroup = sec.Group
							theme.SectionLabel(theme.SectionLabelSpec{Title: sec.Group}).Style(style.Height(32), style.Padding(theme.Space4, theme.Space8, 0, theme.Space8))
						}
						secDef := sec
						isActive := activeSection == secDef.Slug
						btn := theme.ListRow("ssec-"+secDef.Slug, theme.ListRowSpec{Height: 33, Selected: isActive}).Label(secDef.Title)
						fg := p.TextSecondary
						if isActive {
							fg = p.Text
							btn.Style(style.Background(p.Text.Alpha(.095)), style.Radius(theme.CardRadius), style.BorderWidth(theme.HairlineWidth), style.BorderColor(p.Border))
						}
						btn.OnClick(func() {
							st.Sidebar.ActiveSettingsSection = secDef.Slug
							st.Touch(state.DomainSidebar)
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: secDef.Slug})
						})
						btn.Children(func() {
							ink, weight := fg, theme.Body
							if isActive {
								ink, weight = p.AccentInk, theme.BodyStrong
							}
							theme.Icon(secDef.Icon, theme.IconRow, ink)
							theme.Label(weight, secDef.Title, fg).Style(style.SingleLine(true), style.Grow(1), style.MinWidth(0))
							if isActive {
								theme.Icon("chevron.right", 10, p.TextMuted)
							}
						})
					}
				})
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
				st.Touch(state.DomainSidebar)
				st.Navigate(state.Route{
					Kind:    state.RouteSettings,
					Section: r.Section,
					SubPath: r.RowID,
				})
			})
			btn.Children(func() {
				ui.Column().Style(style.Gap(2)).Children(func() {
					theme.Label(theme.Body, r.Title, p.Text).Style(style.SingleLine(true))
					theme.Label(theme.Small, secTitle, p.TextMuted).Style(style.SingleLine(true))
				})
			})
		}
	}
	if matches == 0 {
		theme.Label(theme.Small, "No matching settings", p.TextMuted).Style(style.Padding(theme.Space12, theme.Space8))
	}
}

// The header and the sidebar use the same optimistic triage transactions,
// including the rollback on daemon failure.
func renderThreadActions(st *state.AppState, threadID string, wide func() bool) {
	action := func(key, icon, label string, tone theme.Tone) ui.Element {
		return theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).Label(label).Tooltip(label).Style(style.Padding(0, theme.Space6)).Children(func() {
			ui.DynamicOn(func() style.Color { return theme.Current().Tone(tone).Ink }, func(ink style.Color) { theme.Icon(icon, theme.IconControl, ink) })
			ui.Show(wide, func() {
				theme.Label(theme.Small, label, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
			})
		})
	}
	c := ui.Current()
	ui.DynamicOn(func() activityCategory {
		st.Track(state.DomainThreads)
		th, ok := st.FindThread(threadID)
		if !ok {
			return -1
		}
		return classifyActivityThread(st, *th, c.Now())
	}, func(cat activityCategory) {
		if cat < 0 {
			return
		}
		if cat == actCatSettled || cat == actCatSnoozed {
			theme.IconButton("tray", "Back to inbox", false).Key("chat-reopen-" + threadID).OnClick(func() { reopenThread(st, nil, threadID, cat) })
		}
		if cat != actCatSettled {
			action("chat-snooze-"+threadID, "clock", "Snooze", theme.ToneWarning).PopoverMenuButton(func(m *ui.Menu) {
				for _, opt := range snoozeOptions {
					m.Item(opt.label).OnClick(func() { snoozeThread(st, nil, threadID, opt, cat, c.Now()) })
				}
			})
			action("chat-settle-"+threadID, "checkmark", "Settle", theme.ToneSuccess).OnClick(func() { settleThread(st, nil, threadID, cat) })
		}
	})
}

// Open tabs stay in the library. A soft fill identifies the current thread,
// a faint outline the other open ones. The status column remains independent.
func styleThreadLink(st *state.AppState, row ui.Element, p theme.Palette, id string, selected bool) {
	theme.StyleListRow(row, p, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: selected})
	open := slices.ContainsFunc(st.Tabs, func(tab state.Tab) bool { return tab.Route.Kind == state.RouteThread && tab.Route.ID == id })
	if selected || open {
		row.Style(style.BorderWidth(theme.HairlineWidth), style.BorderColor(p.Border), style.Radius(theme.CardRadius))
	}
	if selected {
		row.Style(style.Background(p.Text.Alpha(.09)))
	}
}
