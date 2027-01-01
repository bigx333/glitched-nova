package mobile

import (
	"context"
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
		auth  int // of the form for a machine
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
		ss.MachineAuthMode.Set(tc.auth)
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

func TestPhoneNewCrewMachines(t *testing.T) {
	st, _, tt := machinesPhone(t, "")
	if tt.HasText("New crew machines") {
		t.Error("offered by a hub that doesn't know it")
	}
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: []string{protocol.CapabilityCrewSandboxProvider}}
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "New crew machines", "Automatic")
	wantFits(t, tt, "machines with the crew provider")
	tapByLabel(t, tt, "InstaBox")
	tt.Frame()
	if got := st.Preferences.CrewSandboxProvider; got != protocol.SandboxProviderInstaBox {
		t.Errorf("chose %q", got)
	}
}

func TestPhoneSandboxDefaultSize(t *testing.T) {
	st, _, tt := machinesPhone(t, "")
	wantTexts(t, tt, "Default size")
	st.DaemonInfo = nil
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("Default size") {
		t.Error("offering to set a default without a capable hub")
	}
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: []string{protocol.CapabilitySandboxDefaultSizes}}
	st.Touch(state.DomainData)
	tt.Frame()
	tapByLabel(t, tt, "xlarge")
	tt.Frame()
	tapByLabel(t, tt, "New sandbox")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "XLarge (16 vCPU · 32 GB RAM)")
	tapByLabel(t, tt, "Create sandbox")
	advanceFrames(tt, 300*time.Millisecond)
	be := st.Backend.(*mockMobileBackend)
	be.mu.Lock()
	defer be.mu.Unlock()
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodSandboxCreate {
			if p := c.Params.(protocol.SandboxCreateParams); p.ProviderID != protocol.SandboxProviderBoat || p.Size != "" {
				t.Fatalf("created with %+v", p)
			}
			return
		}
	}
	t.Fatal("no sandbox.create call")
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
	tapByLabel(t, tt, "Add machine to this hub, Over Tailscale or by address. The phone stays on this hub.")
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

// boatPhone shows the account of boat.dev, signed in or not. The hub can sign
// in without a code.
func boatPhone(t *testing.T, connected bool, before ...func(*state.AppState)) (*state.AppState, *Shell, *ui.Tester, *mockMobileBackend) {
	t.Helper()
	st, sh, tt := navPhone(t)
	be := &mockMobileBackend{}
	st.Backend = &boatHub{mockMobileBackend: be}
	fillMachines(st)
	if !connected {
		st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{}
	}
	for _, f := range before {
		f(st)
	}
	tt.Resize(390, 6000)
	sh.OpenMachines()
	advanceFrames(tt, 300*time.Millisecond)
	if connected {
		tapByLabel(t, tt, "Manage boat.dev")
	} else {
		tapByLabel(t, tt, "Sign in to boat.dev")
	}
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{machinesPage, boatItem}) {
		t.Fatalf("on %+v", sh.Page)
	}
	return st, sh, tt, be
}

type boatHub struct {
	*mockMobileBackend
	stays bool // signed out when settings are saved
}

func (h *boatHub) Call(ctx context.Context, method string, params, result any) error {
	err := h.mockMobileBackend.Call(ctx, method, params, result)
	switch out := result.(type) {
	case *protocol.SandboxOAuthStatusResult:
		out.ClientConfigured = true
		if method == protocol.MethodSandboxOAuthStart {
			out.UserCode, out.VerificationURI, out.FlowID = "482910", "https://boat.dev/claim", 1
		}
	case *protocol.SandboxCredentialStatus:
		if h.stays {
			break
		}
		*out = protocol.SandboxCredentialStatus{Configured: true, AccountEmail: "dev@example.com", MaskedHint: "dev@example.com"}
	}
	return err
}

func (h *boatHub) last(method string) any {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range slices.Backward(h.rpcCalls) {
		if c.Method == method {
			return c.Params
		}
	}
	return nil
}

func typeIn(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	field, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("no field %q: %q", label, tt.Texts())
	}
	tapRect(tt, field.Bounds)
	tt.Type(text)
	tt.Frame()
}

