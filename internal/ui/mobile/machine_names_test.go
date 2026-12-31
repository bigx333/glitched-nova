package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// A chat names its machine once, under the composer, and its title is in the
// middle of the bar. In the bar the machine's name and dot read as its state.
func TestMachineIsNamedOnce(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Now()
	st.Threads = append(st.Threads, protocol.Thread{ID: "short", Title: "Kirk", Status: protocol.ThreadStatusWorking, CreatedAt: now, UpdatedAt: now})
	sh := NewShell()
	messagesLoaded(st, sh, "short")
	tt := newPhoneTester(t, st, sh)
	name := st.HostDisplayName("")
	sh.openThread(st, "short")
	for _, w := range []float32{320, 360, 430, 600} {
		tt.Resize(w, 844)
		for range 4 {
			tt.Frame()
		}
		var named []string
		for _, text := range tt.Texts() {
			if strings.HasPrefix(text, name) {
				named = append(named, text)
			}
		}
		if len(named) != 1 || named[0] != name+" · Scratch workspace" {
			t.Errorf("%v wide: the machine is named in %q", w, named)
		}
		title, ok := tt.AccessByRole(ui.RoleHeading, "Kirk")
		if mid := title.Bounds.X + title.Bounds.W/2; !ok || mid < w/2-1 || mid > w/2+1 {
			t.Errorf("%v wide: the middle of the title is at %v", w, mid)
		}
	}
	sh.ActiveThreadID = ""
	sh.openTab(TabInbox)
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
	tt := newPhoneTester(t, st, sh)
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
