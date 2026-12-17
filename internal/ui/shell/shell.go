// Package shell implements Nova's top-level native macOS application shell:
// the DesktopTabStrip, resizable LeftSidebar (AppSidebar / SettingsSidebar),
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

// windLayerState holds the per-panel wind.Texture state.
type windLayerState struct {
	tex         *wind.Texture
	lastSeed    uint32
	lastWakeSeq uint64
}

// RouteRenderer lets cmd/nova and Stage 3 UI packages plug concrete screens into
// shell.RootView while keeping clean built-in defaults for any unset route.
type RouteRenderer struct {
	RenderHome        func(st *state.AppState) ui.Element
	RenderThread      func(st *state.AppState, threadID string) ui.Element
	RenderThreads     func(st *state.AppState) ui.Element
	RenderIssues      func(st *state.AppState, route state.Route) ui.Element
	RenderPulls       func(st *state.AppState, route state.Route) ui.Element
	RenderAutomations func(st *state.AppState, route state.Route) ui.Element
	RenderDrive       func(st *state.AppState, route state.Route) ui.Element
	RenderMemory      func(st *state.AppState) ui.Element
	RenderExplore     func(st *state.AppState) ui.Element
	RenderSettings    func(st *state.AppState, section string) ui.Element

	// RenderPane is used by the default RouteThread renderer (tile.Surface) when
	// RenderThread is nil.
	RenderPane tile.PaneRenderer

	// RenderFloating, when set, renders what floats over the window's
	// content, at its root: above the sidebar and panels, under the
	// palette, dialogs, menus and toasts.
	RenderFloating func(st *state.AppState)
}

// watchPalette returns a signal holding the active theme.Palette, kept in
// sync with st's Theme domain and OS light/dark theme without calling
// ui.Current() inside reactive style bindings.
func watchPalette(st *state.AppState) *ui.Signal[theme.Palette] {
	c := ui.Current()
	pal := ui.NewSignal(ui.Untrack(theme.Current))
	type palKey struct {
		themeGen uint64
		dark     bool
	}
	ui.Watch(func() palKey {
		var gen uint64
		if st != nil {
			gen = st.Track(state.DomainTheme)
		}
		dark := false
		if c != nil && c.Theme() != nil {
			dark = c.Theme().Dark
		}
		return palKey{themeGen: gen, dark: dark}
	}, func(_, _ palKey) {
		pal.Set(theme.Current())
	})
	return pal
}

