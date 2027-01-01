package mobile

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestPhoneShowsStartsLeft(t *testing.T) {
	wallet := 4.2
	be := &mockMobileBackend{sandboxAccount: protocol.SandboxAccount{StartsPerDay: 200, StartsLeft: 37, WalletDollars: &wallet}}
	st := seededAppState(be, &mockMobileHubs{})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Available: true, Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	five := 5
	st.Preferences.SandboxAutoSleepMinutes = &five
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	sh.openPage(machinesPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	all := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"37 of 200 starts left today · Wallet $4.20", "Only 37 of 200 boat.dev starts are left today."} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in %s", want, all)
		}
	}
}

func TestPhoneShowsInstaBoxDisk(t *testing.T) {
	be := &mockMobileBackend{sandboxAccount: protocol.SandboxAccount{DiskGiB: 40, DiskLimitGiB: 200}}
	st := seededAppState(be, &mockMobileHubs{})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderInstaBox, Available: true, Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	sh.openPage(machinesPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	if all := strings.Join(tt.Texts(), "\n"); !strings.Contains(all, "Disk 40 of 200 GiB") {
		t.Error(all)
	}
}
