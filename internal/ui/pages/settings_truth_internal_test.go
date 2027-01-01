package pages

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func openSettings(st *state.AppState, section string) {
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: section})
}

// "Saved" shows only when something was (153).
func TestSettingsSaySavedOnlyWhenTheyAre(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	openSettings(st, "profile")
	frames(tt)
	if err := tt.Focus("Local Developer"); err != nil {
		t.Fatal(err)
	}
	tt.Type("Ada")
	frames(tt)
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "Settings not saved" {
		t.Fatalf("toasts %+v", st.Toasts)
	}
}

// What couldn't be loaded isn't shown as nothing (155).
func TestSettingsSayWhatCouldNotBeLoaded(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Projects = []protocol.Project{{ID: "p", Name: "One", RootPath: "/one"}}
	for section, want := range map[string]string{"usage": "Couldn't load usage", "import": "Couldn't look for sessions: "} {
		openSettings(st, section)
		frames(tt)
		if !strings.Contains(strings.Join(tt.Texts(), "\n"), want) {
			t.Errorf("%s: %q", section, tt.Texts())
		}
	}
	ss := &pg.Settings.projectSettingsState
	ss.fetchEnvVars(st, "p", true)
	ss.fetchWorktrees(st, "p", true)
	for _, list := range []string{"env p", "worktrees p"} {
		if got := ss.listEmpty(list, "none", "failed: ")(); got != "failed: "+errNo.Error() {
			t.Errorf("%s: %q", list, got)
		}
	}
}

// An import may take its time (156).
func TestImportMayTakeItsTime(t *testing.T) {
	bk := newDeadlineBackend()
	st, pg, tt := newHookEnv(t, nil)
	st.Backend = bk
	openSettings(st, "import")
	frames(tt)
	pg.Settings.ImportSelected.Add("c")
	frames(tt)
	label := ""
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Import ") && strings.Contains(a.Name, "1") {
			label = a.Name
		}
	}
	if err := tt.Click(label); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	if got := bk.left[protocol.MethodImportRun]; got < 10*time.Minute {
		t.Fatalf("an import has %s", got)
	}
}

// A small code font size shows as it was chosen (154).
func TestSmallCodeFontSizeShows(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	st.Preferences.CodeFontSize = 11
	openSettings(st, "appearance")
	frames(tt)
	if !slices.Contains(tt.Texts(), "11") {
		t.Fatalf("the size shows as %q", tt.Texts())
	}
}

// A sandbox and a paired machine go only after a yes (159).
func TestSandboxAndMachineGoOnlyAfterAYes(t *testing.T) {
	var called []string
	bk := &hookBackend{call: func(method string, _, _ any) error { called = append(called, method); return nil }}
	st, pg, _ := newHookEnv(t, bk)
	pg.removeMachine(st, state.MachineEntry{Name: "Box", HostID: "h", HubID: "hub", Transport: protocol.HostTransportDirect})
	if len(called) != 0 || st.Modal == nil {
		t.Fatalf("called %v, modal %+v", called, st.Modal)
	}
	st.Modal.OnConfirm()
	if !slices.Contains(called, protocol.MethodHostRemove) {
		t.Fatalf("called %v after a yes", called)
	}
}

