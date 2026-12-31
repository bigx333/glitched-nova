package pages_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestSettingsTextWaitsForItsOwnSave(t *testing.T) {
	hub := newRecordingBackend()
	st := seedPagesTestStateWithBackend(hub)
	st.ApplyHubPreferences(protocol.AppPreferences{BackgroundMode: theme.BgEffectImage}, 0)
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1800)
	t.Cleanup(tt.Close)
	open := func(section string) {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: section})
		tt.Frame()
	}
	typeIn := func(field, text string) {
		t.Helper()
		if err := tt.Focus(field); err != nil {
			t.Fatal(err)
		}
		tt.Type(text)
		tt.Frame()
		if !tt.HasText("Unsaved changes") {
			t.Errorf("%s doesn't show the edit", field)
		}
	}
	// Compare just the text fields. Other settings can change and be saved.
	texts := func(p protocol.AppPreferences) [5]string {
		return [5]string{p.GlobalInstructions, p.UserName, p.UserEmail, p.IssuePrefix, p.BackgroundImage}
	}
	want := texts(st.Preferences)
	check := func() {
		t.Helper()
		if got := texts(lastSavedPrefs(t, hub)); got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
	}

	open("profile")
	typeIn("Local Developer", "Ada")
	typeIn("dev@localhost", "ada@example.org")
	open("issue-states")
	typeIn("CAP", " dev ")
	open("appearance")
	typeIn("Background image path", "/images/sky.png")
	open("instructions")
	typeIn("Global instructions", "  Keep the spaces.  ")
	if got := texts(st.Preferences); got != want {
		t.Errorf("typing changed preferences to %q", got)
	}
	click(t, tt, "Also use instructions and prompts on sandboxes")
	check()

	// The hub changes a visible field as well as fields on other pages.
	remote := st.Preferences
	remote.GlobalInstructions, remote.UserName, remote.IssuePrefix = "From hub", "Grace", "HUB"
	st.ApplyHubPreferences(remote, st.PreferencesSeq())
	tt.Frame()
	want = texts(remote)
	save := func(section, field, draft string) {
		t.Helper()
		open(section)
		if a, ok := tt.AccessByRole(ui.RoleTextField, field); !ok || a.Value != draft {
			t.Fatalf("%s shows %q, want %q", field, a.Value, draft)
		}
		click(t, tt, "Save")
		check()
		if tt.HasText("Unsaved changes") {
			t.Errorf("%s still marked unsaved", section)
		}
	}
	want[1], want[2] = "Ada", "ada@example.org"
	save("profile", "Local Developer", want[1])
	want[3] = "DEV"
	save("issue-states", "CAP", " dev ")
	want[0] = "  Keep the spaces.  "
	save("instructions", "Global instructions", want[0])
	open("appearance")
	if err := tt.Focus("Background image path"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	want[4] = "/images/sky.png"
	check()
	assertReactiveHygiene(t, tt)
}
