package shell

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// DefaultShortcutBindings delegates to state.DefaultShortcutBindings.
func DefaultShortcutBindings() map[string]string { return state.DefaultShortcutBindings() }

// ParseShortcut delegates to state.ParseShortcut.
func ParseShortcut(spec string) (ui.Modifiers, ui.Key, bool) { return state.ParseShortcut(spec) }

// ShortcutTypesText delegates to state.ShortcutTypesText.
func ShortcutTypesText(mods ui.Modifiers, key ui.Key) bool { return state.ShortcutTypesText(mods, key) }

// ResolveShortcut delegates to state.ResolveShortcut.
func ResolveShortcut(st *state.AppState, action string) (ui.Modifiers, ui.Key, bool) {
	return state.ResolveShortcut(st, action)
}

func hasBlockingShellOverlay(st *state.AppState) bool {
	if st == nil {
		return false
	}
	return st.CommandPalette.Open || st.ShowNewCaptainModal || st.AddProjectModal.Open || st.Modal != nil
}

type resolvedShortcut struct {
	action string
	mods   ui.Modifiers
	key    ui.Key
}

// HandleGlobalShortcuts dynamically binds Nova's macOS keyboard shortcuts from
// st.Preferences.Shortcuts (falling back to state.DefaultShortcutBindings) so rebinding
// a shortcut in Settings immediately takes effect in RootView.
func HandleGlobalShortcuts(st *state.AppState) {
	if st == nil {
		return
	}
	baseActions := []string{
		"commandMenu.toggle",
		"commandMenu.actions",
		"sidebar.toggle",
		"settings.open",
		"thread.new",
		"tab.new",
		"tab.close",
		"tab.reopen",
		"tab.select1",
		"tab.select2",
		"tab.select3",
		"tab.select4",
		"tab.select5",
		"tab.select6",
		"tab.select7",
		"tab.select8",
		"tab.select9",
		"history.back",
		"history.forward",
	}
	threadActions := []string{
		"pane.toggle",
		"shell.focus",
		"diffs.open",
		"files.search",
	}

	bindings := ui.NewMemoFunc(func() []resolvedShortcut {
		_ = st.Track(state.DomainData, state.DomainNav, state.DomainModal, state.DomainPalette)
		out := make([]resolvedShortcut, 0, len(baseActions)+len(threadActions)+1)
		add := func(action string) {
			if mods, key, ok := ResolveShortcut(st, action); ok {
				out = append(out, resolvedShortcut{action: action, mods: mods, key: key})
			}
		}
		for _, act := range baseActions {
			add(act)
		}
		if !hasBlockingShellOverlay(st) {
			add("thread.nextNeedsYou")
		}
		if route := st.ActiveRoute(); route.Kind == state.RouteThread && route.ID != "" {
			for _, act := range threadActions {
				add(act)
			}
		}
		return out
	}, slices.Equal)

	ui.Dynamic(func() {
		for _, sc := range bindings.Get() {
			action := sc.action
			ui.Shortcut(sc.mods, sc.key, func() {
				runGlobalShortcut(st, action)
			})
		}
	})
	// The same bindings for an editor keeping a key from the window, as
	// the composer does its rich text's formatting keys.
	st.WindowShortcut = func(mods ui.Modifiers, key ui.Key) bool {
		for _, sc := range bindings.Peek() {
			if sc.mods == mods && sc.key == key {
				runGlobalShortcut(st, sc.action)
				return true
			}
		}
		return false
	}
	ui.OnCleanup(func() { st.WindowShortcut = nil })

	handleThreadSwipeGestures(st)
}

func runGlobalShortcut(st *state.AppState, action string) {
	if st == nil {
		return
	}
	switch action {
	case "commandMenu.toggle":
		st.ToggleCommandPalette(state.CmdModeSearch)
	case "commandMenu.actions":
		st.ToggleCommandPalette(state.CmdModeActions)
	case "sidebar.toggle":
		st.ToggleSidebar()
	case "settings.open":
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
	case "thread.new":
		st.Navigate(state.Route{Kind: state.RouteNew})
	case "thread.nextNeedsYou":
		if !hasBlockingShellOverlay(st) {
			jumpToNextNeedsYouWithFeedback(st)
		}
	case "tab.new":
		st.NewTab(state.Route{Kind: state.RouteNew})
	case "tab.close":
		if tab := st.ActiveTab(); tab != nil {
			st.CloseTab(tab.ID)
		}
	case "tab.reopen":
		st.ReopenClosedTab()
	case "history.back":
		st.Back()
	case "history.forward":
		st.Forward()
	case "pane.toggle":
		if route := st.ActiveRoute(); route.Kind == state.RouteThread && route.ID != "" {
			st.ToggleRightPane(route.ID)
		}
	case "shell.focus":
		if route := st.ActiveRoute(); route.Kind == state.RouteThread && route.ID != "" {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneShell,
				Title:    "Shell",
				Icon:     "terminal",
				Closable: true,
			})
		}
	case "diffs.open":
		if route := st.ActiveRoute(); route.Kind == state.RouteThread && route.ID != "" {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneDiffs,
				Title:    "Diffs",
				Icon:     "doc.on.doc",
				Closable: true,
			})
		}
	case "files.search":
		if route := st.ActiveRoute(); route.Kind == state.RouteThread && route.ID != "" {
			st.OpenPaneTab(route.ID, "", state.PaneTab{
				Kind:     state.PaneFiles,
				Title:    "Files",
				Icon:     "folder",
				Closable: true,
			})
		}
	default:
		if strings.HasPrefix(action, "tab.select") {
			var idx int
			if _, err := fmt.Sscanf(action, "tab.select%d", &idx); err == nil && idx >= 1 && idx <= 9 {
				if idx == 9 { // the last one, as elsewhere on macOS
					idx = len(st.Tabs)
				}
				st.SelectTabIndex(idx - 1)
			}
		}
	}
}
