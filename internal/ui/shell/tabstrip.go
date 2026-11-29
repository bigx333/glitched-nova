package shell

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

// DragWindowTab is the typed drag payload for reordering tabs in DesktopTabStrip.
type DragWindowTab struct {
	TabID string
}

// DesktopTabStrip renders Capy's 40px top window chrome bar with the 76px macOS
// traffic-light inset, sidebar toggle, Back/Forward history controls, pinned and
// draggable window tabs, "+", and daemon connection badge.
func DesktopTabStrip(c *ui.Context, st *state.AppState) ui.Element {
	p := theme.Current(c)
	bar := c.TitleBar()
	height := max(bar.Height, theme.TabStripHeight)
	leftPad := max(bar.Left+10, theme.TrafficLightInset)
	rightPad := max(bar.Right+10, 10)

	strip := ui.Row(c.Key("desktop-tab-strip")).
		FillWidth().
		Height(height).
		Padding(0, rightPad, 0, leftPad).
		AlignItems(ui.Center).
		Gap(6).
		DragWindow().
		Shrink(0)

	if !c.Vibrancy() {
		strip.Background(p.Chrome)
	}

	strip.Children(func() {
		// Left window controls: Sidebar toggle + Back / Forward history
		ui.Row(c.Key("tabstrip-controls")).
			AlignItems(ui.Center).
			Gap(2).
			Shrink(0).
			Children(func() {
				theme.IconButton(c.Key("btn-sidebar-toggle"), "sidebar.left", "Toggle Sidebar (⌘B)", st.Sidebar.Open).
					OnClick(func() {
						st.ToggleSidebar()
					})

				backBtn := theme.IconButton(c.Key("btn-hist-back"), "chevron.left", "Back (⌘[)", false)
				if !st.CanBack() {
					backBtn.Disabled(true).Opacity(0.4)
				} else {
					backBtn.OnClick(func() { st.Back() })
				}

				fwdBtn := theme.IconButton(c.Key("btn-hist-fwd"), "chevron.right", "Forward (⌘])", false)
				if !st.CanForward() {
					fwdBtn.Disabled(true).Opacity(0.4)
				} else {
					fwdBtn.OnClick(func() { st.Forward() })
				}
			})

		// Tab list container (pinned tabs on left, normal tabs following)
		tabList := ui.ScrollHorizontal(c.Key("tabstrip-tabs")).
			Grow(1).
			FillHeight().
			AlignItems(ui.Center).
			Gap(4)

		tabList.Children(func() {
			for i := range st.Tabs {
				tab := st.Tabs[i]
				renderWindowTab(c, st, tab)
			}

			// "+" New Tab button
			theme.IconButton(c.Key("btn-new-tab"), "plus", "New Tab (⌘T)", false).
				OnClick(func() {
					st.NewTab(state.Route{Kind: state.RouteNew})
				})
		})

		// Right side: daemon connection status indicator
		renderConnectionBadge(c, st)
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
		Radius(theme.ControlRadius).
		Shrink(0).
		Drag(DragWindowTab{TabID: tab.ID})

	if tab.Pinned {
		el.MinWidth(34).Padding(0, 8).Justify(ui.Center)
	} else {
		el.MinWidth(110).MaxWidth(220).Padding(0, 6, 0, 10)
	}

	if el.Dragging() {
		el.Opacity(0.42)
	}
	if _, over := ui.DragOver[DragWindowTab](el); over {
		el.Border(1, p.Accent).Background(p.AccentSoft)
	} else {
		switch {
		case active:
			el.Background(p.Panel).Border(1, p.Border)
		case el.Hovered():
			el.Background(p.SurfaceHover)
		default:
			el.Background(ui.Transparent)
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
		if m.Item("Duplicate Tab").Chosen() {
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
		iconColor := p.TextMuted
		textColor := p.TextMuted
		if active {
			iconColor = p.Accent
			textColor = p.Text
		}
		iconName := tab.Icon
		if iconName == "" {
			iconName = tab.Route.IconName()
		}
		theme.Icon(c, iconName, 13, iconColor)

		if !tab.Pinned {
			title := tab.Title
			if title == "" {
				title = tab.Route.DefaultTitle()
			}
			ui.Text(c, title).
				FontSize(12).
				TextColor(textColor).
				SingleLine().
				Grow(1)

			if tab.BadgeCount > 0 {
				theme.Badge(c, fmt.Sprintf("%d", tab.BadgeCount), p.Accent, p.AccentSoft)
			}

			closeBtn := ui.ButtonBase(c.Key("wtab-close-"+tab.ID)).
				Size(18, 18).
				Center().
				Radius(4).
				Label("Close " + title)
			if closeBtn.Hovered() {
				closeBtn.Background(p.SurfacePressed)
			}
			closeBtn.OnClick(func() {
				st.CloseTab(tab.ID)
			})
			closeBtn.Children(func() {
				theme.Icon(c, "xmark", 9.5, p.TextMuted)
			})
		}
	})
}

func renderConnectionBadge(c *ui.Context, st *state.AppState) {
	p := theme.Current(c)
	switch st.Connection {
	case state.ConnConnected:
		ui.Row(c.Key("conn-badge")).
			Height(24).
			Padding(0, 8).
			AlignItems(ui.Center).
			Gap(5).
			Radius(theme.PillRadius).
			Background(p.SuccessSoft).
			Tooltip("Connected to local capyd daemon").
			Shrink(0).
			Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Background(p.Success).Shrink(0)
				ui.Text(c, "Local").FontSize(11).TextColor(p.Success).SingleLine()
			})
	case state.ConnReconnecting:
		ui.Row(c.Key("conn-badge")).
			Height(24).
			Padding(0, 8).
			AlignItems(ui.Center).
			Gap(5).
			Radius(theme.PillRadius).
			Background(p.WarningSoft).
			Tooltip("Reconnecting to local capyd daemon").
			Shrink(0).
			Children(func() {
				theme.Spinner(c, 11, p.Warning)
				ui.Text(c, "Reconnecting").FontSize(11).TextColor(p.Warning).SingleLine()
			})
	default:
		ui.Row(c.Key("conn-badge")).
			Height(24).
			Padding(0, 8).
			AlignItems(ui.Center).
			Gap(5).
			Radius(theme.PillRadius).
			Background(p.DangerSoft).
			Tooltip("Local daemon offline").
			Shrink(0).
			Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Background(p.Danger).Shrink(0)
				ui.Text(c, "Offline").FontSize(11).TextColor(p.Danger).SingleLine()
			})
	}
}
