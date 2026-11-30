// Package shell implements Nova's top-level native macOS application shell:
// the 40px DesktopTabStrip, resizable LeftSidebar (AppSidebar / SettingsSidebar),
// inset MainPanel with sticky AppTopBar, Cmd+K CommandPalette, bottom-right
// Toasts, global keyboard shortcuts, and native macOS desktop hooks.
package shell

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
	"glitched-nova/internal/ui/wind"
)

type sidebarResizeKey struct{}

type sidebarResizeState struct {
	dragging bool
	rawWidth float32
}

type windLayerKey struct{}

// windLayerState holds the per-shell wind.Texture and pointer tracking in ui.Local.
// Strictly plain Go state (zero transient UI values).
type windLayerState struct {
	tex         *wind.Texture
	lastSeed    uint32
	lastWakeSeq uint64
	lastX       float32
	lastY       float32
	hasPos      bool
}

// RouteRenderer lets cmd/nova and Stage 3 UI packages plug concrete screens into
// shell.RootView while keeping clean built-in defaults for any unset route.
type RouteRenderer struct {
	RenderHome        func(c *ui.Context, st *state.AppState) ui.Element
	RenderThread      func(c *ui.Context, st *state.AppState, threadID string) ui.Element
	RenderThreads     func(c *ui.Context, st *state.AppState) ui.Element
	RenderIssues      func(c *ui.Context, st *state.AppState, route state.Route) ui.Element
	RenderPulls       func(c *ui.Context, st *state.AppState, route state.Route) ui.Element
	RenderAutomations func(c *ui.Context, st *state.AppState, route state.Route) ui.Element
	RenderDrive       func(c *ui.Context, st *state.AppState, route state.Route) ui.Element
	RenderMemory      func(c *ui.Context, st *state.AppState) ui.Element
	RenderCaptains    func(c *ui.Context, st *state.AppState) ui.Element
	RenderExplore     func(c *ui.Context, st *state.AppState) ui.Element
	RenderSettings    func(c *ui.Context, st *state.AppState, section string) ui.Element

	// RenderPane is used by the default RouteThread renderer (tile.Surface) when
	// RenderThread is nil.
	RenderPane tile.PaneRenderer
}

// RootView builds the complete Nova application window UI tree.
func RootView(c *ui.Context, st *state.AppState, routes RouteRenderer) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}

	// Determine effective dark mode (honoring OS/Tester when ThemeMode is "system").
	dark := c.Theme().Dark
	switch st.ThemeMode {
	case "dark":
		dark = true
	case "light":
		dark = false
	}
	st.DarkMode = dark
	p := theme.ApplyThemeWithOverrides(c, dark, st.ResolvedThemeOverrides())

	c.Root().Background(p.Chrome)

	// Prune expired toasts and handle window-wide shortcuts.
	st.PruneExpiredToasts(c.Now())
	HandleGlobalShortcuts(c, st)

	root := ui.Column(c.Key("nova-shell-root")).
		Fill().
		Background(p.Chrome)
	theme.NoteGPU(root)

	root.Children(func() {
		// 1. 40px Top Window Chrome Tab Strip
		DesktopTabStrip(c, st)

		// 2. Main Body Row: Resizable bg-chrome LeftSidebar + Floating Inset bg-panel MainPanel
		body := ui.Row(c.Key("nova-shell-body")).
			Grow(1).
			FillWidth().
			AlignItems(ui.Stretch)

		body.Children(func() {
			if st.Sidebar.Open {
				if st.Sidebar.Width <= 0 {
					st.Sidebar.Width = theme.SidebarDefaultWidth
				}
				if st.Sidebar.Width < theme.SidebarMinWidth {
					st.Sidebar.Width = theme.SidebarMinWidth
				} else if st.Sidebar.Width > theme.SidebarMaxWidth {
					st.Sidebar.Width = theme.SidebarMaxWidth
				}
				sbWidth := st.Sidebar.Width

				ui.Box(c.Key("nova-sidebar-slot")).
					Width(sbWidth).
					FillHeight().
					Shrink(0).
					Clip().
					Children(func() {
						LeftSidebar(c, st)
					})

				renderMainPanel(c, st, routes, true)

				// Crisp 5px Glitched resize edge straddling sidebar right boundary; lights up with accent on hover/drag.
				rail := ui.Box(c.Key("nova-sidebar-rail")).
					Absolute().
					Left(sbWidth - 2.5).
					Top(0).
					Bottom(0).
					Width(5).
					Cursor(ui.CursorResizeEW).
					Focusable().
					Role(ui.RoleSplitter).
					Label("Resize sidebar")

				rs := ui.Local(rail, sidebarResizeKey{}, func() sidebarResizeState { return sidebarResizeState{} })
				dx, _, held := rail.Dragged()
				if rail.DoubleClicked() {
					st.Sidebar.Width = theme.SidebarDefaultWidth
					rs.dragging = false
					rs.rawWidth = theme.SidebarDefaultWidth
					persistShellLayoutPrefs(st)
				} else if held {
					if !rs.dragging {
						rs.dragging = true
						rs.rawWidth = st.Sidebar.Width
					}
					if dx != 0 {
						rs.rawWidth += dx
						st.SetSidebarWidth(rs.rawWidth)
					}
				} else if rs.dragging {
					rs.dragging = false
					persistShellLayoutPrefs(st)
				}

				if held || rail.Hovered() || rail.Pressed() {
					rail.Background(p.Accent.Alpha(0.5))
				}
			} else {
				renderMainPanel(c, st, routes, false)
			}
		})

		// 3. Global Overlays
		CommandPalette(c, st)
		GlobalModal(c, st)
		ToastStack(c, st)
	})

	return root
}

