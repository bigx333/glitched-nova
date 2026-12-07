// Package shell implements Nova's top-level native macOS application shell:
// the 40px DesktopTabStrip, resizable LeftSidebar (AppSidebar / SettingsSidebar),
// inset MainPanel with sticky AppTopBar, Cmd+K CommandPalette, bottom-right
// Toasts, global keyboard shortcuts, and native macOS desktop hooks.
package shell

import (
	s "github.com/egoist/mygo/style"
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
	RenderExplore     func(c *ui.Context, st *state.AppState) ui.Element
	RenderSettings    func(c *ui.Context, st *state.AppState, section string) ui.Element

	// RenderPane is used by the default RouteThread renderer (tile.Surface) when
	// RenderThread is nil.
	RenderPane tile.PaneRenderer
}

// RootView builds the complete Nova application window UI tree.
func RootView(st *state.AppState, routes RouteRenderer) ui.Element {
	c := ui.Current()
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
	p := theme.ApplyThemeWithOverrides(dark, st.ResolvedThemeOverrides())

	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	c.Root().Style(s.Background(p.Chrome))

	// Prune expired toasts and handle window-wide shortcuts.
	st.PruneExpiredToasts(c.Now())
	HandleGlobalShortcuts(st)

	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("nova-shell-root").
		Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Chrome))
	theme.NoteGPU(root)

	root.Children(func() {
		// 1. 40px Top Window Chrome Tab Strip
		DesktopTabStrip(st)

		// 2. Main Body Row: Resizable bg-chrome LeftSidebar + Floating Inset bg-panel MainPanel
		body := ui.Row().Key("nova-shell-body").
			Style(s.Grow(1), s.Width(s.Fill), s.Align(s.Stretch))

		body.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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

				// TODO(mygo 1.0): .Width(sbWidth) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Key("nova-sidebar-slot").
					Style(s.Width(sbWidth), s.Height(s.Fill), s.NoShrink(true), s.Overflow(s.Clip)).
					Children(func() {
						LeftSidebar(st)
					})

				renderMainPanel(st, routes, true)

				// Crisp 5px Glitched resize edge straddling sidebar right boundary; lights up with accent on hover/drag.
				// TODO(mygo 1.0): .Left(sbWidth - 2.5) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Left(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				rail := ui.Box().Key("nova-sidebar-rail").
					Style(s.Position(s.Absolute), s.Left(sbWidth-2.5), s.Top(0), s.Bottom(0), s.Width(5), s.Cursor(s.CursorResizeEW)).
					Focusable().
					Role(ui.RoleSplitter).
					Label("Resize sidebar")

				// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
				rs := ui.Local(rail, sidebarResizeKey{}, func() sidebarResizeState { return sidebarResizeState{} })
				// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
				dx, _, held := rail.Dragged()
				// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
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

				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
				if held || rail.Hovered() || rail.Pressed() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					rail.Background(p.Accent.Alpha(0.5))
				}
			} else {
				renderMainPanel(st, routes, false)
			}
		})

		// 3. Global Overlays
		CommandPalette(st)
		NewCaptainDialog(st)
		AddProjectDialog(st)
		GlobalModal(st)
		ToastStack(st)
	})

	return root
}

