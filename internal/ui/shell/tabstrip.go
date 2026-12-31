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

// DesktopTabStrip renders Nova's 40px top window chrome bar with the 76px
// macOS traffic-light inset, sidebar-aligned right-justified Sidebar/Back/Forward
// controls, 28px 8px-radius tabs (active = Panel fill, inactive = Hover fill,
// pinned = 36px icon-only), "+", and subtle daemon status.
func DesktopTabStrip(st *state.AppState) ui.Element {
	c := ui.Current()
	pal := watchPalette(st)
	bar := c.TitleBar()
	heightFn := func() float32 { return max(bar.Get().Height, theme.TabStripHeight) }
	leftInsetFn := func() float32 { return max(bar.Get().Left+10, theme.TrafficLightInset) }
	rightPadFn := func() float32 { return max(bar.Get().Right+8, 8) }

	controlsWidthFn := func() float32 {
		_ = st.Track(state.DomainSidebar)
		leftInset := leftInsetFn()
		controlsWidth := float32(182)
		controlsRightPad := float32(12)
		if st.Sidebar.Open {
			sbWidth := st.Sidebar.Width
			if sbWidth <= 0 {
				sbWidth = theme.SidebarDefaultWidth
			}
			if sbWidth < theme.SidebarMinWidth {
				sbWidth = theme.SidebarMinWidth
			} else if sbWidth > theme.SidebarMaxWidth {
				sbWidth = theme.SidebarMaxWidth
			}
			controlsWidth = sbWidth
			controlsRightPad = 8
		}
		if minNeeded := leftInset + 28*3 + controlsRightPad; controlsWidth < minNeeded {
			controlsWidth = minNeeded
		}
		return controlsWidth
	}
	controlsPaddingFn := func() s.Edges {
		_ = st.Track(state.DomainSidebar)
		controlsRightPad := float32(12)
		if st.Sidebar.Open {
			controlsRightPad = 8
		}
		return s.Edges{Right: controlsRightPad, Left: leftInsetFn()}
	}

	strip := theme.SurfaceRow(theme.Roles.Chrome).Key("desktop-tab-strip").
		Style(
			s.Width(s.Fill),
			s.Height(heightFn),
			s.Padding(func() s.Edges { return s.Edges{Right: rightPadFn()} }),
			s.Align(s.Center),
			s.Background(func() s.Color { return pal.Get().Chrome }),
			s.ZIndex(1),
			s.NoShrink(true),
		).
		DragWindow()

	strip.Children(func() {
		// Left tab-controls slot aligned to sidebar width: traffic-light inset + right-aligned Sidebar / ← / →
		ui.Row().Key("tabstrip-controls").
			Style(
				s.Width(controlsWidthFn),
				s.Height(s.Fill),
				s.Padding(controlsPaddingFn),
				s.Align(s.Center),
				s.Justify(s.End),
				s.Gap(0),
				s.NoShrink(true),
			).
			Children(func() {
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

		// Tabs stand on the strip's bottom edge and reach into the panel below.
		// The first tab starts flush with the panel's left edge.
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
				s.Height(func() s.Length { return s.Px(heightFn() + tabPanelOverlap) }),
				s.AlignSelf(s.Start),
				s.Align(s.End),
				s.Gap(theme.Space4),
			)

		tabList.Children(func() {
			ui.For(tabsMemo, func(it tabRowItem) string { return it.id }, func(it tabRowItem) {
				renderWindowTab(st, it, heightFn, pal)
			})

			// "+" New Tab button directly after last tab
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				hasNewTab := func() bool { _ = st.Track(state.DomainNav); return st.HasNewThreadTab() }
				theme.IconButton("plus", "New Tab (⌘T)", false).
					Key("btn-new-tab").
					Disabled(hasNewTab).
					Style(
						s.Margin(func() s.Edges { return s.Edges{Bottom: tabInactiveLift(heightFn())} }),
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

		// Right side: global Needs you queue pill + quiet CLI update icon + daemon connection indicator
		ui.Row().Key("tabstrip-trailing").
			Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).
			Children(func() {
				NeedsYouPill(st)
				renderCLIUpdateIndicator(st)
				renderConnectionBadge(st)
			})
	})

	return strip
}

// Window tabs sit on the bottom edge of the strip. The active tab takes the
// panel fill and reaches tabPanelOverlap DIPs into the panel, over its top
// edge and highlight, so the two read as one surface.
const (
	tabPanelOverlap float32 = 2
	tabActiveTop    float32 = 8
	tabHeight       float32 = 28
)

// tabInactiveLift centers an inactive tab on the visible part of the active one.
func tabInactiveLift(stripHeight float32) float32 {
	return tabPanelOverlap + (stripHeight-tabActiveTop-tabHeight)/2
}

func renderWindowTab(st *state.AppState, it tabRowItem, heightFn func() float32, pal *ui.Signal[theme.Palette]) {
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
			theme.RowFade,
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				sh := heightFn()
				isAct := active.Get()
				isHov := hovered.Get()
				isOver := dragOver.Get()

				var attrs []s.Attr
				if it.pinned {
					attrs = append(attrs, s.Width(36), s.Justify(s.Center))
				} else {
					attrs = append(attrs, s.MinWidth(132), s.MaxWidth(240))
				}

				if isAct {
					attrs = append(attrs,
						s.Height(sh-tabActiveTop+tabPanelOverlap),
						s.Padding(0, padR, tabPanelOverlap, padL),
						s.Radius(theme.CardRadius, theme.CardRadius, 0, 0),
						s.Background(p.Panel),
						s.BorderWidth(theme.HairlineWidth, theme.HairlineWidth, 0, theme.HairlineWidth),
						s.BorderColor(p.PanelBorder),
					)
					if p.PanelHighlight.A > 0 {
						attrs = append(attrs, s.Shadow(s.BoxShadow{X: 0, Y: 1, Color: p.PanelHighlight, Inset: true}))
					}
				} else {
					attrs = append(attrs,
						s.Height(tabHeight),
						s.Padding(0, padR, 0, padL),
						s.Margin(0, 0, tabInactiveLift(sh), 0),
						s.Radius(theme.ControlRadius),
					)
					if isHov {
						attrs = append(attrs, s.Background(p.Hover))
					} else {
						attrs = append(attrs, s.Background(s.Transparent))
					}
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
			ink := fgFn()
			if active.Get() {
				ink = pal.Get().AccentInk
			}
			theme.Icon(it.icon, theme.IconControl, ink)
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
			theme.RowFade,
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
			text = "Hub · " + hubLabel
			tooltip = "Connected to remote hub " + hubLabel
			if st.ActiveHub.Address != "" {
				tooltip += " (" + st.ActiveHub.Address + ")"
			}
			tooltip += " — click to manage hubs"

		case remote && st.Connection == state.ConnReconnecting:
			tone = p.Tone(theme.ToneWarning)
			text = "Reconnecting · " + hubLabel
			tooltip = "Reconnecting to remote hub " + hubLabel + " — click to switch or manage hubs"
			spinning = true

		case remote:
			tone = p.Tone(theme.ToneDanger)
			text = "Hub Offline · " + hubLabel
			tooltip = "Remote hub " + hubLabel + " offline — click to switch back to Local or reconnect"

		case st.Connection == state.ConnConnected:
			tone = theme.ToneColors{Solid: p.Success, Ink: p.TextMuted}
			quiet = true
			text = "Local"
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
				s.NoShrink(true),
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
				theme.Lamp(tone.Solid)
			}
			theme.Label(theme.Readout, text, tone.Ink).Style(s.SingleLine(true))
		})
	})
}
