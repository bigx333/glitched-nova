package mobile

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The machine's name in the bar of a chat gives way to a title that would be
// cut short, and is back when there is room. It is under the composer too.
func TestTitleComesBeforeTheMachine(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Now()
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", CreatedAt: now, UpdatedAt: now}
	st.Captains, st.Threads = append(st.Captains, captain), append(st.Threads, captain)
	sh := NewShell()
	messagesLoaded(st, sh, "cap")
	tt := newPhoneTester(st, sh)
	name := st.HostDisplayName("")
	for _, inTab := range []bool{false, true} {
		if sh.openThread(st, "cap"); inTab {
			sh.ActiveThreadID, sh.ActiveTab, sh.LastThreadID = "", TabChat, "cap"
			sh.Sync()
		}
		for w, want := range map[float32]bool{320: false, 600: true} {
			tt.Resize(w, 844)
			for range 4 {
				tt.Frame()
			}
			if got := slices.Contains(tt.Texts(), name); got != want {
				t.Errorf("in the tab %v, %v wide: shows %q %v", inTab, w, name, got)
			}
		}
	}
	sh.openTab(TabInbox)
	tt.Resize(320, 844)
	tt.Frame()
	tt.Frame()
	if !tt.HasText(name) {
		t.Error("the Inbox doesn't name the hub")
	}
}

// A CLI update goes by the app's name for its machine, not by what the machine
// calls itself.
func TestCLIUpdateNamesTheMachineAsTheAppDoes(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "workshop"})
	for id, want := range map[string]string{"box": "workshop", "": st.HostDisplayName(""), "local": st.HostDisplayName("local"), "gone": "ip-10-0-0-7"} {
		if got := cliUpdateHostName(st, protocol.CLIUpdateStatus{HostID: id, HostName: "ip-10-0-0-7"}); got != want {
			t.Errorf("%q is called %q, not %q", id, got, want)
		}
	}
}