func renderMainPanel(st *state.AppState, routes RouteRenderer, sidebarOpen bool) ui.Element {
	c := ui.Current()
	p := theme.Current()
	route := st.ActiveRoute()

	leftMargin := theme.Space8
	if sidebarOpen {
		leftMargin = 0
	}

	// The content panel sits one step above the chrome, inset 8 from the
	// window edges and flush under the tab strip, whose active tab joins it.
	panel := theme.PanelSurface(ui.Column().Key("nova-main-panel"), p).
		Grow(1).
		FillHeight().
		Margin(0, theme.Space8, theme.Space8, leftMargin).
		Clip()

	panel.Children(func() {
		// Optional global connection / status banner
		renderGlobalBanner(st)

		// Slim page header on non-thread routes (threads use per-tile PaneTabStrip).
		// No divider: a page toolbar directly below reads as one block with it.
		if route.Kind != state.RouteThread {
			AppTopBar(st, route)
		}

		// Active route outlet
		outlet := ui.Column().Key("nova-route-outlet-"+string(route.Kind)).
			Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip))

		isCanvasRoute := route.Kind == state.RouteNew || route.Kind == state.RouteThread
		bgMode := theme.BgEffectColor
		if isCanvasRoute {
			bgMode = st.ActiveBackgroundMode()
		}

		var windTex *wind.Texture
		if bgMode == theme.BgEffectWind {
			windTex = syncWindLayer(st, panel, outlet)
		}

		ptrX, ptrY := float32(-1), float32(-1)
		if bgMode == theme.BgEffectAurora || bgMode == theme.BgEffectDots || bgMode == theme.BgEffectStars {
			// TODO(mygo 1.0): PointerPosition is gone: .OnPointerMove(func(x, y float32) { … }), or X and Y of .OnPointer's ui.PointerEvent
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
					ui.Box().Key("nova-wind-bg").
						Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).
						PassThrough(true).
						Draw(func(painter *ui.Painter, r ui.Rect) {
							tex.Draw(painter, r, isDark)
						})
				}
			case theme.BgEffectImage:
				theme.RenderBackgroundImage(st.Preferences.BackgroundImage, st.Preferences.EffectiveBackgroundImageOpacity(), p)
			case theme.BgEffectAurora, theme.BgEffectDots, theme.BgEffectStars:
				mode := bgMode
				pal := p
				reduceMotion := c.Preferences().ReduceMotion
				px, py := ptrX, ptrY
				ui.Box().Key("nova-canvas-bg-"+mode).
					Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).
					PassThrough(true).
					Draw(func(painter *ui.Painter, r ui.Rect) {
						theme.DrawBackgroundEffect(painter, r, mode, pal, reduceMotion, px, py)
					})
			}
			renderRouteContent(st, route, routes)
		})
	})

	return panel
}

func syncWindLayer(st *state.AppState, host, workspace ui.Element) *wind.Texture {
	c := ui.Current()
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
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
		// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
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
				// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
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

func renderGlobalBanner(st *state.AppState) {
	c := ui.Current()
	p := theme.Current()
	var tone theme.ToneColors
	var icon, text string
	var spinning bool

	switch {
	case st.Connection == state.ConnDisconnected:
		tone = p.Tone(theme.ToneDanger)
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
		tone = p.Tone(theme.ToneWarning)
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
			tone = p.Tone(theme.ToneDanger)
			icon = "exclamationmark.triangle"
		case state.ToastWarning:
			tone = p.Tone(theme.ToneWarning)
			icon = "exclamationmark.triangle"
		case state.ToastSuccess:
			tone = p.Tone(theme.ToneSuccess)
			icon = "checkmark"
		default:
			tone = p.Tone(theme.ToneInfo)
		}
	default:
		return
	}

	// TODO(mygo 1.0): .Background(tone.Soft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("nova-global-banner").
		Style(s.Width(s.Fill), s.Padding(theme.Space6, theme.Space12), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8), s.Background(tone.Soft), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Grow(1)).Children(func() {
				if spinning {
					theme.Spinner(13, tone.Solid)
				} else if icon != "" {
					theme.Icon(icon, 13, tone.Solid)
				}
				theme.Label(theme.SmallStrong, text, tone.Ink).SingleLine()
			})
			if st.Connection != state.ConnConnected && st.IsRemoteHub() {
				theme.Button("banner-manage-hubs", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Manage hubs"}).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					})
			} else if st.BannerMessage != "" && st.Connection == state.ConnConnected {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.IconButton(c.Key("dismiss-banner"), "xmark", "Dismiss", false).
					OnClick(func() {
						st.BannerMessage = ""
					})
			}
		})
}

// AppTopBar renders Nova's sticky 44px page header bar with leading context,
// route title, and trailing quick actions.
func AppTopBar(st *state.AppState, route state.Route) ui.Element {
	p := theme.Current()
	title := route.DefaultTitle()
	if tab := st.ActiveTab(); tab != nil && tab.Title != "" {
		title = tab.Title
	}

	return ui.Row().Key("nova-app-topbar").
		Style(s.Width(s.Fill), s.Height(appTopBarHeight), s.Padding(0, theme.Space12, 0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
				theme.Icon(route.IconName(), theme.IconControl, p.TextMuted)
				theme.Label(theme.BodyStrong, title, p.Text).SingleLine()
				if route.Kind == state.RouteSettings && route.SubPath != "" {
					theme.TonalChip(theme.ToneAccent, "#"+route.SubPath)
				}
			})

			searchBtn := theme.FieldFrame(ui.ButtonBase().Key("topbar-cmdk"), p, theme.SizeCompact, false).
				Padding(0, theme.Space4, 0, theme.Space8).
				AlignItems(s.Center).
				Gap(theme.Space6).
				Cursor(s.CursorPointer).
				Label("Command Palette")
			searchBtn.OnClick(func() {
				st.ToggleCommandPalette(state.CmdModeSearch)
			})
			searchBtn.Children(func() {
				theme.Icon("magnifyingglass", 12, p.TextMuted)
				theme.Label(theme.Small, "Jump to...", p.TextMuted).SingleLine().Margin(0, theme.Space12, 0, 0)
				theme.Keycap("⌘K")
			})
		})
}