func renderMainPanel(c *ui.Context, st *state.AppState, routes RouteRenderer, sidebarOpen bool) ui.Element {
	p := theme.Current(c)
	route := st.ActiveRoute()

	leftMargin := float32(8)
	if sidebarOpen {
		leftMargin = 0
	}

	// Floating inset MainPanel: bg-panel, 12px radius, 0 top margin under 40px tab strip,
	// 8px right & bottom (and 8px left when sidebar closed), 0.5px hairline + subtle shadow.
	panel := ui.Column(c.Key("nova-main-panel")).
		Grow(1).
		FillHeight().
		Margin(0, 8, 8, leftMargin).
		Radius(theme.PanelRadius).
		Background(p.Panel).
		Border(theme.HairlineWidth, p.CardHairline).
		Clip()
	if p.Dark {
		panel.Shadow(0, 0, 0, 1, p.CardShadow)
	} else {
		panel.Shadow(0, 1, 3, 0, p.CardShadow)
	}

	panel.Children(func() {
		// Optional global connection / status banner
		renderGlobalBanner(c, st)

		// Sticky 44px AppTopBar on non-thread routes (threads use per-tile 44px PaneTabStrip)
		if route.Kind != state.RouteThread {
			AppTopBar(c, st, route)
			theme.Divider(c)
		}

		// Active route outlet
		outlet := ui.Column(c.Key("nova-route-outlet-"+string(route.Kind))).
			Grow(1).
			FillWidth().
			Clip()

		isCanvasRoute := route.Kind == state.RouteNew || route.Kind == state.RouteThread
		bgMode := theme.BgEffectColor
		if isCanvasRoute {
			bgMode = st.ActiveBackgroundMode()
		}

		var windTex *wind.Texture
		if bgMode == theme.BgEffectWind {
			windTex = syncWindLayer(c, st, panel, outlet)
		}

		ptrX, ptrY := float32(-1), float32(-1)
		if bgMode == theme.BgEffectAurora || bgMode == theme.BgEffectDots || bgMode == theme.BgEffectStars {
			if px, py, ok := outlet.PointerPosition(); ok {
				ptrX, ptrY = px, py
			}
		}

		outlet.Children(func() {
			switch bgMode {
			case theme.BgEffectWind:
				if windTex != nil {
					tex := windTex
					isDark := p.Dark
					ui.Box(c.Key("nova-wind-bg")).
						Absolute().
						Fill().
						PassThrough().
						Draw(func(painter *ui.Painter, r ui.Rect) {
							tex.Draw(painter, r, isDark)
						})
				}
			case theme.BgEffectImage:
				theme.RenderBackgroundImage(c, st.Preferences.BackgroundImage, st.Preferences.EffectiveBackgroundImageOpacity(), p)
			case theme.BgEffectAurora, theme.BgEffectDots, theme.BgEffectStars:
				mode := bgMode
				pal := p
				reduceMotion := c.Preferences().ReduceMotion
				px, py := ptrX, ptrY
				ui.Box(c.Key("nova-canvas-bg-" + mode)).
					Absolute().
					Fill().
					PassThrough().
					Draw(func(painter *ui.Painter, r ui.Rect) {
						theme.DrawBackgroundEffect(painter, r, mode, pal, reduceMotion, px, py)
					})
			}
			renderRouteContent(c, st, route, routes)
		})
	})

	return panel
}

