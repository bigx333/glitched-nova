package shell

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// DragWindowTab is the typed drag payload for reordering tabs in DesktopTabStrip.
type DragWindowTab struct {
	TabID string
}

type tabRowItem struct {
	id         string
	title      string
	icon       string
	routeKind  state.RouteKind
	pinned     bool
	badgeCount int
}

// The system reports the full title bar, including both outer margins.
func shellHeaderHeight(bar ui.TitleBar) float32 {
	return max(theme.TabStripHeight, bar.Height-2*theme.Space8)
}

// DesktopTabStrip keeps the window controls clear of the floating tabs.
func DesktopTabStrip(st *state.AppState) ui.Element {
	c := ui.Current()
	pal := watchPalette(st)
	bar := c.TitleBar()
	strip := theme.TideGlass(ui.Row().Key("desktop-tab-strip")).
		Style(s.Width(s.Fill), s.Height(func() float32 { return shellHeaderHeight(bar.Get()) }),
			s.Padding(func() s.Edges {
				st.Track(state.DomainSidebar)
				b := bar.Get()
				left := float32(theme.Space6)
				if !st.Sidebar.Open {
					left = max(left, b.Left)
				}
				return s.Edges{Left: left, Right: b.Right}
			}),
			s.Align(s.Center), s.ZIndex(1), s.NoShrink(true)).
		DragWindow()

	strip.Children(func() {
		ui.Row().Key("tabstrip-controls").Style(s.Align(s.Center), s.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				theme.IconButton("sidebar.left", "Toggle Sidebar (⌘B)", false).
					Key("btn-sidebar-toggle").
					OnClick(func() {
						st.ToggleSidebar()
					})

				canBack := func() bool { _ = st.Track(state.DomainNav); return st.CanBack() }
				theme.IconButton("chevron.left", "Back (⌘[)", false).
					Key("btn-hist-back").
					Disabled(func() bool { return !canBack() }).
					Style(s.Opacity(func() float32 {
						if !canBack() {
							return 0.35
						}
						return 1
					})).
					OnClick(func() { st.Back() })

				canForward := func() bool { _ = st.Track(state.DomainNav); return st.CanForward() }
				theme.IconButton("chevron.right", "Forward (⌘])", false).
					Key("btn-hist-fwd").
					Disabled(func() bool { return !canForward() }).
					Style(s.Opacity(func() float32 {
						if !canForward() {
							return 0.35
						}
						return 1
					})).
					OnClick(func() { st.Forward() })
			})
		})

		tabsMemo := ui.NewMemoFunc(func() []tabRowItem {
			_ = st.Track(state.DomainNav)
			out := make([]tabRowItem, len(st.Tabs))
			for i, tab := range st.Tabs {
				iconName := tab.Icon
				if iconName == "" {
					iconName = tab.Route.IconName()
				}
				title := tab.Title
				if title == "" {
					title = tab.Route.DefaultTitle()
				}
				out[i] = tabRowItem{
					id:         tab.ID,
					title:      title,
					icon:       iconName,
					routeKind:  tab.Route.Kind,
					pinned:     tab.Pinned,
					badgeCount: tab.BadgeCount,
				}
			}
			return out
		}, func(a, b []tabRowItem) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i] != b[i] {
					return false
				}
			}
			return true
		})

		tabList := ui.ScrollView().Key("tabstrip-tabs").
			Style(
				s.Direction(s.Horizontal),
				s.Overflow(s.ScrollX),
				s.Grow(1),
				s.Height(s.Fill), s.Padding(0, theme.Space8),
				s.AlignSelf(s.Start),
				s.Align(s.Center),
				s.Gap(theme.Space4),
			)

		tabList.Children(func() {
			ui.For(tabsMemo, func(it tabRowItem) string { return it.id }, func(it tabRowItem) {
				renderWindowTab(st, it, pal)
			})

			// "+" New Tab button directly after last tab
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				hasNewTab := func() bool { _ = st.Track(state.DomainNav); return st.HasNewThreadTab() }
				theme.IconButton("plus", "New Tab (⌘T)", false).
					Key("btn-new-tab").
					Disabled(hasNewTab).
					Style(

						s.Opacity(func() float32 {
							if hasNewTab() {
								return 0.35
							}
							return 1
						}),
					).
					OnClick(func() {
						st.NewTab(state.Route{Kind: state.RouteNew})
					})
			})
		})

		ui.Show(func() bool {
			st.Track(state.DomainNav)
			return st.ActiveRoute().Kind == state.RouteNew || st.ActiveRoute().IsSettings()
		}, func() {
			theme.IconButton("magnifyingglass", "Search (⌘K)", false).Key("topbar-cmdk").OnClick(func() { st.ToggleCommandPalette(state.CmdModeSearch) })
		})
		// Right side: global Needs you queue pill + quiet CLI update icon + daemon connection indicator
		ui.Row().Key("tabstrip-trailing").
			Style(s.Align(s.Center), s.Gap(6), s.Padding(0, theme.Space8), s.NoShrink(true)).
			Children(func() {
				NeedsYouPill(st)
				renderCLIUpdateIndicator(st)
				ui.Show(func() bool {
					st.Track(state.DomainNav, state.DomainSidebar)
					return !st.Sidebar.Open || st.Sidebar.NavPosition != state.NavDock || st.ActiveRoute().IsSettings()
				}, func() { renderConnectionBadge(st) })
				renderInspectorToggle(st)
			})
	})

	return strip
}

