package pages_test

import (
	"errors"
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
	checkPatch := func(wantPatch string) {
		t.Helper()
		calls := hub.callsFor(protocol.MethodSettingsUpdate)
		if len(calls) == 0 {
			t.Fatal("no settings patch sent")
		}
		if got := string(calls[len(calls)-1].Params.(protocol.SettingsUpdateParams).Patch); got != wantPatch {
			t.Errorf("sent %s, want %s", got, wantPatch)
		}
		if got := texts(st.Preferences); got != want {
			t.Errorf("preferences %q, want %q", got, want)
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
	if got := texts(lastSavedPrefs(t, hub)); got != want {
		t.Errorf("sandbox switch sent %q, want %q", got, want)
	}

	// The hub changes a visible field as well as fields on other pages.
	remote := st.Preferences
	remote.GlobalInstructions, remote.UserName, remote.IssuePrefix = "From hub", "Grace", "HUB"
	st.ApplyHubPreferences(remote, st.PreferencesSeq())
	tt.Frame()
	want = texts(remote)
	save := func(section, field, draft, patch string) {
		t.Helper()
		open(section)
		if a, ok := tt.AccessByRole(ui.RoleTextField, field); !ok || a.Value != draft {
			t.Fatalf("%s shows %q, want %q", field, a.Value, draft)
		}
		click(t, tt, "Save")
		checkPatch(patch)
		if tt.HasText("Unsaved changes") {
			t.Errorf("%s still marked unsaved", section)
		}
	}
	want[1], want[2] = "Ada", "ada@example.org"
	save("profile", "Local Developer", want[1], `{"userEmail":"ada@example.org","userName":"Ada"}`)
	want[3] = "DEV"
	save("issue-states", "CAP", " dev ", `{"issuePrefix":"DEV"}`)
	want[0] = "  Keep the spaces.  "
	save("instructions", "Global instructions", want[0], `{"globalInstructions":"  Keep the spaces.  "}`)
	open("appearance")
	if err := tt.Focus("Background image path"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	want[4] = "/images/sky.png"
	checkPatch(`{"backgroundImage":"/images/sky.png"}`)
	click(t, tt, "Clear")
	want[4] = ""
	checkPatch(`{"backgroundImage":""}`)
	if len(hub.updateSettings) != 1 {
		t.Errorf("got %d full saves, want only the sandbox switch", len(hub.updateSettings))
	}
	assertReactiveHygiene(t, tt)
}

func TestRefusedSettingsTextStaysInItsDraft(t *testing.T) {
	for _, tc := range []struct{ section, field, text, patch string }{
		{"instructions", "Global instructions", "Keep this.", `{"globalInstructions":"Keep this."}`},
		{"profile", "Local Developer", "Ada", `{"userName":"Ada"}`},
		{"profile", "dev@localhost", "ada@example.org", `{"userEmail":"ada@example.org"}`},
		{"issue-states", "CAP", " dev ", `{"issuePrefix":"DEV"}`},
		{"appearance", "Background image path", "/sky.png", `{"backgroundImage":"/sky.png"}`},
	} {
		t.Run(tc.field, func(t *testing.T) {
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
			submit := func() {
				if tc.section == "appearance" {
					if err := tt.Focus(tc.field); err != nil {
						t.Fatal(err)
					}
					tt.Key(0, ui.KeyEnter)
					tt.Frame()
				} else {
					click(t, tt, "Save")
				}
			}
			open(tc.section)
			if err := tt.Focus(tc.field); err != nil {
				t.Fatal(err)
			}
			tt.Type(tc.text)
			tt.Frame()
			hub.updateSettingsErr = errors.New("refused")
			submit()
			if !tt.HasText("Unsaved changes") || !hasToast(st, state.ToastError, "Settings not saved") {
				t.Error("the refused edit was not marked unsaved")
			}
			hub.updateSettingsErr = nil
			open("git")
			sign, ok := tt.AccessByRole(ui.RoleSwitch, "Sign commits (GPG / SSH)")
			if !ok {
				t.Fatal("no signing switch")
			}
			tt.ClickAt(sign.Bounds.Center())
			tt.Frame()
			if p := lastSavedPrefs(t, hub); !p.GitSign || p.GlobalInstructions != "" || p.UserName != "" || p.UserEmail != "" || p.IssuePrefix != "" || p.BackgroundImage != "" {
				t.Fatal("signing did not save independently of the refused text")
			}
			open(tc.section)
			if a, ok := tt.AccessByRole(ui.RoleTextField, tc.field); !ok || a.Value != tc.text || !tt.HasText("Unsaved changes") {
				t.Fatalf("draft after refusal is %q, want unsaved %q", a.Value, tc.text)
			}
			submit()
			calls := hub.callsFor(protocol.MethodSettingsUpdate)
			if len(calls) != 2 || tt.HasText("Unsaved changes") {
				t.Fatalf("got %d patch calls, want a refusal and a successful retry", len(calls))
			}
			for _, c := range calls {
				if got := string(c.Params.(protocol.SettingsUpdateParams).Patch); got != tc.patch {
					t.Errorf("sent %s, want %s", got, tc.patch)
				}
			}
		})
	}
}
