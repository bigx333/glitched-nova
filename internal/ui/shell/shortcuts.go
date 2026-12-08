package shell

import (
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// defaultShortcutSpecs maps every global shell action ID (matching Settings'
// Shortcuts catalog in internal/ui/pages/settings.go plus palette actions &
// Cmd+1..9 tab selection) to its default human-readable shortcut string.
var defaultShortcutSpecs = map[string]string{
	"commandMenu.toggle":  "Cmd+K",
	"commandMenu.actions": "Cmd+Shift+P",
	"sidebar.toggle":      "Cmd+B",
	"settings.open":       "Cmd+,",
	"thread.new":          "Cmd+N",
	"thread.nextNeedsYou": "Cmd+Shift+U", // ⇧⌘U — Next Needs You
	"tab.new":             "Cmd+T",
	"tab.close":           "Cmd+W",
	"tab.reopen":          "Cmd+Shift+T",
	"tab.select1":         "Cmd+1",
	"tab.select2":         "Cmd+2",
	"tab.select3":         "Cmd+3",
	"tab.select4":         "Cmd+4",
	"tab.select5":         "Cmd+5",
	"tab.select6":         "Cmd+6",
	"tab.select7":         "Cmd+7",
	"tab.select8":         "Cmd+8",
	"tab.select9":         "Cmd+9",
	"history.back":        "Cmd+[",
	"history.forward":     "Cmd+]",
	"pane.toggle":         "Cmd+\\",
	"shell.focus":         "Cmd+J",
	"diffs.open":          "Cmd+D",
	"files.search":        "Cmd+Shift+F",
	"request.allow":       "Cmd+Enter",
}

// DefaultShortcutBindings returns a copy of Nova's default action-to-shortcut
// binding table matching Settings' shortcut action IDs.
func DefaultShortcutBindings() map[string]string {
	out := make(map[string]string, len(defaultShortcutSpecs))
	maps.Copy(out, defaultShortcutSpecs)
	return out
}

// ParseShortcut parses a shortcut string such as "Cmd+K", "Cmd+Shift+T",
// "Cmd+,", "Cmd+\\", "Cmd+1", "Cmd+[", "Cmd+Enter", or macOS glyph notation
// like "⇧⌘T" into MyGo (ui.Modifiers, ui.Key).
func ParseShortcut(spec string) (ui.Modifiers, ui.Key, bool) {
	raw := strings.TrimSpace(spec)
	if raw == "" {
		return 0, ui.KeyUnknown, false
	}

	// Support compact macOS glyph form without '+' (e.g. "⌘K", "⇧⌘T", "⌘,").
	if !strings.Contains(raw, "+") && hasMacModifierGlyph(raw) {
		return parseMacGlyphShortcut(raw)
	}

	var tokens []string
	// Handle trailing "++" (e.g. "Cmd++" meaning Cmd+Plus/Equal).
	if strings.HasSuffix(raw, "++") {
		prefix := strings.TrimSuffix(raw, "+")
		parts := strings.Split(prefix, "+")
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				tokens = append(tokens, p)
			}
		}
		tokens = append(tokens, "+")
	} else {
		parts := strings.Split(raw, "+")
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				return 0, ui.KeyUnknown, false
			}
			tokens = append(tokens, p)
		}
	}

	if len(tokens) == 0 {
		return 0, ui.KeyUnknown, false
	}

	var mods ui.Modifiers
	for _, tok := range tokens[:len(tokens)-1] {
		m, ok := parseModifierToken(tok)
		if !ok {
			return 0, ui.KeyUnknown, false
		}
		mods |= m
	}

	key, ok := parseKeyToken(tokens[len(tokens)-1])
	if !ok {
		return 0, ui.KeyUnknown, false
	}
	return mods, key, true
}

// ShortcutKeysMac says the keyboard is a Mac's, where Option+letter
// types a character; elsewhere Alt+letter types nothing. A var for tests.
var ShortcutKeysMac = runtime.GOOS == "darwin" || runtime.GOOS == "ios"

// ShortcutTypesText reports whether mods+key types text, as a key with no
// Cmd, Ctrl or Super does (Alt+letter on a Mac only): a window shortcut
// on it would take it from every text field, where on macOS a key a
// shortcut takes types nothing. Such a binding is not taken.
func ShortcutTypesText(mods ui.Modifiers, key ui.Key) bool {
	if mods&(ui.Cmd|ui.Ctrl|ui.Super) != 0 || !ShortcutKeysMac && mods&ui.Alt != 0 {
		return false
	}
	switch key {
	case ui.KeySpace, ui.KeyMinus, ui.KeyEqual, ui.KeyComma, ui.KeyPeriod, ui.KeySlash, ui.KeySemicolon,
		ui.KeyQuote, ui.KeyBracketLeft, ui.KeyBracketRight, ui.KeyBackslash, ui.KeyBackquote:
		return true
	}
	return key >= ui.Key0 && key <= ui.Key9 || key >= ui.KeyA && key <= ui.KeyZ
}

func hasMacModifierGlyph(s string) bool {
	return strings.ContainsAny(s, "⌘⇧⌥⌃")
}

func parseMacGlyphShortcut(raw string) (ui.Modifiers, ui.Key, bool) {
	var mods ui.Modifiers
	rest := raw
	for len(rest) > 0 {
		switch {
		case strings.HasPrefix(rest, "⌘"):
			mods |= ui.Cmd
			rest = strings.TrimPrefix(rest, "⌘")
		case strings.HasPrefix(rest, "⇧"):
			mods |= ui.Shift
			rest = strings.TrimPrefix(rest, "⇧")
		case strings.HasPrefix(rest, "⌥"):
			mods |= ui.Alt
			rest = strings.TrimPrefix(rest, "⌥")
		case strings.HasPrefix(rest, "⌃"):
			mods |= ui.Ctrl
			rest = strings.TrimPrefix(rest, "⌃")
		default:
			key, ok := parseKeyToken(strings.TrimSpace(rest))
			return mods, key, ok
		}
	}
	return 0, ui.KeyUnknown, false
}

