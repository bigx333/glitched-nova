package pages

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

// A port that is no number isn't taken for the usual one (190).
func TestPortThatIsNoNumberIsRefused(t *testing.T) {
	added := 0
	bk := &hookBackend{call: func(method string, _, _ any) error {
		if method == protocol.MethodHostAdd {
			added++
		}
		return nil
	}}
	st, pg, _ := newHookEnv(t, bk)
	pg.Settings.MachineDraftSSHTarget.Set("ada@box")
	pg.Settings.MachineDraftSSHPort.Set("22o2")
	pg.addSSHMachine(st)
	if added != 0 || !strings.Contains(lastToast(st).Title, "22o2") {
		t.Fatalf("added %d, toast %+v", added, lastToast(st))
	}
	pg.Settings.MachineDraftSSHPort.Set("2202")
	pg.addSSHMachine(st)
	if added != 1 {
		t.Fatal("a machine with a port isn't added")
	}
}

// The form connects what it added. If that fails, the machine stays, with the reason.
func TestAddedSSHMachineIsConnected(t *testing.T) {
	for _, away := range []error{nil, errors.New("Nova doesn't answer there")} {
		bk := &hookBackend{call: func(method string, _, out any) error {
			host := protocol.Host{ID: "host_1", Name: "box", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH, Status: protocol.HostStatusOffline, Enabled: true}
			if method == protocol.MethodHostConnect {
				if away != nil {
					return away
				}
				host.Status = protocol.HostStatusOnline
			}
			if h, ok := out.(*protocol.Host); ok {
				*h = host
			}
			return nil
		}}
		st, pg, _ := newHookEnv(t, bk)
		pg.Settings.MachineDraftSSHTarget.Set("ada@box")
		pg.addSSHMachine(st)
		h, ok := st.HostByID("host_1")
		if !ok || away == nil && h.Status != protocol.HostStatusOnline || away != nil && (h.Status != protocol.HostStatusError || h.LastError != away.Error()) {
			t.Fatalf("with %v, the list has %+v", away, h)
		}
		if toast := lastToast(st); (away != nil) != strings.Contains(toast.Title, "isn't connected") {
			t.Errorf("with %v, the toast is %+v", away, toast)
		}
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