// RootView builds the complete Nova application window UI tree.
func RootView(st *state.AppState, routes RouteRenderer) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}

	ui.Watch(func() bool {
		st.Track(state.DomainData, state.DomainTheme)
		return st.Preferences.ReduceMotion
	}, func(reduced, _ bool) {
		if reduced {
			c.SetMotion(ui.MotionReduced)
		} else {
			c.SetMotion(ui.MotionSystem)
		}
	})
	st.ThreadActions = func(threadID string, wide func() bool) { renderThreadActions(st, threadID, wide) }
	pal := ui.NewSignal(ui.Untrack(theme.Current))
	type themeConfig struct {
		mode      string
		overrides theme.Overrides
		dark      bool
	}
	applyTheme := func(cfg themeConfig) {
		var p theme.Palette
		switch cfg.mode {
		case "dark":
			st.DarkMode = true
			p = theme.ApplyThemeWithOverrides(true, cfg.overrides)
		case "light":
			st.DarkMode = false
			p = theme.ApplyThemeWithOverrides(false, cfg.overrides)
		default:
			p = theme.ApplySystemTheme(cfg.overrides)
			st.DarkMode = p.Dark
		}
		pal.Set(p)
		if st.VisualRuntime != nil {
			st.VisualRuntime.SyncTheme(p)
		}
	}
	ui.Watch(func() themeConfig {
		st.Track(state.DomainTheme)
		mode := st.ThemeMode
		if mode == "" {
			mode = "system"
		}
		return themeConfig{
			mode:      mode,
			overrides: st.ResolvedThemeOverrides(),
			dark:      c.Theme().Dark,
		}
	}, func(cfg, prev themeConfig) {
		if prev == (themeConfig{}) {
			applyTheme(cfg)
			return
		}
		c.Post(func() {
			applyTheme(cfg)
		})
	})

	c.Root().Style(s.Background(func() s.Color { return pal.Get().Chrome }))

	root := ui.Column().Key("nova-shell-root").
		Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Chrome }))
	theme.NoteGPU(root)

	sidebarOpen := ui.NewMemo(func() bool {
		st.Track(state.DomainSidebar)
		return st.Sidebar.Open
	})
	sidebarWidth := ui.NewMemo(func() float32 {
		st.Track(state.DomainSidebar)
		w := st.Sidebar.Width
		if w <= 0 {
			w = theme.SidebarDefaultWidth
		}
		if w < theme.SidebarMinWidth {
			w = theme.SidebarMinWidth
		} else if w > theme.SidebarMaxWidth {
			w = theme.SidebarMaxWidth
		}
		return w
	})

	root.Children(func() {
		HandleGlobalShortcuts(st)
		theme.TideBackdrop()

		// The sidebar and the workspace share one outer inset. Keep the
		// workspace mounted when the sidebar opens, closes, or resizes.
		body := ui.Row().Key("nova-shell-body").
			Style(s.Grow(1), s.Width(s.Fill), s.Align(s.Stretch), s.Padding(theme.Space8, theme.Space8, theme.Space8, 0))

		body.Children(func() {
			ui.Show(sidebarOpen.Get, func() {
				ui.Box().Key("nova-sidebar-slot").
					Style(
						s.Width(func() s.Length { return s.Px(sidebarWidth.Get()) }),
						s.Height(s.Fill), s.Padding(0, theme.Space8),
						s.NoShrink(true),
						s.Overflow(s.Clip),
					).
					Children(func() {
						LeftSidebar(st)
					})
			})

			ui.Column().Key("nova-workspace").Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill), s.Gap(theme.Space8), s.MarginLeft(func() float32 {
				if sidebarOpen.Get() {
					return 0
				}
				return theme.Space8
			})).Children(func() {
				DesktopTabStrip(st)
				renderMainPanel(st, routes)
			})

			ui.Show(sidebarOpen.Get, func() {
				dragging := ui.NewSignal(false)
				hovered := ui.NewSignal(false)
				var startX, startWidth float32

				rail := ui.Box().Key("nova-sidebar-rail").
					Style(
						s.Position(s.Absolute),
						s.Left(func() s.Length { return s.Px(sidebarWidth.Get() - theme.Space8) }),
						s.Top(theme.Space8),
						s.Bottom(theme.Space8),
						s.Width(theme.Space8),
						s.Cursor(s.CursorResizeEW),
					)
				ui.Effect(func() {
					_ = dragging.Get()
					_ = hovered.Get()
					_ = pal.Get()
					rail.Repaint()
				})
				rail.Draw(func(pt *ui.Painter, r ui.Rect) {
					if !dragging.Peek() && !hovered.Peek() {
						return
					}
					pt.Fill(ui.Rect{
						X: r.X + r.W/2 - 1.5,
						Y: r.Y,
						W: 3,
						H: r.H,
					}, pal.Peek().Accent, 1.5)
				})
				rail.
					Focusable().
					Role(ui.RoleSplitter).
					Label("Resize sidebar").
					OnHover(func(in bool) { hovered.Set(in) }).
					OnPointer(func(ev ui.PointerEvent) {
						switch ev.Kind {
						case ui.PointerPress:
							if ev.Clicks == 2 {
								dragging.Set(false)
								st.SetSidebarWidth(theme.SidebarDefaultWidth)
								persistShellLayoutPrefs(st)
								return
							}
							dragging.Set(true)
							startX = ev.Window.X
							startWidth = sidebarWidth.Peek()
						case ui.PointerMove:
							if dragging.Peek() {
								st.SetSidebarWidth(startWidth + (ev.Window.X - startX))
							}
						case ui.PointerRelease, ui.PointerCancel:
							if dragging.Peek() {
								dragging.Set(false)
								persistShellLayoutPrefs(st)
							}
						}
					})
			})
		})

		if routes.RenderFloating != nil {
			routes.RenderFloating(st)
		}

		// 3. Global Overlays
		CommandPalette(st)
		NewCaptainDialog(st)
		AddProjectDialog(st)
		GlobalModal(st)
		ToastStack(st)
	})

	return root
}

type routeMountKey struct {
	tabID   string
	kind    state.RouteKind
	id      string
	section string
	subPath string
}

