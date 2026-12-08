package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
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
