package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestNewCaptainLeadsToSandboxSetup(t *testing.T) {
	const note = "Captains run in a cloud or Docker sandbox, and none is set up yet."
	mb := &captainCreateMockBackend{}
	st := seedTestState()
	st.Backend = mb
	st.Projects = []protocol.Project{{ID: "proj-1", Name: "app", RootPath: "/app", RepoIdentity: "https://github.com/acme/app.git", DefaultBranch: "main"}, {ID: "proj-2", Name: "site", RootPath: "/site", RepoIdentity: "https://github.com/acme/site.git", DefaultBranch: "main"}}
	st.SandboxProviders = nil
	st.OpenNewCaptainModal()
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 820)
	t.Cleanup(tt.Close)
	launchDisabled := func(want bool) {
		t.Helper()
		if b, ok := tt.AccessByRole(ui.RoleButton, "Launch Captain"); !ok || b.Disabled != want {
			t.Fatalf("Launch Captain = %+v, want disabled = %v", b, want)
		}
	}
	launchDisabled(true)
	if tt.HasText(note) {
		t.Fatal("says that nothing is set up before the providers are known")
	}

	setUp := func(ready bool) {
		st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderDocker, Credentials: protocol.SandboxCredentialStatus{Configured: ready}}}
		st.Touch(state.DomainData)
		tt.Frame()
		tt.Frame()
	}
	setUp(false)
	launchDisabled(true)
	if !tt.HasText(note) {
		t.Fatalf("no word about the setup; texts=%q", tt.Texts())
	}
	if err := tt.Click("Set up a sandbox"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if r := st.ActiveRoute(); st.ShowNewCaptainModal || r.Kind != state.RouteSettings || r.Section != "devices" {
		t.Fatalf("open = %v, route = %+v", st.ShowNewCaptainModal, r)
	}

	// Set up while the window is open. The chosen project stays.
	st.OpenNewCaptainModal()
	tt.Frame()
	if err := tt.Click("Project: app"); err != nil {
		t.Fatal(err)
	}
	if err := choosePopoverMenuItem(tt, "site"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	setUp(true)
	launchDisabled(false)
	if err := tt.Click("Launch Captain"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := mb.launchedCaptains(); len(got) != 1 || got[0].HostID != "cloud:docker" || got[0].ProjectID != "proj-2" {
		t.Fatalf("launched %+v", got)
	}
}