func TestDockerStopShowsProgressUntilTheHubAnswers(t *testing.T) {
	bk := &hookBackend{}
	st := state.NewAppState(bk)
	sb := protocol.SandboxInstance{ID: "box", Name: "Local", ProviderID: protocol.SandboxProviderDocker, State: "running"}
	st.Sandboxes = []protocol.SandboxInstance{sb}
	pg := NewPages()
	tt := ui.NewTester(func() {
		pg.renderManagedSandboxesCard(st, func() string { return "" }, pagePalette(st))
	}, 800, 500)
	defer tt.Close()
	frames(tt)

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		bk.call = func(method string, _, _ any) error {
			if method != protocol.MethodSandboxStop {
				return errNo
			}
			<-release
			return errNo
		}
		st.AttachWindow(&mygo.Window{})
		if err := tt.Click("Stop Local"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		frames(tt)
		if _, ok := tt.Find("Stop Local"); ok || !tt.HasText("Stopping…") {
			t.Errorf("while stopping: %q", tt.Texts())
		}
		st.AttachWindow(nil) // Apply the failed answer headlessly.
		close(release)
		synctest.Wait()
	})
	frames(tt)
	if _, ok := tt.Find("Stop Local"); !ok || tt.HasText("Stopping…") {
		t.Fatalf("after a failed stop: %q", tt.Texts())
	}

	hub := newDeadlineBackend()
	st.Backend = hub
	if err := tt.Click("Stop Local"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if got := hub.left[protocol.MethodSandboxStop]; got < protocol.DockerSandboxStopTimeout-time.Second {
		t.Errorf("Docker stop has only %s", got)
	}
	if tt.HasText("Stopping…") || st.Sandboxes[0].State != "stopped" {
		t.Fatalf("after retry: %q, %+v", tt.Texts(), st.Sandboxes)
	}
}

// The theme saved before is there to be changed and chosen again (192).
func TestSavedThemeIsThereAgain(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.CustomThemes = []protocol.CustomTheme{{ID: "custom-sea", Name: "Sea", Appearance: "light", Tokens: map[string]string{"accent": "#112233", "surface": "#445566"}}}
	openSettings(st, "appearance")
	frames(tt)
	ss := pg.Settings
	if ss.CustomThemeName.Peek() != "Sea" || ss.CustomThemeAccent.Peek() != "#112233" || ss.CustomThemeSurface.Peek() != "#445566" || ss.CustomThemeMode.Peek() != 0 {
		t.Fatalf("the form shows %q %s", ss.CustomThemeName.Peek(), ss.CustomThemeAccent.Peek())
	}
}

// Keys that another shortcut has already are said to be taken (193).
func TestKeysOfAnotherShortcutAreSaidToBeTaken(t *testing.T) {
	st := state.NewAppState(nil)
	if got := shortcutAlsoOf(st, "thread.new"); got != "" {
		t.Fatalf("New Thread shares its keys with %q", got)
	}
	st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: "thread.new", Keys: "Cmd+K"}}
	if got := shortcutAlsoOf(st, "thread.new"); got == "" {
		t.Fatal("nobody says that the palette has these keys")
	}
}

// Saving Boat's settings keeps the organization that pays (151), and an
// address that was only tried isn't a saved one (157).
func TestSandboxProviderSettingsStay(t *testing.T) {
	valid := true
	bk := &hookBackend{call: func(method string, _, result any) error {
		switch method {
		case protocol.MethodSandboxTestCredentials:
			*result.(*protocol.SandboxCredentialStatus) = protocol.SandboxCredentialStatus{Configured: true, Valid: &valid}
			return nil
		}
		return errNo
	}}
	st, pg, tt := newHookEnv(t, bk)
	tt.Resize(1440, 1400) // the providers are far down the page
	docker := defaultSandboxProviderMeta(protocol.SandboxProviderDocker)
	boat := defaultSandboxProviderMeta(protocol.SandboxProviderBoat)
	boat.Credentials = protocol.SandboxCredentialStatus{Configured: true, AuthMethod: "oauth", Org: "acme"}
	st.SandboxProviders = []protocol.SandboxProviderInfo{boat, docker}
	openSettings(st, "devices")
	pg.Settings.ExpandedSandboxProvider.Set(protocol.SandboxProviderDocker)
	pg.Settings.draftForSandboxProvider(protocol.SandboxProviderDocker, "").BaseURL.Set("/tmp/other.sock")
	frames(tt)
	tt.Scroll(ui.Point{X: 900, Y: 600}, 0, 300) // The card is below the hub's settings.
	frames(tt)
	if err := tt.Click("Test " + docker.Name); err != nil {
		t.Fatal(err)
	}
	if sandboxCredStatus(st, protocol.SandboxProviderDocker).Configured {
		t.Fatal("an address that was only tried counts as saved")
	}
	if sandboxCredStatus(st, protocol.SandboxProviderBoat).Org != "acme" {
		t.Fatal("the organization is gone")
	}
}

