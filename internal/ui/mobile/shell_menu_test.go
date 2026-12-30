package mobile

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func (p *shellPhone) pick(entry string) {
	p.t.Helper()
	tapByLabel(p.t, p.tt, "Shell menu")
	p.wait("the menu", func() bool { return p.tt.HasText("Restart") })
	p.tt.Click(entry)
}

// restarted returns the shell that is shown instead of the one it was.
func (p *shellPhone) restarted(was string) (id string) {
	p.t.Helper()
	p.wait("another shell", func() bool {
		id = perHub(p.sh, newShellsUI).open[p.sh.Page.ID].ID.Peek()
		return id != "" && id != was
	})
	p.shows(id)
	return id
}

func TestPhoneClearsAShell(t *testing.T) {
	p, _ := openShellPhone(t)
	p.hub.conns["term_a"].out <- "old\r\n$ "
	p.wait("the output", func() bool { return strings.Contains(p.screen(), "old") })
	p.pick("Clear")
	p.wait("the clear screen", func() bool { return !strings.Contains(p.screen(), "old") && !p.tt.HasText("Restart") })
	if got := p.typed("term_a"); got != "" || len(p.endedShells()) != 0 {
		t.Errorf("typed %q, ended %q", got, p.endedShells())
	}
}

func TestPhoneRestartsAShell(t *testing.T) {
	p, sh := openShellPhone(t)
	page := p.sh.Page
	was := sh.place
	p.pick("Restart")
	id := p.restarted("term_a")
	p.wait("the end of the old one", func() bool { return slices.Equal(p.endedShells(), []string{"term_a"}) })
	if p.sh.Page != page {
		t.Errorf("the page is %+v", p.sh.Page)
	}
	p.hub.see(func() {
		at := slices.IndexFunc(p.hub.shells, func(t protocol.TerminalSession) bool { return t.ID == id })
		if n := p.hub.shells[at]; n.ThreadID != was.ThreadID || n.Cwd != was.Root {
			t.Errorf("the new shell is %+v, want it at %+v", n, was)
		}
	})
}

func TestPhoneAsksBeforeARestart(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_b")
	p.shows("term_b")
	p.pick("Restart")
	p.wait("the question", func() bool { return p.tt.HasText("End vim?") })
	if len(p.endedShells()) != 0 {
		t.Error("it ended before the answer")
	}
	tapByLabel(t, p.tt, "End Shell")
	p.restarted("term_b")
}

// Nothing ends or starts once the user has gone on while the hub was asked.
func TestPhoneRestartsNoShellThatWasLeft(t *testing.T) {
	p, _ := openShellPhone(t)
	ask := make(chan struct{})
	p.hub.see(func() { p.hub.asked = func() { <-ask }; p.hub.during = p.hub.asked; p.hub.opened = nil })
	p.pick("Restart")
	advanceFrames(p.tt, 300*time.Millisecond)
	back(p.tt)
	close(ask)
	for range 20 {
		p.tt.Advance(20 * time.Millisecond)
		time.Sleep(time.Millisecond)
	}
	p.openedOnly()
	if len(p.endedShells()) != 0 {
		t.Errorf("ended %q", p.endedShells())
	}
}

func TestPhoneShellMenuCloses(t *testing.T) {
	p, _ := openShellPhone(t)
	open := func() bool { return perHub(p.sh, newShellsUI).menu.Peek() }
	page := p.sh.Page
	tapByLabel(t, p.tt, "Shell menu")
	p.wait("the menu", func() bool { return p.tt.HasText("Restart") })
	back(p.tt)
	if open() || p.sh.Page != page {
		t.Errorf("after back: open %v, page %+v", open(), p.sh.Page)
	}
	tapByLabel(t, p.tt, "Shell menu")
	p.wait("the menu", func() bool { return p.tt.HasText("Restart") })
	p.hub.see(func() { p.hub.fail = errors.New("away"); _ = p.hub.conns["term_a"].Close() })
	p.wait("its end", func() bool { return !open() })
	if _, ok := p.tt.Find("Shell menu"); ok {
		t.Error("a shell without a link has the menu")
	}
}