func renderMainPanel(st *state.AppState, routes RouteRenderer) ui.Element {
	c := ui.Current()

	// Keep the reading surface opaque above the tinted shell.
	panel := theme.PanelSurface(ui.Column().Key("nova-main-panel"), theme.Palette{}).
		Style(
			s.Grow(1),
			s.MinHeight(0), s.Width(s.Fill),
			s.Overflow(s.Clip),
			s.When(func() bool {
				st.Track(state.DomainNav, state.DomainTheme, state.DomainData)
				return (st.ActiveRoute().Kind == state.RouteNew || st.ActiveRoute().Kind == state.RouteThread) && st.ActiveBackgroundMode() == theme.BgEffectTide
			}, s.Background(s.Transparent), s.BorderWidth(0), s.Shadow([]s.BoxShadow{})),
		)

	bgKind := ui.NewMemo(func() string {
		st.Track(state.DomainNav, state.DomainTheme, state.DomainData)
		r := st.ActiveRoute()
		if r.Kind != state.RouteNew && r.Kind != state.RouteThread {
			return theme.BgEffectColor
		}
		return st.ActiveBackgroundMode()
	})

	ptrPos := ui.NewSignal(ui.Point{X: -1, Y: -1})
	wl := &windLayerState{}
	var windBox ui.Element
	var hasWindBox bool
	ui.OnCleanup(func() {
		if wl.tex != nil {
			wl.tex.SetLater(nil)
		}
	})

	panel.Children(func() {
		// Optional global connection / status banner
		ui.Dynamic(func() {
			st.Track(state.DomainConnection, state.DomainData, state.DomainTheme)
			renderGlobalBanner(st)
		})

		// Slim page header on non-thread routes (threads use per-tile PaneTabStrip).
		// No divider: a page toolbar directly below reads as one block with it.
		ui.Show(func() bool {
			st.Track(state.DomainNav)
			kind := st.ActiveRoute().Kind
			return kind != state.RouteThread && kind != state.RouteNew && kind != state.RouteSettings
		}, func() {
			ui.Dynamic(func() {
				st.Track(state.DomainNav, state.DomainThreads, state.DomainTheme)
				AppTopBar(st, st.ActiveRoute())
			})
		})

		// Active route outlet
		outlet := ui.Column().Key("nova-route-outlet").
			Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).
			OnPointerMove(func(x, y float32) {
				ptrPos.Set(ui.Point{X: x, Y: y})
				if bgKind.Peek() == theme.BgEffectWind && wl.tex != nil {
					if wl.tex.Move(x, y) && hasWindBox {
						windBox.Repaint()
					}
				}
			}).
			OnPointer(func(ev ui.PointerEvent) {
				if ev.Kind == ui.PointerRelease && ev.Button == 0 && bgKind.Peek() == theme.BgEffectWind && wl.tex != nil {
					wl.tex.Tap(ev.X, ev.Y)
					if hasWindBox {
						windBox.Repaint()
					}
				}
			})

		outlet.Children(func() {
			ui.Dynamic(func() {
				st.Track(state.DomainTheme, state.DomainData)
				p := theme.Current()
				mode := bgKind.Get()
				hasWindBox = false
				switch mode {
				case theme.BgEffectWind:
					tex := syncWindLayer(c, st, wl, func() (ui.Element, bool) { return windBox, hasWindBox })
					if tex != nil {
						isDark := p.Dark
						windBox = ui.Box().Key("nova-wind-bg").
							Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).
							PassThrough(true).
							Draw(func(painter *ui.Painter, r ui.Rect) {
								tex.Draw(painter, r, isDark)
							})
						hasWindBox = true
						// Composer keystrokes wake the wind through their own
						// signal, without rebuilding this layer.
						ui.Watch(st.TrackWindWake, func(seq, _ uint64) {
							if seq == wl.lastWakeSeq {
								return
							}
							wl.lastWakeSeq = seq
							tex.Wake()
							if hasWindBox {
								windBox.Repaint()
							}
						})
					}
				case theme.BgEffectImage:
					theme.RenderBackgroundImage(st.Preferences.BackgroundImage, st.Preferences.EffectiveBackgroundImageOpacity(), p)
				case theme.BgEffectAurora, theme.BgEffectDots, theme.BgEffectStars:
					reduceMotion := c.Preferences().ReduceMotion
					bgBox := ui.Box().Key("nova-canvas-bg-"+mode).
						Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).
						PassThrough(true).
						Draw(func(painter *ui.Painter, r ui.Rect) {
							ptr := ptrPos.Peek()
							theme.DrawBackgroundEffect(painter, r, mode, p, reduceMotion, ptr.X, ptr.Y)
						})
					ui.Effect(func() {
						_ = ptrPos.Get()
						bgBox.Repaint()
					})
				}
			})

			ui.DynamicOn(func() routeMountKey {
				st.Track(state.DomainNav)
				r := st.ActiveRoute()
				tabID := ""
				if tab := st.ActiveTab(); tab != nil {
					tabID = tab.ID
				}
				k := routeMountKey{tabID: tabID, kind: r.Kind, id: r.ID}
				switch r.Kind {
				case state.RouteIssues, state.RouteIssueDetail, state.RoutePulls, state.RoutePullDetail,
					state.RouteAutomations, state.RouteAutomationDetail, state.RouteDrive, state.RouteSettings:
					k.section = r.Section
					k.subPath = r.SubPath
				}
				return k
			}, func(_ routeMountKey) {
				renderRouteContent(st, st.ActiveRoute(), routes)
			})
		})
	})

	return panel
}