// A key that the provider refuses isn't configured, and one that nobody checked says so.
func TestSavedSandboxKeySaysWhetherItWorks(t *testing.T) {
	for _, tt := range []struct {
		name, toast, text string
		answer            protocol.SandboxCredentialStatus
		err               error
		configured        bool
	}{
		{"good", "Credentials saved", "InstaBox", protocol.SandboxCredentialStatus{Configured: true}, nil, true},
		{"refused", "Save key failed", "InstaBox refused it", protocol.SandboxCredentialStatus{}, errors.New("InstaBox refused it"), false},
		{"no connection", "InstaBox saved, but not checked", "Not checked", protocol.SandboxCredentialStatus{Configured: true, Error: "Not checked"}, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, pg, ut := newHookEnv(t, &hookBackend{call: func(method string, _, result any) error {
				if method != protocol.MethodSandboxSetCredentials {
					return errNo
				}
				*result.(*protocol.SandboxCredentialStatus) = tt.answer
				return tt.err
			}})
			ut.Resize(1440, 1400)
			id := protocol.SandboxProviderInstaBox
			st.SandboxProviders = []protocol.SandboxProviderInfo{defaultSandboxProviderMeta(id)}
			openSettings(st, "devices")
			pg.Settings.ExpandedSandboxProvider.Set(id)
			key := pg.Settings.draftForSandboxProvider(id, "").APIKey
			key.Set("ibk_1")
			frames(ut)
			ut.Scroll(ui.Point{X: 900, Y: 600}, 0, 300)
			frames(ut)
			if err := ut.Click("Save Key InstaBox"); err != nil {
				t.Fatal(err)
			}
			frames(ut)
			if len(st.Toasts) != 1 || st.Toasts[0].Title != tt.toast || st.Toasts[0].Body != tt.text {
				t.Errorf("toasts: %+v", st.Toasts)
			}
			if got := sandboxCredStatus(st, id).Configured; got != tt.configured || ut.HasText("Configured") != tt.configured {
				t.Errorf("configured: %v, texts %q", got, ut.Texts())
			}
			if kept := key.Peek() != ""; kept == tt.configured {
				t.Errorf("the typed key is there: %v", kept)
			}
		})
	}
}

// The limit on crew VMs starts at 20 and changes with a click.
func TestCrewVMLimitIsSaved(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	openSettings(st, "devices")
	frames(tt)
	if !tt.HasText("Crew VM limit") || st.Preferences.EffectiveCrewVMLimit() != 20 {
		t.Fatalf("limit %d, texts %q", st.Preferences.EffectiveCrewVMLimit(), tt.Texts())
	}
	if err := tt.Click("40"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if st.Preferences.CrewVMLimit != 40 {
		t.Fatalf("limit = %d after a click on 40", st.Preferences.CrewVMLimit)
	}
}

func TestNewCrewMachinesAreSaved(t *testing.T) {
	var patches []string
	var refusal error
	st, _, tt := newHookEnv(t, &hookBackend{call: func(method string, params, _ any) error {
		if p, ok := params.(protocol.SettingsUpdateParams); ok && method == protocol.MethodSettingsUpdate {
			patches = append(patches, string(p.Patch))
			return refusal
		}
		return nil
	}})
	openSettings(st, "devices")
	frames(tt)
	if tt.HasText("New crew machines") {
		t.Fatal("offered by a hub that doesn't know it")
	}
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: []string{protocol.CapabilityCrewSandboxProvider}}
	st.Touch(state.DomainData)
	frames(tt)
	for _, c := range []struct{ label, want string }{{"InstaBox", "instabox"}, {"Automatic", ""}} {
		if err := tt.Click(c.label); err != nil {
			t.Fatal(err)
		}
		frames(tt)
		if got := string(st.Preferences.CrewSandboxProvider); got != c.want {
			t.Errorf("%s chose %q", c.label, got)
		}
		if n := len(patches); n == 0 || !strings.Contains(patches[n-1], `{"crewSandboxProvider":"`+c.want+`"}`) {
			t.Errorf("%s sent %q", c.label, patches)
		}
	}
	refusal = errNo
	if err := tt.Click("InstaBox"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if st.Preferences.CrewSandboxProvider != "" || !tt.Checked("Automatic") || tt.Checked("InstaBox") {
		t.Errorf("a refused save shows as done: %q", st.Preferences.CrewSandboxProvider)
	}
}

func TestProfileKeepsTypingDuringSave(t *testing.T) {
	for _, tc := range []struct{ during, saved, draft string }{
		{"typed the previous name again", "Sent", "Old"},
		{"another window changed the name", "Newer", "Sent"},
	} {
		t.Run(tc.during, func(t *testing.T) {
			hub := &hookBackend{}
			st, pg, tt := newHookEnv(t, hub)
			st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Old"}, 0)
			openSettings(st, "profile")
			frames(tt)
			name := &pg.Settings.userName
			name.Set("Sent")
			hub.call = func(method string, _, _ any) error {
				if method != protocol.MethodSettingsUpdate {
					return errNo
				}
				if st.Preferences.UserName != "Old" {
					t.Error("the name changed before the hub accepted it")
				}
				if tc.saved == "Newer" {
					st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Newer"}, st.PreferencesSeq())
				} else {
					name.Set("Old")
				}
				return nil
			}
			if err := tt.Click("Save"); err != nil {
				t.Fatal(err)
			}
			frames(tt)
			if st.Preferences.UserName != tc.saved || name.Peek() != tc.draft || !tt.HasText("Unsaved changes") {
				t.Fatalf("saved %q, draft %q", st.Preferences.UserName, name.Peek())
			}
		})
	}
}

type queuedProfileHub struct {
	*hookBackend
	first     chan struct{}
	refreshes int
}

func (h *queuedProfileHub) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	<-h.first
	return prefs, nil
}

