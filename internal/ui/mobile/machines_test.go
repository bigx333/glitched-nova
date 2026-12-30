package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
)

// machinesPhone shows an item of the page with machines, or its list.
func machinesPhone(t *testing.T, id string) (*state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	st, sh, tt := navPhone(t)
	fillMachines(st)
	tt.Resize(390, 6000)
	sh.OpenMachines()
	tt.Frame()
	if id != "" {
		sh.openPage(machinesPage, id)
	}
	advanceFrames(tt, 300*time.Millisecond)
	return st, sh, tt
}

func TestMachinesFitThePhone(t *testing.T) {
	for _, tc := range []struct {
		id    string
		mode  int // of the form for a machine
		least int
	}{
		{"", 0, 15},
		{machineItem + "host:peer", 0, 4},
		{sandboxItem + "sbx", 0, 7},
		{newSandboxItem, 0, 7},
		{addMachineItem, 0, 13},
		{addMachineItem, 1, 12},
	} {
		_, sh, tt := machinesPhone(t, tc.id)
		ss := perHub(sh, pages.NewPages).Settings
		ss.AddMachineMode.Set(tc.mode)
		if tc.id == addMachineItem {
			foundPeers(perHub(sh, pages.NewPages))
		} else if tc.id == "" {
			ss.ExpandedSandboxProvider.Set(protocol.SandboxProviderDocker)
		}
		tt.Frame()
		if n := wantFits(t, tt, "machines "+tc.id); n < tc.least {
			t.Errorf("%q: only %d controls", tc.id, n)
		}
	}
}

func TestMoreOpensTheMachineAndTheSandbox(t *testing.T) {
	_, sh, tt := machinesPhone(t, "")
	for name, id := range map[string]string{
		"Workstation under the desk":  machineItem + "host:peer",
		"review-runner-for-the-phone": sandboxItem + "sbx",
	} {
		sh.OpenMachines()
		advanceFrames(tt, 300*time.Millisecond)
		tapByLabel(t, tt, "More for "+name)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.Page != (PageRef{machinesPage, id}) || !tt.HasText(name) {
			t.Errorf("%s led to %+v", name, sh.Page)
		}
	}
}

// What is deleted, here or elsewhere, takes its screen with it.
func TestRemovedMachineLeadsBack(t *testing.T) {
	st, sh, tt := machinesPhone(t, sandboxItem+"sbx")
	st.RemoveSandbox("sbx")
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{Key: machinesPage}) {
		t.Errorf("without the sandbox: %+v", sh.Page)
	}
	sh.openPage(machinesPage, machineItem+"host:peer")
	tt.Frame()
	st.Hosts = slices.DeleteFunc(st.Hosts, func(h protocol.Host) bool { return h.ID == "peer" })
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{Key: machinesPage}) {
		t.Errorf("without the machine: %+v", sh.Page)
	}

	fillMachines(st)
	sh.openPage(machinesPage, sandboxItem+"sbx")
	tt.Frame()
	sh.startNewThread(st)
	tt.Frame()
	st.RemoveSandbox("sbx")
	tt.Frame()
	sh.goBack(st)
	tt.Frame()
	if sh.Page != (PageRef{Key: machinesPage}) {
		t.Errorf("back from a chat after the sandbox went: %+v", sh.Page)
	}
}

// The machine becomes one of the hub's, not a hub of the phone.
func TestAddMachineAddsItToTheHub(t *testing.T) {
	st, sh, tt := machinesPhone(t, "")
	be := st.Backend.(*mockMobileBackend)
	tapByLabel(t, tt, "Add machine to this hub, Over Tailscale, by address or SSH. The phone stays on this hub.")
	advanceFrames(tt, 300*time.Millisecond)
	ss := perHub(sh, pages.NewPages).Settings
	ss.MachineDraftAddress.Set("https://new.tailnet:28480")
	ss.MachineDraftPairCode.Set("NOVA-AAAA-BBBB")
	tapByLabel(t, tt, "Test machine")
	tapByLabel(t, tt, "Add")
	advanceFrames(tt, 300*time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	var asked []string
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodHostTest || c.Method == protocol.MethodHostAdd {
			asked = append(asked, c.Method)
		}
	}
	if !slices.Equal(asked, []string{protocol.MethodHostTest, protocol.MethodHostAdd}) || sh.Page != (PageRef{Key: machinesPage}) {
		t.Errorf("asked the hub %v, on %+v", asked, sh.Page)
	}
}