func parseModifierToken(tok string) (ui.Modifiers, bool) {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "cmd", "command", "cmdorctrl", "⌘":
		return ui.Cmd, true
	case "super", "meta", "win":
		return ui.Super, true
	case "ctrl", "control", "⌃":
		return ui.Ctrl, true
	case "shift", "⇧":
		return ui.Shift, true
	case "alt", "opt", "option", "⌥":
		return ui.Alt, true
	default:
		return 0, false
	}
}

var keyTokenTable = map[string]ui.Key{
	"a": ui.KeyA, "b": ui.KeyB, "c": ui.KeyC, "d": ui.KeyD, "e": ui.KeyE,
	"f": ui.KeyF, "g": ui.KeyG, "h": ui.KeyH, "i": ui.KeyI, "j": ui.KeyJ,
	"k": ui.KeyK, "l": ui.KeyL, "m": ui.KeyM, "n": ui.KeyN, "o": ui.KeyO,
	"p": ui.KeyP, "q": ui.KeyQ, "r": ui.KeyR, "s": ui.KeyS, "t": ui.KeyT,
	"u": ui.KeyU, "v": ui.KeyV, "w": ui.KeyW, "x": ui.KeyX, "y": ui.KeyY,
	"z": ui.KeyZ,
	"0": ui.Key0, "1": ui.Key1, "2": ui.Key2, "3": ui.Key3, "4": ui.Key4,
	"5": ui.Key5, "6": ui.Key6, "7": ui.Key7, "8": ui.Key8, "9": ui.Key9,
	",": ui.KeyComma, "comma": ui.KeyComma,
	".": ui.KeyPeriod, "period": ui.KeyPeriod, "dot": ui.KeyPeriod,
	"/": ui.KeySlash, "slash": ui.KeySlash,
	"\\": ui.KeyBackslash, "backslash": ui.KeyBackslash,
	"[": ui.KeyBracketLeft, "bracketleft": ui.KeyBracketLeft, "leftbracket": ui.KeyBracketLeft,
	"]": ui.KeyBracketRight, "bracketright": ui.KeyBracketRight, "rightbracket": ui.KeyBracketRight,
	";": ui.KeySemicolon, "semicolon": ui.KeySemicolon,
	"'": ui.KeyQuote, "quote": ui.KeyQuote, "apostrophe": ui.KeyQuote,
	"`": ui.KeyBackquote, "backquote": ui.KeyBackquote, "backtick": ui.KeyBackquote, "grave": ui.KeyBackquote,
	"-": ui.KeyMinus, "minus": ui.KeyMinus, "dash": ui.KeyMinus,
	"=": ui.KeyEqual, "+": ui.KeyEqual, "equal": ui.KeyEqual, "equals": ui.KeyEqual, "plus": ui.KeyEqual,
	"enter": ui.KeyEnter, "return": ui.KeyEnter, "↵": ui.KeyEnter, "↩": ui.KeyEnter,
	"esc": ui.KeyEscape, "escape": ui.KeyEscape,
	"tab":   ui.KeyTab,
	"space": ui.KeySpace, "spacebar": ui.KeySpace,
	"backspace": ui.KeyBackspace, "bksp": ui.KeyBackspace,
	"delete": ui.KeyDelete, "del": ui.KeyDelete,
	"insert": ui.KeyInsert, "ins": ui.KeyInsert,
	"home":   ui.KeyHome,
	"end":    ui.KeyEnd,
	"pageup": ui.KeyPageUp, "pgup": ui.KeyPageUp,
	"pagedown": ui.KeyPageDown, "pgdn": ui.KeyPageDown,
	"left": ui.KeyLeft, "arrowleft": ui.KeyLeft,
	"right": ui.KeyRight, "arrowright": ui.KeyRight,
	"up": ui.KeyUp, "arrowup": ui.KeyUp,
	"down": ui.KeyDown, "arrowdown": ui.KeyDown,
	"f1": ui.KeyF1, "f2": ui.KeyF2, "f3": ui.KeyF3, "f4": ui.KeyF4,
	"f5": ui.KeyF5, "f6": ui.KeyF6, "f7": ui.KeyF7, "f8": ui.KeyF8,
	"f9": ui.KeyF9, "f10": ui.KeyF10, "f11": ui.KeyF11, "f12": ui.KeyF12,
}

func parseKeyToken(tok string) (ui.Key, bool) {
	k, ok := keyTokenTable[strings.ToLower(strings.TrimSpace(tok))]
	return k, ok
}

// ResolveShortcut looks up the effective (ui.Modifiers, ui.Key) binding for an
// action ID by checking st.Preferences.Shortcuts first and falling back to
// DefaultShortcutBindings when unset or invalid.
func ResolveShortcut(st *state.AppState, action string) (ui.Modifiers, ui.Key, bool) {
	if st != nil {
		for _, sc := range st.Preferences.Shortcuts {
			if sc.Action == action {
				if mods, key, ok := ParseShortcut(sc.Keys); ok && !ShortcutTypesText(mods, key) {
					return mods, key, true
				}
				break
			}
		}
	}
	if def, ok := defaultShortcutSpecs[action]; ok {
		return ParseShortcut(def)
	}
	return 0, ui.KeyUnknown, false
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
// st.Preferences.Shortcuts (falling back to defaultShortcutSpecs) so rebinding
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
				st.SelectTabIndex(idx - 1)
			}
		}
	}
}
