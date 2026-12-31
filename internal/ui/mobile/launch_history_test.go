package mobile

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// finishedRunBackend serves a thread whose run ended without the phone seeing
// any of its events.
type finishedRunBackend struct {
	*mockMobileBackend
}

func (b *finishedRunBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if _, err := b.mockMobileBackend.ListMessages(ctx, p); err != nil {
		return protocol.MessageListResult{}, err
	}
	now := time.Now()
	return protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "u-1", ThreadID: p.ThreadID, Role: protocol.RoleUser, Status: "complete", Text: "Fix flaky tests", CreatedAt: now},
		{ID: "a-1", ThreadID: p.ThreadID, Role: protocol.RoleAssistant, Status: "complete", Text: "Fixed in the sandbox", CreatedAt: now.Add(time.Second)},
	}}, nil
}

func launchSandboxThread(t *testing.T) (*finishedRunBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &finishedRunBackend{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	sh := NewShell()
	sh.startNewThread(st)
	sh.DraftHostID = state.CloudProviderHostID(protocol.SandboxProviderBoat)
	sh.DraftText = "Fix flaky tests"
	sh.Sync()
	tt := newPhoneTester(t, st, sh)
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	tt.Frame()
	if sh.ActiveThreadID == "" || state.IsPendingLaunchID(sh.ActiveThreadID) {
		t.Fatalf("launch did not complete, active thread %q", sh.ActiveThreadID)
	}
	return be, st, sh, tt
}

// The launch seeds the prompt locally, which must not pass for loaded history.
func TestMobileSandboxLaunchLoadsHistory(t *testing.T) {
	be, st, sh, _ := launchSandboxThread(t)
	if be.listMessagesCalls != 1 {
		t.Fatalf("ListMessages calls after launch = %d, want 1", be.listMessagesCalls)
	}
	msgs := st.MessagesFor(sh.ActiveThreadID)
	if len(msgs) != 2 || msgs[1].Text != "Fixed in the sandbox" {
		t.Fatalf("messages after launch = %+v", msgs)
	}
}

// Events of a sandbox run are not replayed, so a phone coming back from the
// background has to read the open chat again.
func TestMobileReconnectReloadsOpenChat(t *testing.T) {
	be, st, _, tt := launchSandboxThread(t)
	before := be.listMessagesCalls
	st.NoteEventStreamStarted()
	st.Notify()
	tt.Frame()
	tt.Advance(time.Second)
	if got := be.listMessagesCalls - before; got != 1 {
		t.Fatalf("ListMessages calls after reconnect = %d, want 1", got)
	}
}

// A prompt meant for a sandbox must never run on the hub because the sandbox
// is gone or its provider is signed out.
func TestMobileUnavailableSandboxDoesNotRunOnHub(t *testing.T) {
	for _, hostID := range []string{state.CloudProviderHostID(protocol.SandboxProviderBoat), "sbx_boat_deleted"} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev"}}
		sh := NewShell()
		sh.startNewThread(st)
		sh.DraftHostID = hostID
		sh.DraftText = "Run this in a sandbox"
		sh.Sync()
		tt := newPhoneTester(t, st, sh)
		tapByLabel(t, tt, "Send message")
		tt.Frame()
		if len(be.created) != 0 {
			t.Fatalf("%s: launched on host %q", hostID, be.created[0].HostID)
		}
		if sh.DraftText != "Run this in a sandbox" {
			t.Fatalf("%s: draft lost, got %q", hostID, sh.DraftText)
		}
		if !tt.HasText("Host unavailable") {
			t.Fatalf("%s: no explanation shown: %q", hostID, tt.Texts())
		}
	}
}

// Boat signs out while the New Captain sheet is open.
func TestMobileCaptainKeepsUnavailableHost(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	sh := NewShell()
	openMobileNewCaptainSheet(st, sh)
	boat := state.CloudProviderHostID(protocol.SandboxProviderBoat)
	selectMobileCaptainHost(st, sh, boat)
	st.SandboxProviders[0].Credentials.Configured = false
	ensureMobileNewCaptainDefaults(st, sh)
	launchMobileCaptain(st, sh)
	if sh.NewCaptainHostID != boat || sh.NewCaptainError == "" || len(st.PendingLaunches) != 0 {
		t.Fatalf("host %q, error %q, launches %d", sh.NewCaptainHostID, sh.NewCaptainError, len(st.PendingLaunches))
	}
}

