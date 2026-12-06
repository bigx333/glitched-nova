package shell

import (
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
		ZIndex(1).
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

		// Tabs stand on the strip's bottom edge and reach into the panel below.
		// The left padding keeps the first tab clear of the panel's corner.
		tabList := ui.ScrollHorizontal(c.Key("tabstrip-tabs")).
			Grow(1).
			Height(height+tabPanelOverlap).
			AlignSelf(ui.Start).
			Padding(0, 0, 0, theme.Space12).
			AlignItems(ui.End).
			Gap(theme.Space4)

		tabList.Children(func() {
			for i := range st.Tabs {
				tab := st.Tabs[i]
				renderWindowTab(c, st, tab, height)
			}

			// "+" New Tab button directly after last tab
			newTabBtn := theme.IconButton(c.Key("btn-new-tab"), "plus", "New Tab (⌘T)", false).
				Margin(0, 0, tabInactiveLift(height), 0)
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

func renderWindowTab(c *ui.Context, st *state.AppState, tab state.Tab, stripHeight float32) {
	p := theme.Current(c)
	active := tab.ID == st.ActiveTabID

	el := ui.Row(c.Key("wtab-"+tab.ID)).
		AlignItems(ui.Center).
		Gap(theme.Space6).
		Cursor(ui.CursorPointer).
		Shrink(0).
		Transition(theme.HoverFade).
		Drag(DragWindowTab{TabID: tab.ID})

	padL, padR := float32(10), theme.Space4
	if tab.Pinned {
		padL, padR = 5, 5
		el.Width(36).Justify(ui.Center)
	} else {
		el.MinWidth(120).MaxWidth(224)
	}

	hovered := el.Hovered()
	if active {
		el.Height(stripHeight-tabActiveTop+tabPanelOverlap).
			Padding(0, padR, tabPanelOverlap, padL).
			Radius(theme.CardRadius, theme.CardRadius, 0, 0).
			Background(p.Panel).
			BorderWidth(theme.HairlineWidth, theme.HairlineWidth, 0, theme.HairlineWidth).
			BorderColor(p.PanelBorder)
		if p.PanelHighlight.A > 0 {
			el.InsetShadow(0, 1, 0, 0, p.PanelHighlight)
		}
	} else {
		el.Height(tabHeight).
			Padding(0, padR, 0, padL).
			Margin(0, 0, tabInactiveLift(stripHeight), 0).
			Radius(theme.ControlRadius)
		if hovered {
			el.Background(p.Hover)
		}
	}
	if el.Dragging() {
		el.Opacity(0.42)
	}
	if _, over := ui.DragOver[DragWindowTab](el); over {
		el.Background(p.AccentSoft).BorderColor(p.Accent)
		if !active {
			el.Border(theme.HairlineWidth, p.Accent)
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
		fg := p.TextMuted
		switch {
		case active:
			fg = p.Text
		case hovered:
			fg = p.TextSecondary
		}
		iconName := tab.Icon
		if iconName == "" {
			iconName = tab.Route.IconName()
		}
		theme.Icon(c, iconName, theme.IconControl, fg)

		if tab.Pinned {
			return
		}
		title := tab.Title
		if title == "" {
			title = tab.Route.DefaultTitle()
		}
		theme.Label(c, theme.SmallStrong, title, fg).SingleLine().Grow(1)

		if tab.BadgeCount > 0 {
			theme.CountChip(c, tab.BadgeCount)
		}

		closeBtn := theme.ButtonFrame(c, "wtab-close-"+tab.ID, theme.ButtonGhost, theme.SizeCompact, false).
			Size(20, 20).
			Padding(0).
			Label("Close " + title)
		if !active && !hovered && !closeBtn.Focused() {
			closeBtn.Opacity(0)
		}
		closeBtn.OnClick(func() {
			st.CloseTab(tab.ID)
		})
		closeFg := p.TextMuted
		if closeBtn.Hovered() {
			closeFg = p.Text
		}
		closeBtn.Children(func() {
			theme.Icon(c, "xmark", 10, closeFg)
		})
	})
}

func renderConnectionBadge(c *ui.Context, st *state.AppState) {
	p := theme.Current(c)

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

	badge := ui.ButtonBase(c.Key("conn-badge")).
		Height(theme.SizeCompact.Height()).
		Padding(0, theme.Space8).
		AlignItems(ui.Center).
		Gap(theme.Space6).
		Radius(theme.PillRadius).
		Background(tone.Soft).
		Cursor(ui.CursorPointer).
		Transition(theme.HoverFade).
		Tooltip(tooltip).
		Label(text).
		Shrink(0)
	if badge.Hovered() {
		if quiet {
			badge.Background(p.Hover)
		} else {
			badge.Background(tone.Solid.Alpha(0.2))
		}
	}
	badge.OnClick(func() {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	})
	badge.Children(func() {
		if spinning {
			theme.Spinner(c, 11, tone.Solid)
		} else {
			theme.Dot(c, tone.Solid)
		}
		theme.Label(c, theme.SmallStrong, text, tone.Ink).SingleLine()
	})
}
