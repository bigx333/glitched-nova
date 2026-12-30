package mobile

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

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
	// The width alone decides, not what was shown before it.
	at := func(w float32) bool {
		tt.Resize(w, 844)
		for range 4 {
			tt.Frame()
		}
		return slices.Contains(tt.Texts(), name)
	}
	for _, pushed := range []bool{false, true} {
		if pushed {
			sh.openThread(st, "cap")
		}
		wider := map[float32]bool{}
		first := float32(0)
		for w := float32(360); w <= 520; w += 5 {
			if wider[w] = at(w); wider[w] && first == 0 {
				first = w
			}
		}
		if first == 0 || !wider[520] {
			t.Fatalf("pushed %v: no width shows the name first", pushed)
		}
		for w := float32(520); w >= 360; w -= 5 {
			if got := at(w); got != wider[w] || got != (w >= first) {
				t.Errorf("pushed %v, %v wide: shown %v after a wider screen, %v after a narrower one; first at %v", pushed, w, got, wider[w], first)
			}
		}
	}
	sh.ActiveThreadID = ""
	sh.openTab(TabInbox)
	tt.Resize(320, 844)
	tt.Frame()
	tt.Frame()
	if !tt.HasText(name) {
		t.Error("the Inbox doesn't name the hub")
	}
}

// A title with a line break takes two lines, however short it is.
func TestTitleWithALineBreak(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Now()
	st.Threads = append(st.Threads, protocol.Thread{ID: "two", Title: "Fix it\nand test it", CreatedAt: now, UpdatedAt: now})
	sh := NewShell()
	messagesLoaded(st, sh, "two")
	sh.openThread(st, "two")
	tt := newPhoneTester(st, sh)
	tt.Frame()
	h, ok := tt.AccessByRole(ui.RoleHeading, "Fix it\nand test it")
	if !ok {
		t.Fatalf("no title; texts %q", tt.Texts())
	}
	if h.Bounds.H < 2*typeScale[MetaStrong].Size {
		t.Errorf("the title is %v high, one line", h.Bounds.H)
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