// The phone has all of boat.dev that the desktop has: its settings, a test, and
// both ways to sign in.
func TestBoatAccountOnThePhone(t *testing.T) {
	st, sh, tt, _ := boatPhone(t, true)
	hub := st.Backend.(*boatHub)
	tapByLabel(t, tt, "Advanced")
	tt.Frame()
	typeIn(t, tt, "boat.dev organization", "acme")
	typeIn(t, tt, "boat.dev base URL", "https://boat.example.com")
	wantFits(t, tt, "boat.dev, advanced")
	tapByLabel(t, tt, "Save boat.dev settings")
	tt.Frame()
	if p, _ := hub.last(protocol.MethodSandboxSetCredentials).(protocol.SandboxSetCredentialsParams); p.Extra["org"] != "acme" || p.BaseURL != "https://boat.example.com" {
		t.Fatalf("saved %+v", p)
	}
	wantFits(t, tt, "boat.dev, connected")
	tapByLabel(t, tt, "Test boat.dev")
	tt.Frame()
	// The hub tests what it has. What the phone last heard can be older.
	if p, _ := hub.last(protocol.MethodSandboxTestCredentials).(protocol.SandboxTestCredentialsParams); p.ProviderID != protocol.SandboxProviderBoat || p.BaseURL != "" || len(p.Extra) != 0 {
		t.Fatalf("tested %+v", p)
	}
	if sh.Page.ID != boatItem {
		t.Fatal("a test closed the screen")
	}
	tapByLabel(t, tt, "Disconnect Boat")
	advanceFrames(tt, 300*time.Millisecond)
	if hub.last(protocol.MethodSandboxOAuthDisconnect) == nil || sh.Page != (PageRef{Key: machinesPage}) || !tt.HasText("Sign in") {
		t.Fatalf("after disconnecting on %+v: %q", sh.Page, tt.Texts())
	}

	st, _, tt, _ = boatPhone(t, false)
	hub = st.Backend.(*boatHub)
	wantFits(t, tt, "boat.dev, email")
	tapByLabel(t, tt, "Advanced")
	tt.Frame()
	typeIn(t, tt, "Boat OAuth Client ID", "client-1")
	tapByLabel(t, tt, "Save boat.dev settings")
	tt.Frame()
	if p, _ := hub.last(protocol.MethodSandboxSetCredentials).(protocol.SandboxSetCredentialsParams); p.Extra["oauth_client_id"] != "client-1" {
		t.Fatalf("saved %+v", p)
	}

	// Another app can have replaced the client since: the phone sends it once.
	st, _, tt, _ = boatPhone(t, false)
	hub = st.Backend.(*boatHub)
	hub.stays = true
	save := func(client string) {
		tapByLabel(t, tt, "Advanced")
		tt.Frame()
		if client != "" {
			typeIn(t, tt, "Boat OAuth Client ID", client)
		}
		tapByLabel(t, tt, "Save boat.dev settings")
		tt.Frame()
	}
	save("client-1")
	save("")
	if p, _ := hub.last(protocol.MethodSandboxSetCredentials).(protocol.SandboxSetCredentialsParams); p.Extra["oauth_client_id"] != "" {
		t.Fatalf("saved again: %+v", p)
	}
	tapByLabel(t, tt, "Sign in without a code instead")
	tt.Frame()
	tapByLabel(t, tt, "Continue in browser")
	tt.Frame()
	if p, _ := hub.last(protocol.MethodSandboxOAuthStart).(protocol.SandboxOAuthStartParams); p.Mode != "pkce" || p.ClientID != "" {
		t.Fatalf("started %+v", p)
	}
}

// The code needs no answer to the phone, so it is what the phone offers first.
func TestBoatSignInOnThePhone(t *testing.T) {
	st, sh, tt, _ := boatPhone(t, false, func(st *state.AppState) {
		st.SandboxProviders[0].Credentials.BaseURL = "https://saved-before.example.com"
	})
	hub := st.Backend.(*boatHub)
	if !tt.HasText("Get code") || !tt.HasText("Sign in without a code instead") {
		t.Fatalf("not both ways: %q", tt.Texts())
	}
	tapByLabel(t, tt, "Sign in without a code instead")
	tt.Frame()
	if !tt.HasText("Continue in browser") {
		t.Fatalf("no way without a code: %q", tt.Texts())
	}
	wantFits(t, tt, "boat.dev, browser")
	tapByLabel(t, tt, "Use an email and code instead")
	tt.Frame()
	typeIn(t, tt, "Boat.dev email", "dev@example.com")
	tapByLabel(t, tt, "Get code")
	tt.Frame()
	if p, _ := hub.last(protocol.MethodSandboxOAuthStart).(protocol.SandboxOAuthStartParams); p.Email != "dev@example.com" || p.Mode != "claim" || p.BaseURL != "" {
		t.Fatalf("started %+v", p)
	}
	wantFits(t, tt, "boat.dev, code")

	// Back keeps the code, and the row leads to it again.
	sh.goBack(st)
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "Resume boat.dev sign-in")
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("482 910") {
		t.Fatalf("the code is gone: %q", tt.Texts())
	}
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{Configured: true, AccountEmail: "dev@example.com"}
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.Page != (PageRef{Key: machinesPage}) || !tt.HasText("Connected") {
		t.Fatalf("signed in, on %+v: %q", sh.Page, tt.Texts())
	}
}

// Another novad can be the sandbox's hub. This one then still reaches it, and
// says so as the desktop does.
func TestSandboxSaysWhatIsWrongWithItsConnection(t *testing.T) {
	st, _, tt := machinesPhone(t, sandboxItem+"sbx")
	const reason = "Another Nova is connected as this machine's hub"
	for _, status := range []protocol.HostStatus{protocol.HostStatusOnline, protocol.HostStatusOffline} {
		for i := range st.Sandboxes {
			if st.Sandboxes[i].ID == "sbx" {
				st.Sandboxes[i].HostID, st.Sandboxes[i].LastError = "sbx-host", ""
			}
		}
		st.UpsertHost(protocol.Host{ID: "sbx-host", Kind: protocol.HostKindSandbox, Status: status, LastError: reason})
		st.Touch(state.DomainData)
		advanceFrames(tt, 300*time.Millisecond)
		if got := tt.HasText(reason); got != (status == protocol.HostStatusOnline) {
			t.Errorf("%s: shown: %v", status, got)
		}
	}
}
