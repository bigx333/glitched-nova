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
	was := sh.place
	p.pick("Restart")
	id := p.restarted("term_a")
	if got := p.endedShells(); !slices.Equal(got, []string{"term_a"}) || sh.Term.Peek() != nil {
		t.Errorf("ended %q, the old one is attached: %v", got, sh.Term.Peek() != nil)
	}
	if next := perHub(p.sh, newShellsUI).open[p.sh.Page.ID]; next.place != was {
		t.Errorf("the new shell's place is %+v, want %+v", next.place, was)
	}
	p.hub.see(func() {
		at := slices.IndexFunc(p.hub.shells, func(t protocol.TerminalSession) bool { return t.ID == id })
		if n := p.hub.shells[at]; n.HostID != "local" || n.ThreadID != was.ThreadID || n.Cwd != was.Root {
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

// Nothing ends or starts if the shell was left, lost or asked for again while
// the hub was asked what runs there.
func TestPhoneRestartsNothingTooLate(t *testing.T) {
	for name, meanwhile := range map[string]func(p *shellPhone, sh *phoneShell){
		"left and opened again": func(p *shellPhone, _ *phoneShell) {
			page := p.sh.Page
			back(p.tt)
			if p.sh.Page == page {
				p.t.Error("back didn't leave the shell")
			}
			p.sh.openPage(page.Key, page.ID)
			p.shows("term_a")
		},
		"without its link": func(p *shellPhone, sh *phoneShell) {
			p.hub.see(func() { p.hub.fail = errors.New("away"); _ = p.hub.conns["term_a"].Close() })
			p.wait("the end of the link", func() bool { return sh.Exited.Peek() })
			p.hub.see(func() { p.hub.fail = nil })
		},
		"asked again": func(_ *shellPhone, sh *phoneShell) { sh.restarts++ },
		"disabled": func(p *shellPhone, sh *phoneShell) {
			sh.place.HostID = "gpu"
			p.st.Hosts = append(p.st.Hosts, protocol.Host{ID: "gpu", Kind: protocol.HostKindMachine})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, sh := openShellPhone(t)
			ask := make(chan struct{})
			p.hub.see(func() { p.hub.during = func() { <-ask } })
			p.pick("Restart")
			advanceFrames(p.tt, 500*time.Millisecond)
			meanwhile(p, sh)
			close(ask)
			for range 20 {
				p.tt.Advance(20 * time.Millisecond)
				time.Sleep(time.Millisecond)
			}
			p.hub.see(func() {
				if len(p.hub.ended) != 0 || slices.Contains(p.hub.opened, "") {
					t.Errorf("ended %q, opened %q", p.hub.ended, p.hub.opened)
				}
			})
		})
	}
}

// While the hub ends a shell, another Restart does nothing, and a new shell
// that the user starts in its place isn't replaced.
func TestPhoneRestartsOnceWhileAShellEnds(t *testing.T) {
	for _, newShell := range []bool{false, true} {
		p, sh := openShellPhone(t)
		end := make(chan struct{})
		p.hub.see(func() { p.hub.ending = func() { <-end } })
		p.pick("Restart")
		p.wait("the request", func() bool { return len(p.endedShells()) == 1 })
		if newShell {
			p.hub.see(func() { code := 0; p.hub.conns["term_a"].exit = &code; _ = p.hub.conns["term_a"].Close() })
			p.wait("its exit", func() bool { return sh.Exited.Peek() })
			p.newInItsPlace()
			p.restarted("term_a")
		} else {
			p.pick("Restart")
			advanceFrames(p.tt, 500*time.Millisecond)
		}
		close(end)
		p.restarted("term_a")
		advanceFrames(p.tt, 500*time.Millisecond)
		p.hub.see(func() {
			made := slices.DeleteFunc(slices.Clone(p.hub.opened), func(id string) bool { return id != "" })
			if len(p.hub.ended) != 1 || len(made) != 1 {
				t.Errorf("new shell %v: ended %q, opened %q", newShell, p.hub.ended, p.hub.opened)
			}
		})
	}
}

func TestPhoneKeepsAShellThatCouldNotEnd(t *testing.T) {
	p, sh := openShellPhone(t)
	p.hub.see(func() { p.hub.fail = errors.New("the machine is away") })
	p.pick("Restart")
	p.wait("the reason", func() bool { return p.tt.HasText("The shell couldn't be ended") })
	if page := p.sh.Page; page.ID != listedShell+"term_a" || sh.Term.Peek() == nil {
		t.Errorf("the page is %+v, attached: %v", page, sh.Term.Peek() != nil)
	}
}

// A shell whose place the hub hasn't said yet can be cleared alone.
func TestPhoneRestartsNoShellWithoutAPlace(t *testing.T) {
	p := newShellPhone(t)
	p.hub.see(func() { p.hub.noList = errors.New("no answer") })
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	tapByLabel(t, p.tt, "Shell menu")
	p.wait("the menu", func() bool { return p.tt.HasText("Clear") })
	if p.tt.HasText("Restart") {
		t.Error("it can be restarted")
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