// The app was closed during a launch and restored on its placeholder.
func TestMobileRestoredLaunchOpensItsThread(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "pending-old", "pending-gone"
	tt := newPhoneTester(t, st, sh)
	if sh.ActiveThreadID != "pending-old" {
		t.Fatalf("left the placeholder before the hub was asked: %q", sh.ActiveThreadID)
	}
	st.ApplyLaunches([]protocol.Launch{{ID: "pending-old", Rev: 9, Status: protocol.LaunchDone, Thread: &protocol.Thread{ID: "th-1"}}}, time.Now())
	st.Notify()
	tt.Frame()
	tt.Frame()
	if sh.ActiveThreadID != "th-1" || sh.LastThreadID != "" {
		t.Fatalf("active %q, last %q", sh.ActiveThreadID, sh.LastThreadID)
	}
}

// A disabled machine isn't offered. A chat that was meant for it isn't sent
// anywhere else.
func TestPhoneDoesNotUseADisabledMachine(t *testing.T) {
	be, st, sh, tt := newChatPhone(t)
	st.Hosts = append(st.Hosts, protocol.Host{ID: "attic", Name: "Attic", Enabled: true, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline})
	sh.DraftHostID, sh.DraftProjectID, sh.DraftText = "attic", "", "Hi"
	sh.ProjectSheetOpen = true
	sh.projectSheetSig.Set(true)
	show := func() {
		st.Touch(state.DomainData)
		sh.touch()
		advanceFrames(tt, time.Second)
	}
	show()
	if n, ok := tt.AccessNamed("Host Attic"); !ok || !n.Checked {
		t.Fatalf("the machine is offered %v: %+v", ok, n)
	}
	h, _ := st.HostByID("attic")
	h.Enabled = false
	show()
	if _, ok := tt.AccessNamed("Host Attic"); ok {
		t.Error("the disabled machine is offered")
	}
	hub := "Host " + st.HostDisplayName("")
	if n, ok := tt.AccessNamed(hub); !ok || n.Checked {
		t.Errorf("the hub is offered %v: %+v", ok, n)
	}
	for mode := range 4 {
		sh.ProjectSheetMode = mode
		show()
		if !tt.HasText("Attic is disabled. Choose another host.") || tt.HasText("Run without attaching a project directory") || tt.HasText("Clone on host") {
			t.Errorf("tab %d: %q", mode, tt.Texts())
		}
	}
	// Browsing another host leaves this chat alone. Choosing scratch on it
	// doesn't take the disabled machine's project along.
	sh.DraftProjectID = "on-attic"
	sh.ProjectSheetMode = 0
	show()
	tapByLabel(t, tt, hub)
	if sh.DraftHostID != "attic" || sh.DraftProjectID != "on-attic" {
		t.Fatal("browsing the hub moved the chat")
	}
	tapByLabel(t, tt, "Scratch workspace, Run without attaching a project directory")
	if sh.DraftHostID != "" || sh.DraftProjectID != "" {
		t.Errorf("the chat is on %q in %q", sh.DraftHostID, sh.DraftProjectID)
	}
	show()
	// Its own chat still says where it is.
	sh.DraftHostID = "attic"
	sh.ProjectSheetMode = 3
	sh.ProjectSheetOpen = true
	sh.projectSheetSig.Set(true)
	st.Threads = append(st.Threads, protocol.Thread{ID: "there", HostID: "attic", Title: "There"})
	sh.ActiveThreadID = "there"
	show()
	if !tt.HasText("Attic is disabled, so projects can't be added there.") {
		t.Errorf("a chat there: %q", tt.Texts())
	}
	sh.ActiveThreadID = ""
	sh.closeProjectSheet()
	show()
	press(t, tt, "Send message")
	if len(be.created) != 0 || sh.DraftText != "Hi" || !tt.HasText("Host unavailable") {
		t.Fatalf("created %+v, draft %q; texts=%q", be.created, sh.DraftText, tt.Texts())
	}
}
