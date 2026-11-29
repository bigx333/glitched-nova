package shell

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/preferences"

	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

const prefsShellKey = "capy.shell.v1"

// ShellPrefs stores lightweight local UI layout settings persisted via plugins/preferences.
type ShellPrefs struct {
	SidebarOpen    bool                 `json:"sidebarOpen"`
	SidebarWidth   float32              `json:"sidebarWidth"`
	SidebarMode    state.SidebarMode    `json:"sidebarMode"`
	NavPosition    state.NavPosition    `json:"navPosition"`
	ThreadGrouping state.ThreadGrouping `json:"threadGrouping"`
	ThemeMode      string               `json:"themeMode"`
}

// DesktopHooks coordinates native macOS menu bar, tray status item, OS
// notifications, and plugins/preferences persistence for a live Capy window.
type DesktopHooks struct {
	State *state.AppState
	Tray  *mygo.Tray
}

// BuildAppMenu builds Capy's native macOS application menu bar.
// Always includes RoleAppMenu and RoleEditMenu so Cmd+Q/C/V/X/A/Z work in
// native inputs, editors, and Ghostty terminals.
func BuildAppMenu(st *state.AppState, onQuit func()) *mygo.Menu {
	dispatch := func(fn func()) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			if st != nil {
				st.Dispatch(fn)
			}
		}
	}

	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{
			Label: "File",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "file.new_thread",
					Label:       "New Thread",
					Accelerator: "CmdOrCtrl+N",
					Click:       dispatch(func() { st.Navigate(state.Route{Kind: state.RouteNew}) }),
				},
				{
					ID:          "file.new_tab",
					Label:       "New Tab",
					Accelerator: "CmdOrCtrl+T",
					Click:       dispatch(func() { st.NewTab(state.Route{Kind: state.RouteNew}) }),
				},
				mygo.Separator(),
				{
					ID:          "file.close_tab",
					Label:       "Close Tab",
					Accelerator: "CmdOrCtrl+W",
					Click: dispatch(func() {
						if tab := st.ActiveTab(); tab != nil {
							st.CloseTab(tab.ID)
						}
					}),
				},
				{
					ID:          "file.reopen_tab",
					Label:       "Reopen Closed Tab",
					Accelerator: "CmdOrCtrl+Shift+T",
					Click:       dispatch(func() { st.ReopenClosedTab() }),
				},
				mygo.Separator(),
				{
					ID:          "file.settings",
					Label:       "Settings...",
					Accelerator: "CmdOrCtrl+,",
					Click: dispatch(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
					}),
				},
				mygo.Separator(),
				{
					ID:          "file.quit",
					Label:       "Quit Capy",
					Accelerator: "CmdOrCtrl+Q",
					Click: func(*mygo.MenuItem, *mygo.Window) {
						if onQuit != nil {
							onQuit()
						} else {
							mygo.App.Quit()
						}
					},
				},
			},
		},
		{Role: mygo.RoleEditMenu},
		{
			Label: "View",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "view.command_palette",
					Label:       "Command Palette...",
					Accelerator: "CmdOrCtrl+K",
					Click:       dispatch(func() { st.ToggleCommandPalette(state.CmdModeSearch) }),
				},
				{
					ID:          "view.toggle_sidebar",
					Label:       "Toggle Sidebar",
					Accelerator: "CmdOrCtrl+B",
					Click:       dispatch(func() { st.ToggleSidebar() }),
				},
				{
					ID:          "view.toggle_pane",
					Label:       "Toggle Inspector Pane",
					Accelerator: "CmdOrCtrl+\\",
					Click: dispatch(func() {
						if r := st.ActiveRoute(); r.Kind == state.RouteThread && r.ID != "" {
							st.ToggleRightPane(r.ID)
						}
					}),
				},
				mygo.Separator(),
				{Role: mygo.RoleToggleFullScreen},
			},
		},
		{Role: mygo.RoleWindowMenu},
	})
}

// InstallAppMenu installs Capy's native macOS menu bar on mygo.App.
func InstallAppMenu(st *state.AppState, onQuit func()) {
	mygo.App.SetMenu(BuildAppMenu(st, onQuit))
}

// SetupTray creates a native macOS menu bar status item for quick Capy access.
func SetupTray(st *state.AppState, iconPNG []byte, onShow func()) (*mygo.Tray, error) {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{
			ID:    "tray.show",
			Label: "Show Capy",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if onShow != nil {
					onShow()
				}
			},
		},
		{
			ID:    "tray.new_thread",
			Label: "New Thread",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if onShow != nil {
					onShow()
				}
				if st != nil {
					st.Dispatch(func() { st.Navigate(state.Route{Kind: state.RouteNew}) })
				}
			},
		},
		mygo.Separator(),
		{
			ID:    "tray.quit",
			Label: "Quit Capy",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				mygo.App.Quit()
			},
		},
	})
	return mygo.NewTray(mygo.TrayOptions{
		ID:             "ai.capy.local.tray",
		Title:          "Capy",
		Icon:           iconPNG,
		IconIsTemplate: len(iconPNG) > 0,
		ToolTip:        "Capy Local",
		Menu:           menu,
	})
}

// SendNotification posts a native desktop notification via MyGo.
func SendNotification(title, subtitle, body, group string) *mygo.Notification {
	n := mygo.NewNotification(mygo.NotificationOptions{
		Title:    title,
		Subtitle: subtitle,
		Body:     body,
		Group:    group,
	})
	n.Show()
	return n
}

// LoadShellPrefs restores persisted shell layout preferences from plugins/preferences.
func LoadShellPrefs(st *state.AppState) bool {
	if st == nil {
		return false
	}
	var saved ShellPrefs
	if !preferences.Get(prefsShellKey, &saved) {
		return false
	}
	st.Sidebar.Open = saved.SidebarOpen
	if saved.SidebarWidth >= theme.SidebarMinWidth && saved.SidebarWidth <= theme.SidebarMaxWidth {
		st.Sidebar.Width = saved.SidebarWidth
	}
	if saved.SidebarMode == state.SidebarHybrid || saved.SidebarMode == state.SidebarSplit {
		st.Sidebar.Mode = saved.SidebarMode
	}
	if saved.NavPosition == state.NavBottom || saved.NavPosition == state.NavTop {
		st.Sidebar.NavPosition = saved.NavPosition
	}
	switch saved.ThreadGrouping {
	case state.GroupFlat, state.GroupProjects, state.GroupFolders:
		st.Sidebar.ThreadGrouping = saved.ThreadGrouping
	}
	if saved.ThemeMode == "system" || saved.ThemeMode == "light" || saved.ThemeMode == "dark" {
		st.ThemeMode = saved.ThemeMode
		st.DarkMode = saved.ThemeMode == "dark"
	}
	return true
}

// SaveShellPrefs writes current shell layout preferences to plugins/preferences.
func SaveShellPrefs(st *state.AppState) error {
	if st == nil {
		return nil
	}
	return preferences.Set(prefsShellKey, ShellPrefs{
		SidebarOpen:    st.Sidebar.Open,
		SidebarWidth:   st.Sidebar.Width,
		SidebarMode:    st.Sidebar.Mode,
		NavPosition:    st.Sidebar.NavPosition,
		ThreadGrouping: st.Sidebar.ThreadGrouping,
		ThemeMode:      st.ThemeMode,
	})
}
