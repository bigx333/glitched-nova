package state_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestSubmitAndNextShortcutResolves(t *testing.T) {
	resolve := func(keys string) (ui.Modifiers, ui.Key, bool) {
		st := state.NewAppState(nil)
		if keys != "" {
			st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: state.ActionComposerSubmitAndNext, Keys: keys}}
		}
		return state.ResolveShortcut(st, state.ActionComposerSubmitAndNext)
	}
	for _, tc := range []struct {
		name, keys string
		mods       ui.Modifiers
		key        ui.Key
	}{
		{"default", "", ui.Cmd, ui.KeyEnter},
		{"rebound to Cmd+Shift+Enter", "Cmd+Shift+Enter", ui.Cmd | ui.Shift, ui.KeyEnter},
		{"rebound to Cmd+Shift+S", "Cmd+Shift+S", ui.Cmd | ui.Shift, ui.KeyS},
		{"rebound to Alt+Enter", "Alt+Enter", ui.Alt, ui.KeyEnter},
		{"rebound to F5", "F5", 0, ui.KeyF5},
		{"unparseable falls back", "Cmd+Foo", ui.Cmd, ui.KeyEnter},
		{"typing key falls back", "Shift+S", ui.Cmd, ui.KeyEnter},
		{"bare Escape falls back", "Escape", ui.Cmd, ui.KeyEnter},
		{"bare Enter falls back", "Enter", ui.Cmd, ui.KeyEnter},
		{"Shift+Enter falls back", "Shift+Enter", ui.Cmd, ui.KeyEnter},
		{"bare Tab falls back", "Tab", ui.Cmd, ui.KeyEnter},
	} {
		if mods, key, ok := resolve(tc.keys); !ok || mods != tc.mods || key != tc.key {
			t.Errorf("%s: resolved %v+%v (%v), want %v+%v", tc.name, mods, key, ok, tc.mods, tc.key)
		}
	}
	if mods, key, ok := state.ResolveShortcut(nil, state.ActionComposerSubmitAndNext); !ok || mods != ui.Cmd || key != ui.KeyEnter {
		t.Errorf("nil state: resolved %v+%v (%v), want the default", mods, key, ok)
	}
}

func TestFormatShortcut(t *testing.T) {
	type tc struct {
		mods ui.Modifiers
		key  ui.Key
		want string
	}
	var cases []tc
	if ui.Cmd == ui.Super {
		cases = []tc{
			{ui.Cmd, ui.KeyEnter, "⌘+Enter"},
			{ui.Cmd | ui.Shift, ui.KeyEnter, "⌘+Shift+Enter"},
			{ui.Ctrl, ui.KeyEnter, "Ctrl+Enter"},
			{ui.Alt, ui.KeyEnter, "Option+Enter"},
			{ui.Cmd | ui.Shift, ui.KeyS, "⌘+Shift+S"},
		}
	} else {
		cases = []tc{
			{ui.Cmd, ui.KeyEnter, "Ctrl+Enter"},
			{ui.Cmd | ui.Shift, ui.KeyEnter, "Ctrl+Shift+Enter"},
			{ui.Super, ui.KeyEnter, "Super+Enter"},
			{ui.Alt, ui.KeyEnter, "Alt+Enter"},
			{ui.Cmd | ui.Shift, ui.KeyS, "Ctrl+Shift+S"},
		}
	}
	cases = append(cases,
		tc{0, ui.KeyF5, "F5"},
		tc{0, ui.Key7, "7"},
		tc{0, ui.KeyBackslash, "\\"},
		tc{0, ui.KeyBracketLeft, "["},
		tc{0, ui.KeyComma, ","},
		tc{0, ui.KeyEscape, "Esc"},
		tc{0, ui.KeySpace, "Space"},
	)
	for _, c := range cases {
		if got := state.FormatShortcut(c.mods, c.key); got != c.want {
			t.Errorf("FormatShortcut(%v, %v) = %q, want %q", c.mods, c.key, got, c.want)
		}
	}
}
