package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Settings sets only the bindings the app takes (#170): a key that types
// text, with no Cmd, Ctrl or Super (Alt+letter on a Mac too), is refused
// with a toast and not saved, the row keeping the binding in force.
func TestSettingsRefusesTypingKeyRebinds(t *testing.T) {
	mac := state.ShortcutKeysMac
	t.Cleanup(func() { state.ShortcutKeysMac = mac })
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
		state.ShortcutKeysMac = tc.mac
		st := state.NewAppState(savingHub{}) // without one, "not saved" is an error too
		pg := NewPages()
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
			pg.RenderSettings(st, "shortcuts")
		}, 1024, 900)
		t.Cleanup(tt.Close)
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

// Keys that are no key combination are refused too, not saved and drawn
// as a binding the app ignores (#170).
func TestSettingsRefusesUnparseableRebinds(t *testing.T) {
	for _, keys := range []string{"Cmd+Foo", "Hyper+K"} {
		st := state.NewAppState(nil)
		pg := NewPages()
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
			pg.RenderSettings(st, "shortcuts")
		}, 1024, 900)
		t.Cleanup(tt.Close)
		if err := tt.Click("Search shortcuts..."); err != nil {
			t.Fatalf("search: %v", err)
		}
		tt.Type("Toggle Left Sidebar")
		if err := tt.Click("Rebind"); err != nil {
			t.Fatalf("rebind: %v", err)
		}
		if err := tt.Click("Keys for Toggle Left Sidebar"); err != nil {
			t.Fatalf("keys field: %v", err)
		}
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(keys)
		if err := tt.Click("Set"); err != nil {
			t.Fatalf("set: %v", err)
		}
		for _, sc := range st.Preferences.Shortcuts {
			if sc.Action == "sidebar.toggle" && sc.Keys == keys {
				t.Errorf("%q saved", keys)
			}
		}
		toasted := false
		for _, to := range st.Toasts {
			toasted = toasted || to.Kind == state.ToastError && strings.Contains(to.Body, "not a key combination")
		}
		if !toasted {
			t.Errorf("%q: no \"not a key combination\" toast: %+v", keys, st.Toasts)
		}
	}
}

// A binding saved before Settings refused it shows as what is in force,
// the action's default, with a note that the saved keys are ignored.
func TestSettingsShowsBindingInForce(t *testing.T) {
	mac := state.ShortcutKeysMac
	t.Cleanup(func() { state.ShortcutKeysMac = mac })
	state.ShortcutKeysMac = true
	st := state.NewAppState(nil)
	st.Preferences.Shortcuts = defaultShortcutsCatalog()
	for i, sc := range st.Preferences.Shortcuts {
		switch sc.Action {
		case "sidebar.toggle":
			st.Preferences.Shortcuts[i].Keys = "Alt+K"
		case "settings.open":
			st.Preferences.Shortcuts[i].Keys = "Cmd+Foo"
		case "thread.new":
			st.Preferences.Shortcuts[i].Keys = "Cmd+Shift+N"
		}
	}
	pg := NewPages()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "shortcuts")
	}, 1024, 2400)
	t.Cleanup(tt.Close)
	for _, want := range []string{
		"Toggle Left Sidebar: Cmd+B, Alt+K ignored",
		"Open Settings: Cmd+,, Cmd+Foo ignored",
		"New Thread: Cmd+Shift+N",
	} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("no row labeled %q; texts=%q", want, tt.Texts())
		}
	}
}

// Send & Next Thread shows in Settings, on fresh defaults and on a list
// saved before the action existed, and a rebind there saves it.
func TestSettingsRebindsSendAndNextThread(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved []protocol.ShortcutBinding
	}{
		{"fresh defaults", nil},
		{"older saved list", []protocol.ShortcutBinding{
			{Action: "sidebar.toggle", Keys: "Cmd+Shift+L", Category: "Navigation", Label: "Toggle Left Sidebar"},
			{Action: "request.allow", Keys: "Cmd+Enter", Category: "Approvals", Label: "Allow Pending Request"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			st.Preferences.Shortcuts = tc.saved
			pg := NewPages()
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
				pg.RenderSettings(st, "shortcuts")
			}, 1024, 900)
			t.Cleanup(tt.Close)
			if err := tt.Click("Search shortcuts..."); err != nil {
				t.Fatalf("search: %v", err)
			}
			tt.Type("Send & Next Thread")
			if _, ok := tt.Find("Send & Next Thread: Cmd+Enter"); !ok {
				t.Fatalf("no Send & Next Thread row; texts=%q", tt.Texts())
			}
			if err := tt.Click("Rebind"); err != nil {
				t.Fatalf("rebind: %v; texts=%q", err, tt.Texts())
			}
			if err := tt.Click("Keys for Send & Next Thread"); err != nil {
				t.Fatalf("keys field: %v", err)
			}
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type("Cmd+Shift+Enter")
			if err := tt.Click("Set"); err != nil {
				t.Fatalf("set: %v", err)
			}
			saved := ""
			for _, sc := range st.Preferences.Shortcuts {
				if sc.Action == state.ActionComposerSubmitAndNext {
					saved = sc.Keys
				}
			}
			if saved != "Cmd+Shift+Enter" {
				t.Fatalf("saved %q for %s, want Cmd+Shift+Enter; prefs=%+v", saved, state.ActionComposerSubmitAndNext, st.Preferences.Shortcuts)
			}
			if mods, key, ok := state.ResolveShortcut(st, state.ActionComposerSubmitAndNext); !ok || mods != ui.Cmd|ui.Shift || key != ui.KeyEnter {
				t.Fatalf("resolved %v+%v (%v), want Cmd+Shift+Enter", mods, key, ok)
			}
			if tc.name == "older saved list" {
				sidebarKeys := ""
				for _, sc := range st.Preferences.Shortcuts {
					if sc.Action == "sidebar.toggle" {
						sidebarKeys = sc.Keys
					}
				}
				if sidebarKeys != "Cmd+Shift+L" {
					t.Fatalf("older sidebar.toggle binding = %q, want Cmd+Shift+L", sidebarKeys)
				}
			}
		})
	}
}

func TestSettingsRefusesComposerReservedRebinds(t *testing.T) {
	for _, keys := range []string{"Escape", "Enter", "Shift+Enter", "Tab"} {
		t.Run(keys, func(t *testing.T) {
			st := state.NewAppState(nil)
			pg := NewPages()
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
				pg.RenderSettings(st, "shortcuts")
			}, 1024, 900)
			t.Cleanup(tt.Close)
			if err := tt.Click("Search shortcuts..."); err != nil {
				t.Fatalf("search: %v", err)
			}
			tt.Type("Send & Next Thread")
			if err := tt.Click("Rebind"); err != nil {
				t.Fatalf("rebind: %v", err)
			}
			if err := tt.Click("Keys for Send & Next Thread"); err != nil {
				t.Fatalf("keys field: %v", err)
			}
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type(keys)
			if err := tt.Click("Set"); err != nil {
				t.Fatalf("set: %v", err)
			}
			for _, sc := range st.Preferences.Shortcuts {
				if sc.Action == state.ActionComposerSubmitAndNext && sc.Keys == keys {
					t.Fatalf("reserved composer key %q was saved", keys)
				}
			}
			toasted := false
			for _, to := range st.Toasts {
				if to.Kind == state.ToastError && strings.Contains(to.Body, "reserved by the composer") {
					toasted = true
				}
			}
			if !toasted {
				t.Fatalf("%q: expected reserved-by-composer error toast, got %+v", keys, st.Toasts)
			}
		})
	}
}
