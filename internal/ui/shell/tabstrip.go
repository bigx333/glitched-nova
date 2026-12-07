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

// DesktopTabStrip renders Nova 0.10.0's 40px top window chrome bar with the 76px
// macOS traffic-light inset, sidebar-aligned right-justified Sidebar/Back/Forward
// controls, 28px 8px-radius tabs (active = Popover/Card fill + subtle shadow,
// inactive = Panel fill, pinned = 36px icon-only), "+", and subtle daemon status.
func DesktopTabStrip(st *state.AppState) ui.Element {
	c := ui.Current()
	p := theme.Current()
	// TODO(mygo 1.0): c.TitleBar() returns a ui.Reader[ui.TitleBar] in 1.0: read it with Get in a binding to follow it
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

	// TODO(mygo 1.0): .Height(height) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Padding(rightPad) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	strip := ui.Row().Key("desktop-tab-strip").
		Style(s.Width(s.Fill), s.Height(height), s.Padding(0, rightPad, 0, 0), s.Align(s.Center), s.Background(p.Chrome), s.ZIndex(1), s.NoShrink(true)).DragWindow()

	strip.Children(func() {
		// Left tab-controls slot aligned to sidebar width: traffic-light inset + right-aligned Sidebar / ← / →
		// TODO(mygo 1.0): .Padding(leftInset) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("tabstrip-controls").
			Style(s.Width(controlsWidth), s.Height(s.Fill), s.Padding(0, controlsRightPad, 0, leftInset), s.Align(s.Center), s.Justify(s.End), s.Gap(0), s.NoShrink(true)).
			Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.IconButton(c.Key("btn-sidebar-toggle"), "sidebar.left", "Toggle Sidebar (⌘B)", false).
					OnClick(func() {
						st.ToggleSidebar()
					})

				backBtn := theme.IconButton(c.Key("btn-hist-back"), "chevron.left", "Back (⌘[)", false)
				if !st.CanBack() {
					backBtn.Disabled(true).Style(ui.LiveOpacity(0.35))
				} else {
					backBtn.OnClick(func() { st.Back() })
				}

				fwdBtn := theme.IconButton(c.Key("btn-hist-fwd"), "chevron.right", "Forward (⌘])", false)
				if !st.CanForward() {
					fwdBtn.Disabled(true).Style(ui.LiveOpacity(0.35))
				} else {
					fwdBtn.OnClick(func() { st.Forward() })
				}
			})

		// Tabs stand on the strip's bottom edge and reach into the panel below.
		// The left padding keeps the first tab clear of the panel's corner.
		// TODO(mygo 1.0): .Height(height + tabPanelOverlap) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		tabList := ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Grow(1), s.Height(height+tabPanelOverlap), s.AlignSelf(s.Start), s.Padding(0, 0, 0, theme.Space12), s.Align(s.End), s.Gap(theme.Space4)).Key("tabstrip-tabs")

		tabList.Children(func() {
			for i := range st.Tabs {
				tab := st.Tabs[i]
				renderWindowTab(st, tab, height)
			}

			// "+" New Tab button directly after last tab
			newTabBtn := theme.IconButton(c.Key("btn-new-tab"), "plus", "New Tab (⌘T)", false).
				Margin(0, 0, tabInactiveLift(height), 0)
			if st.HasNewThreadTab() {
				newTabBtn.Disabled(true).Style(ui.LiveOpacity(0.35))
			} else {
				newTabBtn.OnClick(func() {
					st.NewTab(state.Route{Kind: state.RouteNew})
				})
			}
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

func renderWindowTab(st *state.AppState, tab state.Tab, stripHeight float32) {
	p := theme.Current()
	active := tab.ID == st.ActiveTabID

	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	el := ui.Row().Key("wtab-"+tab.ID).
		Style(s.Align(s.Center), s.Gap(theme.Space6), s.Cursor(s.CursorPointer), s.NoShrink(true)).
		Transition(theme.HoverFade).
		Drag(DragWindowTab{TabID: tab.ID})

	padL, padR := float32(10), theme.Space4
	if tab.Pinned {
		padL, padR = 5, 5
		// TODO(mygo 1.0): .Justify is an attribute now: put s.Justify(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
		el.Width(36).Justify(s.Center)
	} else {
		// TODO(mygo 1.0): .MaxWidth is an attribute now: put s.MaxWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .MinWidth is an attribute now: put s.MinWidth(…) in the element's Style, given a signal or a function of the state
		el.MinWidth(120).MaxWidth(224)
	}

	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := el.Hovered()
	if active {
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Radius is an attribute now: put s.Radius(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
		el.Height(stripHeight-tabActiveTop+tabPanelOverlap).
			Padding(0, padR, tabPanelOverlap, padL).
			Radius(theme.CardRadius, theme.CardRadius, 0, 0).
			Background(p.Panel).
			BorderWidth(theme.HairlineWidth, theme.HairlineWidth, 0, theme.HairlineWidth).
			BorderColor(p.PanelBorder)
		if p.PanelHighlight.A > 0 {
			// TODO(mygo 1.0): .InsetShadow is an attribute now: put s.InsetShadow(…) in the element's Style, given a signal or a function of the state
			el.InsetShadow(0, 1, 0, 0, p.PanelHighlight)
		}
	} else {
		// TODO(mygo 1.0): .Radius is an attribute now: put s.Radius(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
		el.Height(tabHeight).
			Padding(0, padR, 0, padL).
			Margin(0, 0, tabInactiveLift(stripHeight), 0).
			Radius(theme.ControlRadius)
		if hovered {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			el.Background(p.Hover)
		}
	}
	// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
	if el.Dragging() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		el.Style(ui.LiveOpacity(0.42))
	}
	// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if _, over := ui.DragOver[DragWindowTab](el); over {
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		el.Background(p.AccentSoft).BorderColor(p.Accent)
		if !active {
			// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
			el.Border(theme.HairlineWidth, p.Accent)
		}
	}

	// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
		theme.Icon(iconName, theme.IconControl, fg)

		if tab.Pinned {
			return
		}
		title := tab.Title
		if title == "" {
			title = tab.Route.DefaultTitle()
		}
		theme.Label(theme.SmallStrong, title, fg).SingleLine().Grow(1)

		if tab.BadgeCount > 0 {
			theme.CountChip(tab.BadgeCount)
		}

		closeBtn := theme.ButtonFrame("wtab-close-"+tab.ID, theme.ButtonGhost, theme.SizeCompact, false).
			Size(20, 20).
			Padding(0).
			Label("Close " + title)
		if !active && !hovered && !closeBtn.Focused() {
			closeBtn.Style(ui.LiveOpacity(0))
		}
		closeBtn.OnClick(func() {
			st.CloseTab(tab.ID)
		})
		closeFg := p.TextMuted
		if closeBtn.Hovered() {
			closeFg = p.Text
		}
		closeBtn.Children(func() {
			theme.Icon("xmark", 10, closeFg)
		})
	})
}

func renderConnectionBadge(st *state.AppState) {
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

	// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(tone.Soft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	badge := ui.ButtonBase().Key("conn-badge").
		Style(s.Height(theme.SizeCompact.Height()), s.Padding(0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space6), s.Radius(theme.PillRadius), s.Background(tone.Soft), s.Cursor(s.CursorPointer), s.NoShrink(true)).Transition(theme.HoverFade).
		Tooltip(tooltip).
		Label(text)

	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if badge.Hovered() {
		if quiet {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			badge.Background(p.Hover)
		} else {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			badge.Background(tone.Solid.Alpha(0.2))
		}
	}
	badge.OnClick(func() {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	})
	badge.Children(func() {
		if spinning {
			theme.Spinner(11, tone.Solid)
		} else {
			theme.Dot(tone.Solid)
		}
		theme.Label(theme.SmallStrong, text, tone.Ink).SingleLine()
	})
}