func (h *queuedProfileHub) RefreshPreferences() { h.refreshes++ }

func TestProfileKeepsRetypedFieldsThroughQueuedSaveAndRefresh(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Ada", UserEmail: "ada@example.org"}, 0)
	openSettings(st, "profile")
	frames(tt)
	replace := func(t *testing.T, field, value string) {
		t.Helper()
		if err := tt.Focus(field); err != nil {
			t.Fatal(err)
		}
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(value)
		frames(tt)
	}
	replace(t, "Local Developer", "Grace")
	replace(t, "dev@localhost", "grace@example.org")
	synctest.Test(t, func(t *testing.T) {
		hub := &queuedProfileHub{hookBackend: &hookBackend{}, first: make(chan struct{})}
		st.Backend = hub
		var patch string
		hub.call = func(method string, params, _ any) error {
			if method != protocol.MethodSettingsUpdate {
				return errNo
			}
			patch = string(params.(protocol.SettingsUpdateParams).Patch)
			return nil
		}
		st.AttachWindow(&mygo.Window{}) // queue both saves
		st.Preferences.GitSign = true
		st.SavePreferences(st.Preferences)
		synctest.Wait()
		if err := tt.Click("Save"); err != nil {
			t.Fatal(err)
		}
		replace(t, "Local Developer", "Ada")
		st.AttachWindow(nil) // apply answers headlessly in queue order
		close(hub.first)
		synctest.Wait()
		if patch != `{"userEmail":"grace@example.org","userName":"Grace"}` || hub.refreshes != 1 || st.Preferences.UserName != "Ada" {
			t.Fatalf("patch %s, refreshes %d, name %q", patch, hub.refreshes, st.Preferences.UserName)
		}
	})
	// The name changed before the answer, the email just after it, while
	// both cached preferences still look like the newly typed text.
	replace(t, "dev@localhost", "ada@example.org")
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Grace", UserEmail: "grace@example.org", GitSign: true}, st.PreferencesSeq())
	frames(tt)
	for label, want := range map[string]string{"Local Developer": "Ada", "dev@localhost": "ada@example.org"} {
		if field, ok := tt.AccessByRole(ui.RoleTextField, label); !ok || field.Value != want || !tt.HasText("Unsaved changes") {
			t.Errorf("after refresh got %q, want unsaved %q", field.Value, want)
		}
	}
}
