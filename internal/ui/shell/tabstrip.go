package shell

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// DragWindowTab is the typed drag payload for reordering tabs in DesktopTabStrip.
type DragWindowTab struct {
	TabID string
}

// DesktopTabStrip renders Nova 0.10.0's 40px top window chrome bar with the 76px
// macOS traffic-light inset, sidebar-aligned right-justified Sidebar/Back/Forward
// controls, 28px 8px-radius tabs (active = Popover/Card fill + subtle shadow,
// inactive = Panel fill, pinned = 36px icon-only), "+", and subtle daemon status.
func DesktopTabStrip(c *ui.Context, st *state.AppState) ui.Element {
	p := theme.Current(c)
	bar := c.TitleBar()
	height := max(bar.Height, theme.TabStripHeight)
	leftInset := max(bar.Left+10, theme.TrafficLightInset)
	rightPad := max(bar.Right+8, 8)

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

	strip := ui.Row(c.Key("desktop-tab-strip")).
		FillWidth().
		Height(height).
		Padding(0, rightPad, 0, 0).
		AlignItems(ui.Center).
		Background(p.Chrome).
		DragWindow().
		Shrink(0)

	strip.Children(func() {
		// Left tab-controls slot aligned to sidebar width: traffic-light inset + right-aligned Sidebar / ← / →
		ui.Row(c.Key("tabstrip-controls")).
			Width(controlsWidth).
			FillHeight().
			Padding(0, controlsRightPad, 0, leftInset).
			AlignItems(ui.Center).
			Justify(ui.End).
			Gap(0).
			Shrink(0).
			Children(func() {
				theme.IconButton(c.Key("btn-sidebar-toggle"), "sidebar.left", "Toggle Sidebar (⌘B)", false).
					OnClick(func() {
						st.ToggleSidebar()
					})

				backBtn := theme.IconButton(c.Key("btn-hist-back"), "chevron.left", "Back (⌘[)", false)
				if !st.CanBack() {
					backBtn.Disabled(true).Opacity(0.35)
				} else {
					backBtn.OnClick(func() { st.Back() })
				}

				fwdBtn := theme.IconButton(c.Key("btn-hist-fwd"), "chevron.right", "Forward (⌘])", false)
				if !st.CanForward() {
					fwdBtn.Disabled(true).Opacity(0.35)
				} else {
					fwdBtn.OnClick(func() { st.Forward() })
				}
			})

		// Tab list container (pinned tabs on left, normal tabs following, 6px gap)
		tabList := ui.ScrollHorizontal(c.Key("tabstrip-tabs")).
			Grow(1).
			FillHeight().
			AlignItems(ui.Center).
			Gap(6)

		tabList.Children(func() {
			for i := range st.Tabs {
				tab := st.Tabs[i]
				renderWindowTab(c, st, tab)
			}

			// "+" New Tab button directly after last tab
			newTabBtn := theme.IconButton(c.Key("btn-new-tab"), "plus", "New Tab (⌘T)", false)
			if st.HasNewThreadTab() {
				newTabBtn.Disabled(true).Opacity(0.35)
			} else {
				newTabBtn.OnClick(func() {
					st.NewTab(state.Route{Kind: state.RouteNew})
				})
			}
		})

		// Right side: global Needs you queue pill + quiet CLI update icon + daemon connection indicator
		ui.Row(c.Key("tabstrip-trailing")).
			AlignItems(ui.Center).
			Gap(6).
			Shrink(0).
			Children(func() {
				NeedsYouPill(c, st)
				renderCLIUpdateIndicator(c, st)
				renderConnectionBadge(c, st)
			})
	})

	return strip
}

