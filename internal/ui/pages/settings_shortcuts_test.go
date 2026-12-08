package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Settings sets only the bindings the app takes (#170): a key that types
// text, with no Cmd, Ctrl or Super (Alt+letter on a Mac too), is refused
// with a toast and not saved, the row keeping the binding in force.
func TestSettingsRefusesTypingKeyRebinds(t *testing.T) {
	mac := shell.ShortcutKeysMac
	t.Cleanup(func() { shell.ShortcutKeysMac = mac })
	for _, tc := range []struct {
		keys   string
		mac    bool
		refuse bool
	}{
		{"K", true, true},
		{"Alt+K", true, true},
		{"Cmd+K", true, false},
		{"Ctrl+K", true, false},
		{"Alt+K", false, false},
	} {
		shell.ShortcutKeysMac = tc.mac
		st := state.NewAppState(nil)
		pg := NewPages()
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
			pg.RenderSettings(st, "shortcuts")
		}, 1024, 900)
		if err := tt.Click("Search shortcuts..."); err != nil {
			t.Fatalf("search: %v", err)
		}
		tt.Type("Toggle Left Sidebar")
		if err := tt.Click("Rebind"); err != nil {
			t.Fatalf("rebind: %v; texts=%q", err, tt.Texts())
		}
		if err := tt.Click("Keys for Toggle Left Sidebar"); err != nil {
			t.Fatalf("keys field: %v; texts=%q", err, tt.Texts())
		}
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(tc.keys)
		if err := tt.Click("Set"); err != nil {
			t.Fatalf("set: %v", err)
		}
		saved := ""
		for _, sc := range st.Preferences.Shortcuts {
			if sc.Action == "sidebar.toggle" {
				saved = sc.Keys
			}
		}
		toasted := false
		for _, to := range st.Toasts {
			toasted = toasted || to.Kind == state.ToastError
		}
		if tc.refuse && (saved == tc.keys || !toasted) {
			t.Errorf("mac %v: %q saved as %q, error toast %v; want refused with a toast", tc.mac, tc.keys, saved, toasted)
		}
		if !tc.refuse && (saved != tc.keys || toasted) {
			t.Errorf("mac %v: %q saved as %q, error toast %v; want it set", tc.mac, tc.keys, saved, toasted)
		}
	}
}