func renderWindowTab(st *state.AppState, it tabRowItem, pal *ui.Signal[theme.Palette]) {
	active := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainNav)
		return it.id == st.ActiveTabID
	})
	hovered := ui.NewSignal(false)
	dragging := ui.NewSignal(false)
	dragOver := ui.NewSignal(false)

	padL, padR := float32(10), theme.Space4
	if it.pinned {
		padL, padR = 5, 5
	}

	el := ui.Row().Key("wtab-"+it.id).
		Style(
			s.Align(s.Center),
			s.Gap(theme.Space6),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
			theme.HoverFade,
			s.Dynamic(func() s.Attr {
				p := pal.Get()

				isAct := active.Get()
				isHov := hovered.Get()
				isOver := dragOver.Get()

				var attrs []s.Attr
				if it.pinned {
					attrs = append(attrs, s.Width(36), s.Justify(s.Center))
				} else {
					attrs = append(attrs, s.MinWidth(120), s.MaxWidth(224))
				}

				attrs = append(attrs, s.Height(theme.RowHeight), s.Padding(0, padR, 0, padL), s.Radius(theme.RowRadius))
				switch {
				case isAct:
					attrs = append(attrs, s.Background(p.Text.Alpha(.115)))
				case isHov:
					attrs = append(attrs, s.Background(p.Hover))
				default:
					attrs = append(attrs, s.Background(s.Transparent))
				}
				if dragging.Get() {
					attrs = append(attrs, s.Opacity(0.42))
				}
				if isOver {
					attrs = append(attrs, s.Background(p.AccentSoft), s.BorderColor(p.Accent))
					if !isAct {
						attrs = append(attrs, s.BorderWidth(theme.HairlineWidth))
					}
				}
				return s.Of(attrs...)
			}),
		).
		OnHover(func(in bool) { hovered.Set(in) }).
		Drag(DragWindowTab{TabID: it.id}).
		OnDragging(func(d bool) { dragging.Set(d) }).
		OnDragOver(func(_ DragWindowTab, over bool) { dragOver.Set(over) }).
		OnDrop(func(dt DragWindowTab, _ ui.Point) { st.MoveTab(dt.TabID, it.id) }).
		OnClick(func() { st.SelectTab(it.id) })

	el.PopoverMenu(func(m *ui.Menu) {
		var curTab *state.Tab
		for i := range st.Tabs {
			if st.Tabs[i].ID == it.id {
				curTab = &st.Tabs[i]
				break
			}
		}
		pinned := it.pinned
		route := state.Route{Kind: it.routeKind}
		if curTab != nil {
			pinned = curTab.Pinned
			route = curTab.Route
		}
		pinLabel := "Pin Tab"
		if pinned {
			pinLabel = "Unpin Tab"
		}
		m.Item(pinLabel).OnClick(func() {
			st.TogglePinTab(it.id)
		})
		m.Item("Duplicate Tab").Disabled(route.Kind == state.RouteNew).OnClick(func() {
			st.NewTab(route)
		})
		m.Separator()
		m.Item("Close Tab").Shortcut(ui.Cmd, ui.KeyW).OnClick(func() {
			st.CloseTab(it.id)
		})
		m.Item("Close Other Tabs").Disabled(len(st.Tabs) <= 1).OnClick(func() {
			st.CloseOtherTabs(it.id)
		})
		m.Item("Reopen Closed Tab").Shortcut(ui.Cmd|ui.Shift, ui.KeyT).Disabled(len(st.ClosedTabs) == 0).OnClick(func() {
			st.ReopenClosedTab()
		})
	})

	fgFn := func() s.Color {
		p := pal.Get()
		switch {
		case active.Get():
			return p.Text
		case hovered.Get():
			return p.TextSecondary
		default:
			return p.TextMuted
		}
	}

	el.Children(func() {
		ui.Dynamic(func() {
			_ = st.Track(state.DomainTheme)
			if it.pinned || it.routeKind != state.RouteThread {
				theme.Icon(it.icon, theme.IconControl, fgFn())
			}
		})

		if it.pinned {
			return
		}

		theme.SmallStrong.Apply(ui.Text(it.title)).Style(
			s.TextColor(fgFn),
			s.SingleLine(true),
			s.Grow(1),
		)

		if it.badgeCount > 0 {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				theme.CountChip(it.badgeCount)
			})
		}

		closeHovered := ui.NewSignal(false)
		closeBtn := theme.ButtonFrame("wtab-close-"+it.id, theme.ButtonGhost, theme.SizeCompact, false).
			Label("Close " + it.title)
		closeBtn.Style(
			s.Width(20),
			s.Height(20),
			s.Padding(0),
			s.Opacity(func() float32 {
				if active.Get() || hovered.Get() || closeBtn.Focused() {
					return 1
				}
				return 0
			}),
		).
			OnHover(func(in bool) { closeHovered.Set(in) }).
			OnClick(func() {
				st.CloseTab(it.id)
			})
		closeFgFn := func() s.Color {
			p := pal.Get()
			if closeHovered.Get() {
				return p.Text
			}
			return p.TextMuted
		}
		closeBtn.Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				theme.Icon("xmark", 10, closeFgFn())
			})
		})
	})
}