func syncWindLayer(c *ui.Context, st *state.AppState, wl *windLayerState, getBox func() (ui.Element, bool)) *wind.Texture {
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
		wl.tex.SetLater(func(fn func()) {
			win.Update(func() {
				fn()
				if box, ok := getBox(); ok {
					box.Repaint()
				}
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
	return wl.tex
}

func renderGlobalBanner(st *state.AppState) {
	p := ui.Untrack(theme.Current)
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

	ui.Row().Key("nova-global-banner").
		Style(s.Width(s.Fill), s.Padding(theme.Space6, theme.Space12), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8), s.Background(tone.Soft), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Grow(1)).Children(func() {
				if spinning {
					theme.Spinner(13, tone.Solid)
				} else if icon != "" {
					theme.Icon(icon, 13, tone.Solid)
				}
				theme.Label(theme.SmallStrong, text, tone.Ink).Style(s.SingleLine(true))
			})
			if st.Connection != state.ConnConnected && st.IsRemoteHub() {
				theme.Button("banner-manage-hubs", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Manage hubs"}).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					})
			} else if st.BannerMessage != "" && st.Connection == state.ConnConnected {
				theme.IconButton("xmark", "Dismiss", false).
					Key("dismiss-banner").
					OnClick(func() {
						st.BannerMessage = ""
						st.Touch(state.DomainConnection)
					})
			}
		})
}

// AppTopBar renders Nova's sticky 44px page header bar with leading context,
// route title, and trailing quick actions.
func AppTopBar(st *state.AppState, route state.Route) ui.Element {
	p := ui.Untrack(theme.Current)
	title := route.DefaultTitle()
	if tab := st.ActiveTab(); tab != nil && tab.Title != "" {
		title = tab.Title
	}

	return ui.Row().Key("nova-app-topbar").
		Style(s.Width(s.Fill), s.Height(appTopBarHeight), s.Padding(0, theme.Space12, 0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
				theme.Icon(route.IconName(), theme.IconControl, p.TextMuted)
				theme.Label(theme.BodyStrong, title, p.Text).Style(s.SingleLine(true))
				if route.Kind == state.RouteSettings && route.SubPath != "" {
					theme.TonalChip(theme.ToneAccent, "#"+route.SubPath)
				}
			})

			searchBtn := theme.FieldFrame(ui.ButtonBase().Key("topbar-cmdk"), p, theme.SizeCompact).
				Style(
					s.Padding(0, theme.Space4, 0, theme.Space8),
					s.Align(s.Center),
					s.Gap(theme.Space6),
					s.Cursor(s.CursorPointer),
				).
				Label("Command Palette")
			searchBtn.OnClick(func() {
				st.ToggleCommandPalette(state.CmdModeSearch)
			})
			searchBtn.Children(func() {
				theme.Icon("magnifyingglass", 12, p.TextMuted)
				theme.Label(theme.Small, "Jump to...", p.TextMuted).Style(s.SingleLine(true), s.Margin(0, theme.Space12, 0, 0))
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