func TestSandboxOpensAChatOnThePhone(t *testing.T) {
	st, sh, tt := machinesPhone(t, sandboxItem+"sbx")
	tapByLabel(t, tt, "Open Thread review-runner-for-the-phone")
	advanceFrames(tt, time.Second)
	if !sh.ComposingNew || tt.HasText("Snapshot") || sh.DraftHostID != state.CloudProviderHostID(protocol.SandboxProviderBoat) {
		t.Errorf("new chat %v on %q; texts %q", sh.ComposingNew, sh.DraftHostID, tt.Texts())
	}

	for i := range st.Threads {
		if st.Threads[i].ID == "n1" {
			st.Threads[i].Kind, st.Threads[i].HostID = protocol.ThreadKindCaptain, "sbx-host"
		}
	}
	sh.openPage(machinesPage, sandboxItem+"sbx")
	st.Touch(state.DomainData, state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "Open Captain Chat 1")
	tt.Frame()
	if got := sh.OnScreenThreadID(st); got != "n1" {
		t.Errorf("on the screen: %q, page %+v", got, sh.Page)
	}
}

// A secret is masked, and goes with its form.
func TestPhoneHidesMachineSecrets(t *testing.T) {
	st, sh, tt := machinesPhone(t, addMachineItem)
	ss := perHub(sh, pages.NewPages).Settings
	ss.MachineAuthMode.Set(1)
	tt.Frame()
	const field = "Bearer token"
	for _, a := range tt.AccessAll() { // the choice above it has the same name
		if a.Name == field && a.Role == ui.AccessRole(ui.RoleTextField) {
			tapRect(tt, a.UnclippedBounds)
		}
	}
	tt.Type("typed-secret")
	tt.Frame()
	if got := ss.MachineDraftToken.Peek(); got != "typed-secret" {
		t.Fatalf("typed %q", got)
	}
	if v := fieldValue(t, tt, field); strings.Contains(v, "typed") || tt.HasText("typed-secret") {
		t.Errorf("the field shows %q", v)
	}
	sh.goBack(st)
	advanceFrames(tt, 300*time.Millisecond)
	if ss.MachineDraftToken.Peek() != "" {
		t.Error("the token outlived its form")
	}
}

func TestBranchPrefixDraftSurvivesBack(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openPage(settingsPage("git"), "")
	tt.Frame()
	if err := tt.Focus("glitched-nova/"); err != nil {
		t.Fatal(err)
	}
	tt.Type("typed/")
	tt.Frame()
	sh.goBack(st)
	advanceFrames(tt, 300*time.Millisecond)
	sh.openPage(settingsPage("git"), "")
	advanceFrames(tt, 300*time.Millisecond)
	if v := fieldValue(t, tt, "glitched-nova/"); !strings.Contains(v, "typed/") {
		t.Errorf("the draft is %q", v)
	}
}

// Without its code used, a machine answers the hub but refuses it.
func TestMachineThatWaitsForItsCodeIsReachable(t *testing.T) {
	st, sh, tt := machinesPhone(t, addMachineItem)
	st.Backend.(*mockMobileBackend).hostTest = protocol.HostTestResult{ProtocolVersion: protocol.ProtocolVersion, Version: "v0.9.1", Error: "authentication failed"}
	ss := perHub(sh, pages.NewPages).Settings
	ss.MachineDraftAddress.Set("https://new.tailnet:28480")
	tapByLabel(t, tt, "Test machine")
	tt.Frame()
	if got := ss.HubStatusMessage.Peek(); !strings.HasPrefix(got, "Reachable") {
		t.Errorf("with a code: %q", got)
	}
	ss.MachineAuthMode.Set(1)
	ss.MachineDraftToken.Set("wrong")
	tt.Frame()
	tapByLabel(t, tt, "Test machine")
	tt.Frame()
	if got := ss.HubStatusMessage.Peek(); got != "authentication failed" {
		t.Errorf("with a wrong token: %q", got)
	}
}