// appTopBarHeight is the slim page header: title and "Jump to" on one quiet
// row inside the panel, so the page toolbar under it reads as the same block.
const appTopBarHeight float32 = 40

func renderRouteContent(st *state.AppState, route state.Route, routes RouteRenderer) ui.Element {
	switch route.Kind {
	case state.RouteNew:
		if routes.RenderHome != nil {
			return routes.RenderHome(st)
		}
		return defaultRoutePlaceholder(st, "square.and.pencil", "Start a new thread", "Ask an agent to code, review, debug, or automate in a local repository.")

	case state.RouteThread:
		if routes.RenderThread != nil {
			return routes.RenderThread(st, route.ID)
		}
		return tile.Surface(st, route.ID, routes.RenderPane)

	case state.RouteThreads:
		if routes.RenderThreads != nil {
			return routes.RenderThreads(st)
		}
		return defaultRoutePlaceholder(st, "tray.full", "Threads", "Browse, filter, and organize local agent conversations.")

	case state.RouteIssues, state.RouteIssueDetail:
		if routes.RenderIssues != nil {
			return routes.RenderIssues(st, route)
		}
		return defaultRoutePlaceholder(st, "circle.inset.filled", "Issues", "Track local issues in List or Kanban board views.")

	case state.RoutePulls, state.RoutePullDetail:
		if routes.RenderPulls != nil {
			return routes.RenderPulls(st, route)
		}
		return defaultRoutePlaceholder(st, "arrow.triangle.pull", "Pull requests", "Review local and GitHub pull requests with inline diffs and checks.")

	case state.RouteAutomations, state.RouteAutomationDetail:
		if routes.RenderAutomations != nil {
			return routes.RenderAutomations(st, route)
		}
		return defaultRoutePlaceholder(st, "bolt", "Automations", "Schedule recurring cron workflows and manual agent runs.")

	case state.RouteDrive:
		if routes.RenderDrive != nil {
			return routes.RenderDrive(st, route)
		}
		return defaultRoutePlaceholder(st, "externaldrive", "Nova Drive", "Inspect and edit local versioned workspace, project, and user volumes.")

	case state.RouteMemory:
		if routes.RenderMemory != nil {
			return routes.RenderMemory(st)
		}
		return defaultRoutePlaceholder(st, "brain", "Memory", "Review, edit, or forget structured agent memory topics.")

	case state.RouteExplore:
		if routes.RenderExplore != nil {
			return routes.RenderExplore(st)
		}
		return defaultRoutePlaceholder(st, "externaldrive", "Drive · Skills", "Manage local skills and MCP servers in Drive.")

	case state.RouteSettings:
		section := route.Section
		if section == "" {
			section = st.Sidebar.ActiveSettingsSection
		}
		if section == "" {
			section = "general"
		}
		if routes.RenderSettings != nil {
			return routes.RenderSettings(st, section)
		}
		return defaultRoutePlaceholder(st, "gearshape", state.SettingsSectionTitle(section), "Configure local Nova preferences for "+state.SettingsSectionTitle(section)+".")

	default:
		return defaultRoutePlaceholder(st, "app", route.DefaultTitle(), "Select a route from the sidebar or press ⌘K.")
	}
}

func defaultRoutePlaceholder(st *state.AppState, icon, title, subtitle string) ui.Element {
	return theme.EmptyState(icon, title, subtitle, func() {
		theme.Button("placeholder-new-thread", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "New Thread"}).
			OnClick(func() {
				st.Navigate(state.Route{Kind: state.RouteNew})
			})
	})
}
