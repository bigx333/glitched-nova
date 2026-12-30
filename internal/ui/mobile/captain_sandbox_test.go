package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func TestMobileNewCaptainLeadsToSandboxSetup(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderDocker, Name: "Docker"}}
	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)
	tapByLabel(t, tt, "New Captain")
	advanceFrames(tt, 600*time.Millisecond)
	if b, ok := tt.AccessByRole(ui.RoleButton, "Launch Captain"); !ok || !b.Disabled {
		t.Fatalf("Launch Captain = %+v", b)
	}
	if !tt.HasText("Captains run in a cloud or Docker sandbox, and none is set up yet.") {
		t.Fatalf("no word about the setup; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Set up a sandbox")
	advanceFrames(tt, 600*time.Millisecond)
	if sh.NewCaptainSheetOpen || sh.shownPage().Key != machinesPage {
		t.Fatalf("open = %v, tab = %v", sh.NewCaptainSheetOpen, sh.ActiveTab)
	}
}
