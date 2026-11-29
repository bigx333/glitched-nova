package shell

import (
	"github.com/egoist/mygo/ui"

	"capy/internal/ui/state"
)

// HandleGlobalShortcuts wires Capy's primary macOS keyboard shortcuts across
// navigation, window tabs, sidebar, command palette, and thread workspace panes.
func HandleGlobalShortcuts(c *ui.Context, st *state.AppState) {
	// Command Palette: Cmd+K (search) and Cmd+Shift+P (actions)
	if c.Shortcut(ui.Cmd, ui.KeyK) {
		st.ToggleCommandPalette(state.CmdModeSearch)
	}
	if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyP) {
		st.ToggleCommandPalette(state.CmdModeActions)
	}

	// Sidebar toggle: Cmd+B
	if c.Shortcut(ui.Cmd, ui.KeyB) {
		st.ToggleSidebar()
	}

	// Settings: Cmd+,
	if c.Shortcut(ui.Cmd, ui.KeyComma) {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
	}

	// New Thread: Cmd+N
	if c.Shortcut(ui.Cmd, ui.KeyN) {
		st.Navigate(state.Route{Kind: state.RouteNew})
	}

	// Window Tabs: Cmd+T, Cmd+W, Cmd+Shift+T, Cmd+1..9
	if c.Shortcut(ui.Cmd, ui.KeyT) {
		st.NewTab(state.Route{Kind: state.RouteNew})
	}
	if c.Shortcut(ui.Cmd, ui.KeyW) {
		if tab := st.ActiveTab(); tab != nil {
			st.CloseTab(tab.ID)
		}
	}
	if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyT) {
		st.ReopenClosedTab()
	}
	tabKeys := [9]ui.Key{
		ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5,
		ui.Key6, ui.Key7, ui.Key8, ui.Key9,
	}
	for i, k := range tabKeys {
		if c.Shortcut(ui.Cmd, k) {
			st.SelectTabIndex(i)
		}
	}

	// Per-tab History Back / Forward: Cmd+[ and Cmd+]
	if c.Shortcut(ui.Cmd, ui.KeyBracketLeft) {
		st.Back()
	}
	if c.Shortcut(ui.Cmd, ui.KeyBracketRight) {
		st.Forward()
	}

	// Thread Workspace Pane shortcuts (when active route is a Thread)
	route := st.ActiveRoute()
	if route.Kind == state.RouteThread && route.ID != "" {
		if c.Shortcut(ui.Cmd, ui.KeyBackslash) {
			st.ToggleRightPane(route.ID)
		}
		if c.Shortcut(ui.Cmd, ui.KeyJ) {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneShell,
				Title:    "Shell",
				Icon:     "terminal",
				Closable: true,
			})
		}
		if c.Shortcut(ui.Cmd, ui.KeyD) {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneDiffs,
				Title:    "Diffs",
				Icon:     "doc.on.doc",
				Closable: true,
			})
		}
		if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyF) {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneFiles,
				Title:    "Files",
				Icon:     "folder",
				Closable: true,
			})
		}
	}
}