func renderWindowTab(c *ui.Context, st *state.AppState, tab state.Tab) {
	p := theme.Current(c)
	active := tab.ID == st.ActiveTabID

	el := ui.Row(c.Key("wtab-"+tab.ID)).
		Height(28).
		AlignItems(ui.Center).
		Gap(6).
		Radius(theme.CardRadius).
		Cursor(ui.CursorPointer).
		Shrink(0).
		Drag(DragWindowTab{TabID: tab.ID})

	if tab.Pinned {
		el.Width(36).Padding(0, 5).Justify(ui.Center)
	} else {
		el.MinWidth(120).MaxWidth(224).Padding(0, 4, 0, 10)
	}

	hovered := el.Hovered()
	if el.Dragging() {
		el.Opacity(0.42)
	}
	if _, over := ui.DragOver[DragWindowTab](el); over {
		el.Border(1, p.Accent).Background(p.AccentSoft)
	} else {
		switch {
		case active:
			el.Background(p.Surface).Border(1, p.Border)
			if p.Dark {
				el.Shadow(0, 0, 0, 1, p.CardShadow)
			} else {
				el.Shadow(0, 0.5, 1.5, 0, p.CardShadow)
			}
		case hovered:
			el.Background(p.SurfaceHover).Transition(theme.HoverFade)
		default:
			el.Background(ui.Transparent).Transition(theme.HoverFade)
		}
	}

	if dt, ok := ui.Drop[DragWindowTab](el); ok {
		fromID := dt.TabID
		toID := tab.ID
		st.MoveTab(fromID, toID)
	}

	el.OnClick(func() {
		st.SelectTab(tab.ID)
	})

	el.PopoverMenu(func(m *ui.Menu) {
		pinLabel := "Pin Tab"
		if tab.Pinned {
			pinLabel = "Unpin Tab"
		}
		if m.Item(pinLabel).Chosen() {
			st.TogglePinTab(tab.ID)
		}
		if m.Item("Duplicate Tab").Disabled(tab.Route.Kind == state.RouteNew).Chosen() {
			st.NewTab(tab.Route)
		}
		m.Separator()
		if m.Item("Close Tab").Shortcut(ui.Cmd, ui.KeyW).Chosen() {
			st.CloseTab(tab.ID)
		}
		if m.Item("Close Other Tabs").Disabled(len(st.Tabs) <= 1).Chosen() {
			st.CloseOtherTabs(tab.ID)
		}
		if m.Item("Reopen Closed Tab").Shortcut(ui.Cmd|ui.Shift, ui.KeyT).Disabled(len(st.ClosedTabs) == 0).Chosen() {
			st.ReopenClosedTab()
		}
	})

	el.Children(func() {
		iconColor := p.TabInactiveText
		textColor := p.TabInactiveText
		if active {
			iconColor = p.Text
			textColor = p.Text
		} else if hovered {
			iconColor = p.TabHoverText
			textColor = p.TabHoverText
		}
		iconName := tab.Icon
		if iconName == "" {
			iconName = tab.Route.IconName()
		}
		theme.Icon(c, iconName, 13.5, iconColor)

		if !tab.Pinned {
			title := tab.Title
			if title == "" {
				title = tab.Route.DefaultTitle()
			}
			ui.Text(c, title).
				FontSize(13).
				FontWeight(500).
				TextColor(textColor).
				SingleLine().
				Grow(1)

			if tab.BadgeCount > 0 {
				theme.Badge(c, fmt.Sprintf("%d", tab.BadgeCount), p.AccentInk, p.AccentSoft)
			}

			closeBtn := ui.ButtonBase(c.Key("wtab-close-"+tab.ID)).
				Size(20, 20).
				Center().
				Radius(theme.ControlRadius).
				Label("Close " + title)
			closeIconColor := p.IconMuted
			if closeBtn.Hovered() {
				closeBtn.Background(p.SurfaceHover)
				closeIconColor = p.Text
			} else if !active && !hovered {
				closeBtn.Opacity(0.55)
			}
			closeBtn.OnClick(func() {
				st.CloseTab(tab.ID)
			})
			closeBtn.Children(func() {
				theme.Icon(c, "xmark", 10.5, closeIconColor)
			})
		}
	})
}