func syncWindLayer(c *ui.Context, st *state.AppState, host, workspace ui.Element) *wind.Texture {
	wl := ui.Local(host, windLayerKey{}, func() windLayerState {
		seed := st.WindSeed
		if seed == 0 {
			seed = 1
		}
		return windLayerState{
			tex:         wind.New(seed, nil),
			lastSeed:    st.WindSeed,
			lastWakeSeq: st.WindWakeSeq,
		}
	})
	if wl.tex == nil {
		seed := st.WindSeed
		if seed == 0 {
			seed = 1
		}
		wl.tex = wind.New(seed, nil)
		wl.lastSeed = st.WindSeed
		wl.lastWakeSeq = st.WindWakeSeq
	}

	if win := st.Window(); win != nil {
		svc := c.Services()
		wl.tex.SetLater(func(fn func()) {
			win.Update(func() {
				fn()
				svc.Invalidate()
			})
		})
	} else {
		wl.tex.SetLater(nil)
	}

	wl.tex.SetStill(c.Preferences().ReduceMotion)

	if st.WindSeed != wl.lastSeed {
		seed := st.WindSeed
		if seed == 0 {
			seed = 1
		}
		wl.tex.Reseed(seed)
		wl.lastSeed = st.WindSeed
	}
	if st.WindWakeSeq != wl.lastWakeSeq {
		wl.tex.Wake()
		wl.lastWakeSeq = st.WindWakeSeq
	}

	if px, py, ok := workspace.PointerPosition(); ok {
		if !wl.hasPos || px != wl.lastX || py != wl.lastY {
			wl.hasPos = true
			wl.lastX = px
			wl.lastY = py
			if wl.tex.Move(px, py) {
				c.AnimationFrame()
			}
		}
		if workspace.Clicked() {
			wl.tex.Tap(px, py)
			c.AnimationFrame()
		}
	} else if wl.hasPos {
		wl.hasPos = false
	}

	return wl.tex
}

func renderGlobalBanner(c *ui.Context, st *state.AppState) {
	p := theme.Current(c)
	var bg, fg ui.Color
	var icon, text string
	var spinning bool

	switch {
	case st.Connection == state.ConnDisconnected:
		bg, fg = p.DangerSoft, p.Danger
		icon = "exclamationmark.triangle"
		if st.IsRemoteHub() {
			text = "Remote VPS hub disconnected (" + st.ActiveHubLabel() + ")"
		} else {
			text = "Daemon disconnected"
		}
		if st.ConnectionError != "" {
			text += " — " + st.ConnectionError
		}
	case st.Connection == state.ConnReconnecting:
		bg, fg = p.WarningSoft, p.Warning
		spinning = true
		if st.IsRemoteHub() {
			text = "Reconnecting to remote VPS hub (" + st.ActiveHubLabel() + ")..."
		} else {
			text = "Reconnecting to local Nova daemon..."
		}
	case st.BannerMessage != "":
		icon = "info.circle"
		text = st.BannerMessage
		switch st.BannerKind {
		case state.ToastError:
			bg, fg = p.DangerSoft, p.Danger
			icon = "exclamationmark.triangle"
		case state.ToastWarning:
			bg, fg = p.WarningSoft, p.Warning
			icon = "exclamationmark.triangle"
		case state.ToastSuccess:
			bg, fg = p.SuccessSoft, p.Success
			icon = "checkmark"
		default:
			bg, fg = p.InfoSoft, p.Info
		}
	default:
		return
	}

	ui.Row(c.Key("nova-global-banner")).
		FillWidth().
		Padding(6, 12).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(bg).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				if spinning {
					theme.Spinner(c, 13, fg)
				} else if icon != "" {
					theme.Icon(c, icon, 13, fg)
				}
				ui.Text(c, text).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
			})
			if st.Connection != state.ConnConnected && st.IsRemoteHub() {
				ui.Button(c.Key("banner-manage-hubs"), "Manage hubs").
					Height(22).
					Padding(0, 8).
					FontSize(11).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					})
			} else if st.BannerMessage != "" && st.Connection == state.ConnConnected {
				theme.IconButton(c.Key("dismiss-banner"), "xmark", "Dismiss", false).
					OnClick(func() {
						st.BannerMessage = ""
					})
			}
		})
	theme.Divider(c)
}