func renderConnectionBadge(st *state.AppState) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainConnection, state.DomainData, state.DomainTheme)
		p := theme.Current()

		var (
			tone     theme.ToneColors
			quiet    bool // the healthy local state: no fill until hovered
			text     string
			tooltip  string
			spinning bool
		)

		remote := st.IsRemoteHub()
		hubLabel := st.ActiveHubLabel()

		switch {
		case st.HubSwitching:
			tone = p.Tone(theme.ToneAccent)
			text = "Switching…"
			tooltip = "Switching active Nova hub"
			spinning = true

		case remote && st.Connection == state.ConnConnected:
			tone = p.Tone(theme.ToneAccent)
			text = "VPS · " + hubLabel
			tooltip = "Connected to remote VPS hub " + hubLabel
			if st.ActiveHub.Address != "" {
				tooltip += " (" + st.ActiveHub.Address + ")"
			}
			tooltip += " — click to manage hubs"

		case remote && st.Connection == state.ConnReconnecting:
			tone = p.Tone(theme.ToneWarning)
			text = "Reconnecting · " + hubLabel
			tooltip = "Reconnecting to remote VPS hub " + hubLabel + " — click to switch or manage hubs"
			spinning = true

		case remote:
			tone = p.Tone(theme.ToneDanger)
			text = "VPS Offline · " + hubLabel
			tooltip = "Remote VPS hub offline — click to switch back to Local or reconnect"

		case st.Connection == state.ConnConnected:
			tone = theme.ToneColors{Solid: p.Success, Ink: p.TextMuted}
			quiet = true
			text = "Local"
			if st.Sidebar.NavPosition == state.NavDock && st.Sidebar.Open && !st.ActiveRoute().IsSettings() {
				text = "Local hub"
			}
			tooltip = "Connected to local novad daemon — click to manage hubs"

		case st.Connection == state.ConnReconnecting:
			tone = p.Tone(theme.ToneWarning)
			text = "Reconnecting"
			tooltip = "Reconnecting to local novad daemon — click to manage hubs"
			spinning = true

		default:
			tone = p.Tone(theme.ToneDanger)
			text = "Offline"
			tooltip = "Local daemon offline — click to manage hubs"
		}

		hoverBg := tone.Solid.Alpha(0.2)
		if quiet {
			hoverBg = p.Hover
		}

		badge := ui.ButtonBase().Key("conn-badge").
			Style(
				s.Height(theme.SizeCompact.Height()),
				s.Padding(0, theme.Space8),
				s.Align(s.Center),
				s.Gap(theme.Space6),
				s.Radius(theme.PillRadius),
				s.Background(tone.Soft),
				s.Hover(s.Background(hoverBg)),
				s.Cursor(s.CursorPointer),
				s.Shrink(1), s.MinWidth(0),
				theme.HoverFade,
			).
			Tooltip(tooltip).
			Label(text)

		badge.OnClick(func() {
			st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
		})
		badge.Children(func() {
			if spinning {
				theme.Spinner(11, tone.Solid)
			} else {
				theme.Dot(tone.Solid)
			}
			theme.Label(theme.SmallStrong, text, tone.Ink).Style(s.SingleLine(true))
		})
	})
}

