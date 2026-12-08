package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// The window's shortcuts work while the composer has the focus, those on
// keys the editor keeps from its rich text (Cmd+[ and Cmd+], indent there)
// and a user's rebind onto one (Cmd+I, italic there) included.
func TestGlobalShortcutsWorkFromFocusedComposer(t *testing.T) {
	st, _, tt := newThreadLinkTester(t)
	st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: "sidebar.toggle", Keys: "Cmd+I"}}
	st.OpenOrFocusThread("cap-1")
	tt.Frame()
	st.OpenOrFocusThread("th-3")
	tt.Frame()
	route := func() string {
		r := st.ActiveRoute()
		if r.Kind != state.RouteThread {
			return ""
		}
		return r.ID
	}
	focus := func() {
		t.Helper()
		if err := tt.Click(composerPlaceholder); err != nil {
			t.Fatalf("focus composer: %v; texts=%q", err, tt.Texts())
		}
	}
	focus()
	tt.Type("draft")
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	if got := route(); got != "cap-1" {
		t.Fatalf("Cmd+[ from the composer: route %q, want cap-1", got)
	}
	focus()
	tt.Key(ui.Cmd, ui.KeyBracketRight)
	if got := route(); got != "th-3" {
		t.Fatalf("Cmd+] from the composer: route %q, want th-3", got)
	}
	focus()
	open := st.Sidebar.Open
	tt.Key(ui.Cmd, ui.KeyI)
	if st.Sidebar.Open == open {
		t.Fatal("rebound Cmd+I from the composer didn't toggle the sidebar")
	}
}

// A binding on a key that types, with no Cmd, Ctrl or Super, would take
// the key from every text field (on macOS a key a shortcut takes types
// nothing): such a rebind is ignored for the action's default. Keys that
// type nothing may go bare, and Alt+letter types only on a Mac.
func TestTypingKeyRebindsAreIgnored(t *testing.T) {
	mac := state.ShortcutKeysMac
	t.Cleanup(func() { state.ShortcutKeysMac = mac })
	resolve := func(keys string) (ui.Modifiers, ui.Key, bool) {
		st := seedTestState()
		st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: "sidebar.toggle", Keys: keys}}
		return shell.ResolveShortcut(st, "sidebar.toggle")
	}
	state.ShortcutKeysMac = true
	for _, keys := range []string{"K", "Shift+K", "Alt+K", "⇧⌥1", "Space", "Shift+/"} {
		if mods, key, ok := resolve(keys); !ok || mods != ui.Cmd || key != ui.KeyB {
			t.Errorf("mac: rebind %q resolved to %v+%v (%v), want the default Cmd+B", keys, mods, key, ok)
		}
	}
	for _, tc := range []struct {
		keys string
		mods ui.Modifiers
		key  ui.Key
	}{
		{"F5", 0, ui.KeyF5}, {"Escape", 0, ui.KeyEscape}, {"Ctrl+K", ui.Ctrl, ui.KeyK},
		{"Super+K", ui.Super, ui.KeyK}, {"Cmd+K", ui.Cmd, ui.KeyK},
	} {
		if mods, key, ok := resolve(tc.keys); !ok || mods != tc.mods || key != tc.key {
			t.Errorf("mac: rebind %q resolved to %v+%v (%v)", tc.keys, mods, key, ok)
		}
	}
	state.ShortcutKeysMac = false
	if mods, key, ok := resolve("Alt+K"); !ok || mods != ui.Alt || key != ui.KeyK {
		t.Errorf("elsewhere: rebind Alt+K resolved to %v+%v (%v), want Alt+K", mods, key, ok)
	}
	if mods, key, ok := resolve("Shift+K"); !ok || mods != ui.Cmd || key != ui.KeyB {
		t.Errorf("elsewhere: rebind Shift+K resolved to %v+%v (%v), want the default", mods, key, ok)
	}
}