func renderConnectionBadge(c *ui.Context, st *state.AppState) {
	p := theme.Current(c)

	var (
		bg          ui.Color
		hoverBg     ui.Color
		borderColor ui.Color
		dotColor    ui.Color
		textColor   ui.Color
		text        string
		tooltip     string
		spinning    bool
	)

	remote := st.IsRemoteHub()
	hubLabel := st.ActiveHubLabel()

	switch {
	case st.HubSwitching:
		bg = p.AccentSoft
		hoverBg = p.AccentSoft
		borderColor = p.Accent.Alpha(0.28)
		dotColor = p.Accent
		textColor = p.AccentInk
		text = "Switching…"
		tooltip = "Switching active Nova hub"
		spinning = true

	case remote && st.Connection == state.ConnConnected:
		bg = p.AccentSoft
		hoverBg = p.Accent.Alpha(0.18)
		borderColor = p.Accent.Alpha(0.28)
		dotColor = p.Success
		textColor = p.AccentInk
		text = "VPS · " + hubLabel
		tooltip = "Connected to remote VPS hub " + hubLabel
		if st.ActiveHub.Address != "" {
			tooltip += " (" + st.ActiveHub.Address + ")"
		}
		tooltip += " — click to manage hubs"

	case remote && st.Connection == state.ConnReconnecting:
		bg = p.WarningSoft
		hoverBg = p.WarningSoft
		borderColor = p.Warning.Alpha(0.25)
		dotColor = p.Warning
		textColor = p.Warning
		text = "Reconnecting · " + hubLabel
		tooltip = "Reconnecting to remote VPS hub " + hubLabel + " — click to switch or manage hubs"
		spinning = true

	case remote:
		bg = p.DangerSoft
		hoverBg = p.DangerSoft
		borderColor = p.Danger.Alpha(0.25)
		dotColor = p.Danger
		textColor = p.Danger
		text = "VPS Offline · " + hubLabel
		tooltip = "Remote VPS hub offline — click to switch back to Local or reconnect"

	case st.Connection == state.ConnConnected:
		bg = p.Panel
		hoverBg = p.CardHover
		borderColor = p.BorderSubtle
		dotColor = p.Success
		textColor = p.TextMuted
		text = "Local"
		tooltip = "Connected to local novad daemon — click to manage hubs"

	case st.Connection == state.ConnReconnecting:
		bg = p.WarningSoft
		hoverBg = p.WarningSoft
		borderColor = p.Warning.Alpha(0.25)
		dotColor = p.Warning
		textColor = p.Warning
		text = "Reconnecting"
		tooltip = "Reconnecting to local novad daemon — click to manage hubs"
		spinning = true

	default:
		bg = p.DangerSoft
		hoverBg = p.DangerSoft
		borderColor = p.Danger.Alpha(0.25)
		dotColor = p.Danger
		textColor = p.Danger
		text = "Offline"
		tooltip = "Local daemon offline — click to manage hubs"
	}

	badge := ui.ButtonBase(c.Key("conn-badge")).
		Height(24).
		Padding(0, 8).
		AlignItems(ui.Center).
		Gap(5).
		Radius(theme.PillRadius).
		Background(bg).
		Border(theme.HairlineWidth, borderColor).
		Tooltip(tooltip).
		Label(text).
		Shrink(0)
	if badge.Hovered() {
		badge.Background(hoverBg)
	}
	badge.OnClick(func() {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	})
	badge.Children(func() {
		if spinning {
			theme.Spinner(c, 11, dotColor)
		} else {
			ui.Box(c).Size(6, 6).Radius(3).Background(dotColor).Shrink(0)
		}
		ui.Text(c, text).FontSize(11).FontWeight(500).TextColor(textColor).SingleLine()
	})
}