// Restore the user's pane layout when leaving focus mode. In a custom
// split, focus the existing Overview instead of replacing another pane.
func renderInspectorToggle(st *state.AppState) {
	ui.Dynamic(func() {
		st.Track(state.DomainNav, state.DomainSidebar, state.DomainTiles)
		route := st.ActiveRoute()
		switch route.Kind {
		case state.RouteNew:
			if !st.Sidebar.HomeInspectorAvailable {
				return
			}
			theme.IconButton("sidebar.right", "Issues, tasks and pull requests", !st.Sidebar.HomeInspectorHidden).Key("toggle-home-inspector").OnClick(func() {
				st.Sidebar.HomeInspectorHidden = !st.Sidebar.HomeInspectorHidden
				st.Touch(state.DomainSidebar)
			})
		case state.RouteThread:
			layout := st.LayoutForThread(route.ID)
			if layout.Root == nil {
				return
			}
			var chat, overview string
			var visit func(*state.TileNode)
			visit = func(n *state.TileNode) {
				if n == nil {
					return
				}
				if n.IsSplit {
					visit(n.First)
					visit(n.Second)
					return
				}
				if t := n.ActiveTab(); t != nil {
					if t.Kind == state.PaneChat {
						chat = n.ID
					}
					if t.Kind == state.PaneOverview {
						overview = n.ID
					}
				}
			}
			visit(layout.Root)
			if chat == "" && overview != "" {
				return
			}
			shown := overview != "" && (layout.ExpandedPaneID == "" || layout.ExpandedPaneID == overview)
			theme.IconButton("sidebar.right", "Issues, tasks and pull requests", shown).Key("toggle-thread-inspector").OnClick(func() {
				if shown && chat != "" {
					st.ToggleExpandPane(route.ID, chat)
				} else {
					st.OpenPaneTab(route.ID, "", state.PaneTab{Kind: state.PaneOverview})
				}
			})
		}
	})
}