// AppTopBar renders Nova's sticky 44px page header bar with leading context,
// route title, and trailing quick actions.
func AppTopBar(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	p := theme.Current(c)
	title := route.DefaultTitle()
	if tab := st.ActiveTab(); tab != nil && tab.Title != "" {
		title = tab.Title
	}

	return ui.Row(c.Key("nova-app-topbar")).
		FillWidth().
		Height(theme.HeaderHeight).
		Padding(0, 12).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Background(p.Panel).
		Shrink(0).
		Children(func() {
			// Leading: route icon + medium 13px title + optional subtitle badge
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Icon(c, route.IconName(), 14, p.TextMuted)
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
				if route.Kind == state.RouteSettings && route.SubPath != "" {
					theme.Badge(c, "#"+route.SubPath, p.AccentInk, p.AccentSoft)
				}
			})

			// Trailing: quick search pill
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				searchBtn := ui.ButtonBase(c.Key("topbar-cmdk")).
					Height(28).
					Padding(0, 8).
					Radius(theme.ControlRadius).
					Background(p.Surface).
					Border(theme.HairlineWidth, p.Border).
					AlignItems(ui.Center).
					Gap(8).
					Label("Command Palette")
				if searchBtn.Hovered() {
					searchBtn.Background(p.CardHover)
				}
				searchBtn.OnClick(func() {
					st.ToggleCommandPalette(state.CmdModeSearch)
				})
				searchBtn.Children(func() {
					theme.Icon(c, "magnifyingglass", 12, p.TextMuted)
					ui.Text(c, "Jump to...").FontSize(12).FontWeight(450).TextColor(p.TextMuted).SingleLine()
					theme.Keycap(c, "⌘K")
				})
			})
		})
}

func renderRouteContent(c *ui.Context, st *state.AppState, route state.Route, routes RouteRenderer) ui.Element {
	switch route.Kind {
	case state.RouteNew:
		if routes.RenderHome != nil {
			return routes.RenderHome(c, st)
		}
		return defaultRoutePlaceholder(c, st, "square.and.pencil", "Start a new thread", "Ask an agent to code, review, debug, or automate in a local repository.")

	case state.RouteThread:
		if routes.RenderThread != nil {
			return routes.RenderThread(c, st, route.ID)
		}
		return tile.Surface(c, st, route.ID, routes.RenderPane)

	case state.RouteThreads:
		if routes.RenderThreads != nil {
			return routes.RenderThreads(c, st)
		}
		return defaultRoutePlaceholder(c, st, "tray.full", "Threads", "Browse, filter, and organize local agent conversations.")

	case state.RouteIssues, state.RouteIssueDetail:
		if routes.RenderIssues != nil {
			return routes.RenderIssues(c, st, route)
		}
		return defaultRoutePlaceholder(c, st, "circle.inset.filled", "Issues", "Track local issues in List or Kanban board views.")

	case state.RoutePulls, state.RoutePullDetail:
		if routes.RenderPulls != nil {
			return routes.RenderPulls(c, st, route)
		}
		return defaultRoutePlaceholder(c, st, "arrow.triangle.pull", "Pull requests", "Review local and GitHub pull requests with inline diffs and checks.")

	case state.RouteAutomations, state.RouteAutomationDetail:
		if routes.RenderAutomations != nil {
			return routes.RenderAutomations(c, st, route)
		}
		return defaultRoutePlaceholder(c, st, "bolt", "Automations", "Schedule recurring cron workflows and manual agent runs.")

	case state.RouteDrive:
		if routes.RenderDrive != nil {
			return routes.RenderDrive(c, st, route)
		}
		return defaultRoutePlaceholder(c, st, "externaldrive", "Nova Drive", "Inspect and edit local versioned workspace, project, and user volumes.")

	case state.RouteMemory:
		if routes.RenderMemory != nil {
			return routes.RenderMemory(c, st)
		}
		return defaultRoutePlaceholder(c, st, "brain", "Memory", "Review, edit, or forget structured agent memory topics.")

	case state.RouteCaptains:
		if routes.RenderCaptains != nil {
			return routes.RenderCaptains(c, st)
		}
		return defaultRoutePlaceholder(c, st, "sparkles", "Captains & Crew", "Manage persistent agent personas and their crew threads.")

	case state.RouteExplore:
		if routes.RenderExplore != nil {
			return routes.RenderExplore(c, st)
		}
		return defaultRoutePlaceholder(c, st, "compass", "Explore", "Install local skills, MCP servers, and color themes.")

	case state.RouteSettings:
		section := route.Section
		if section == "" {
			section = st.Sidebar.ActiveSettingsSection
		}
		if section == "" {
			section = "general"
		}
		if routes.RenderSettings != nil {
			return routes.RenderSettings(c, st, section)
		}
		return defaultRoutePlaceholder(c, st, "gearshape", state.SettingsSectionTitle(section), "Configure local Nova preferences for "+state.SettingsSectionTitle(section)+".")

	default:
		return defaultRoutePlaceholder(c, st, "app", route.DefaultTitle(), "Select a route from the sidebar or press ⌘K.")
	}
}

func defaultRoutePlaceholder(c *ui.Context, st *state.AppState, icon, title, subtitle string) ui.Element {
	return theme.EmptyState(c, icon, title, subtitle, func() {
		ui.PrimaryButton(c.Key("placeholder-new-thread"), "New Thread").
			OnClick(func() {
				st.Navigate(state.Route{Kind: state.RouteNew})
			})
	})
}
