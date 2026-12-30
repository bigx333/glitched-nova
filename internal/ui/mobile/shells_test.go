package mobile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
)

// phoneShellHub runs shells that say what they are and keep what is typed.
type phoneShellHub struct {
	*mockMobileBackend
	mu     sync.Mutex
	shells []protocol.TerminalSession
	conns  map[string]*shellConn // the newest to each shell
	opened []string
	ended  []string
	fail   error
	noList error         // why the shells can't be listed
	away   string        // a machine that the hub doesn't reach
	lists  int           // how often it was asked for the shells
	during func()        // runs while one machine is asked for its shells
	asked  func()        // the same for all machines
	ending func()        // runs while a shell is being ended
	noLink error         // why a shell can't be attached to, once it is there
	gate   chan struct{} // holds back the answer to a new shell, if set
}

type shellConn struct {
	hub   *phoneShellHub
	out   chan string
	rest  string
	once  sync.Once
	done  chan struct{}
	typed strings.Builder
	exit  *int
	gone  bool
	deaf  bool // takes no keys
}

func (c *shellConn) Read(p []byte) (int, error) {
	if c.rest == "" {
		select {
		case c.rest = <-c.out:
		case <-c.done:
			return 0, io.EOF
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *shellConn) Write(p []byte) (int, error) {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	if c.deaf {
		return 0, context.DeadlineExceeded
	}
	return c.typed.Write(p)
}
func (c *shellConn) Close() error { c.once.Do(func() { close(c.done) }); return nil }
func (c *shellConn) ExitCode() (int, bool) {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	if c.exit == nil {
		return 0, false
	}
	return *c.exit, true
}

func (c *shellConn) Missing() bool { return c.gone }

func (h *phoneShellHub) OpenShell(_ context.Context, id string, p terminals.Place) (io.ReadWriteCloser, string, error) {
	h.mu.Lock()
	if gate := h.gate; gate != nil && id == "" {
		h.mu.Unlock()
		<-gate
		h.mu.Lock()
	}
	defer h.mu.Unlock()
	h.opened = append(h.opened, id)
	if h.fail != nil {
		return nil, "", h.fail
	}
	if id == "" {
		id = fmt.Sprintf("term_new%d", len(h.shells))
		h.shells = append(h.shells, protocol.TerminalSession{ID: id, HostID: p.HostID, ThreadID: p.ThreadID, Cwd: p.Root, Running: true})
	}
	if h.noLink != nil {
		return nil, id, h.noLink
	}
	for _, t := range h.shells {
		if t.ID == id && (t.HostID == "" || t.HostID != h.away) {
			c := &shellConn{hub: h, out: make(chan string, 8), done: make(chan struct{})}
			c.out <- "this is " + id + "\r\n$ "
			h.conns[id] = c
			return c, id, nil
		}
	}
	// A daemon says so on the stream.
	c := &shellConn{hub: h, done: make(chan struct{}), gone: true}
	return c, id, c.Close()
}

func (h *phoneShellHub) Call(ctx context.Context, method string, params, result any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case protocol.MethodTerminalList:
		h.lists++
		on := params.(protocol.TerminalListParams).HostID
		if during := h.during; during != nil && on != "" {
			h.mu.Unlock()
			during()
			h.mu.Lock()
		}
		if asked := h.asked; asked != nil && on == "" {
			h.mu.Unlock()
			asked()
			h.mu.Lock()
		}
		if h.noList != nil {
			return h.noList
		}
		if on != "" && on == h.away {
			return errors.New(on + " isn't connected")
		}
		return copyJSON(protocol.TerminalListResult{Sessions: slices.DeleteFunc(slices.Clone(h.shells), func(t protocol.TerminalSession) bool {
			return t.HostID != "" && t.HostID == h.away || on != "" && on != cmp.Or(t.HostID, "local")
		})}, result)
	case protocol.MethodTerminalClose:
		id := params.(protocol.IDParams).ID
		h.ended = append(h.ended, id)
		if ending := h.ending; ending != nil {
			h.mu.Unlock()
			ending()
			h.mu.Lock()
		}
		if h.fail != nil {
			return h.fail
		}
		if h.away != "" {
			return protocol.NewRPCError(protocol.ErrCodeNotFound, "terminal session not found", false)
		}
		h.shells = slices.DeleteFunc(h.shells, func(t protocol.TerminalSession) bool { return t.ID == id })
		return nil
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func (h *phoneShellHub) see(f func()) { h.mu.Lock(); defer h.mu.Unlock(); f() }

func phoneShells() []protocol.TerminalSession {
	return []protocol.TerminalSession{
		{ID: "term_a", ThreadID: "n1", Title: "first", Cwd: "/work/a", Running: true},
		{ID: "term_b", ThreadID: "n1", Title: "second", Cwd: "/work/b", Running: true, Foreground: "vim"},
		{ID: "term_c", Title: "at home", Cwd: "/home/u", Running: true},
		{ID: "term_d", ThreadID: "n1", Title: "long gone", Cwd: "/work/d"},
	}
}

type shellPhone struct {
	t   *testing.T
	hub *phoneShellHub
	st  *state.AppState
	sh  *Shell
	tt  *ui.Tester
}

func newShellPhone(t *testing.T) *shellPhone {
	t.Helper()
	st, sh, tt := navPhone(t)
	hub := &phoneShellHub{mockMobileBackend: st.Backend.(*mockMobileBackend), shells: phoneShells(), conns: make(map[string]*shellConn)}
	st.Backend = hub
	return &shellPhone{t, hub, st, sh, tt}
}

func (p *shellPhone) wait(what string, ok func() bool) {
	p.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		p.tt.Advance(20 * time.Millisecond)
		if time.Now().After(end) {
			p.t.Fatalf("no %s; the screen has %q", what, p.tt.Texts())
		}
	}
	advanceFrames(p.tt, 300*time.Millisecond)
}

func (p *shellPhone) screen() string {
	if sh := perHub(p.sh, newShellsUI).open[p.sh.Page.ID]; sh != nil && sh.Term.Peek() != nil {
		return sh.Term.Peek().Text()
	}
	return ""
}

func (p *shellPhone) shows(id string) {
	p.t.Helper()
	p.wait(id, func() bool { return strings.Contains(p.screen(), "this is "+id) && p.tt.HasText("Shell") })
}

func (p *shellPhone) typed(id string) (s string) {
	p.hub.see(func() { s = p.hub.conns[id].typed.String() })
	return
}

func TestPhoneShellsOfAThread(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openThread(p.st, "n1")
	p.tt.Frame()
	tapByLabel(t, p.tt, "Thread menu")
	advanceFrames(p.tt, 500*time.Millisecond)
	tapByLabel(t, p.tt, "Shells")
	p.wait("list", func() bool { return p.tt.HasText("first") })
	if p.tt.HasText("at home") || p.tt.HasText("long gone") {
		t.Errorf("the thread's shells are %q", p.tt.Texts())
	}
	tapByLabel(t, p.tt, "first")
	p.shows("term_a")

	tapByLabel(t, p.tt, "second")
	p.shows("term_b")
	tapByLabel(t, p.tt, "first")
	p.shows("term_a")
	p.hub.see(func() {
		if len(p.hub.opened) != 2 {
			t.Errorf("a shell that was open was attached to anew: %q", p.hub.opened)
		}
	})
	tapByLabel(t, p.tt, "New shell")
	p.shows("term_new4")
	p.hub.see(func() {
		if got := p.hub.shells[4]; got.ThreadID != "n1" || got.Cwd != "/work/a" {
			t.Errorf("the new shell is at %+v", got)
		}
	})

	// However many were shown, back leads to where the first was opened.
	tapByLabel(t, p.tt, "second")
	p.shows("term_b")
	back(p.tt)
	if p.sh.Page != (PageRef{shellsPage, threadShells + "n1"}) {
		t.Errorf("back shows %+v", p.sh.Page)
	}
}

// Android's back leaves the shell, though the terminal has the keyboard. Esc is
// typed with a key of its own.
func TestPhoneBackLeavesAShell(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, "")
	p.wait("list", func() bool { return p.tt.HasText("at home") })
	tapByLabel(t, p.tt, "at home")
	p.shows("term_c")
	p.tt.Click("Shell") // nothing: the header
	perHub(p.sh, newShellsUI).open[p.sh.Page.ID].View.Focus()
	p.tt.Frame()
	p.tt.Type("ls")
	p.wait("typing", func() bool { return p.typed("term_c") == "ls" })
	back(p.tt)
	if p.sh.Page != (PageRef{shellsPage, ""}) || p.typed("term_c") != "ls" {
		t.Errorf("back shows %+v and typed %q", p.sh.Page, p.typed("term_c"))
	}
}

func TestPhoneShellComesBackAfterALostLink(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a") // as after a restart of the app
	p.shows("term_a")
	p.wait("the thread's other shell", func() bool { return p.tt.HasText("second") && !p.tt.HasText("at home") })
	p.hub.see(func() { p.hub.fail = errors.New("no route to the hub"); _ = p.hub.conns["term_a"].Close() })
	p.wait("reason", func() bool { return p.tt.HasText("no route to the hub") && p.tt.HasText("Try again") })
	p.st.Connection = state.ConnReconnecting
	p.st.Touch(state.DomainConnection)
	p.wait("notice", func() bool { return p.tt.HasText("Not connected to the hub. The shell runs on.") })
	p.hub.see(func() { p.hub.fail, p.hub.opened = nil, nil })
	advanceFrames(p.tt, 2*time.Second)
	p.hub.see(func() {
		if len(p.hub.opened) != 0 {
			t.Error("it tries without a hub")
		}
	})
	p.st.Connection = state.ConnConnected
	p.st.Touch(state.DomainConnection)
	p.shows("term_a")
	p.wait("a working shell", func() bool { return !p.tt.HasText("Try again") && !p.tt.HasText("Reconnect") })
	p.hub.see(func() {
		for _, id := range p.hub.opened {
			if id != "term_a" {
				t.Errorf("it opened %q", p.hub.opened)
			}
		}
	})
}

// A shell that ended isn't replaced behind the user's back.
func TestPhoneShellThatEnded(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	p.hub.see(func() { code := 3; p.hub.conns["term_a"].exit = &code })
	_ = p.hub.conns["term_a"].Close()
	p.wait("its end", func() bool { return p.tt.HasText("Exited (3)") })
	advanceFrames(p.tt, 2*time.Second)
	p.hub.see(func() {
		if len(p.hub.opened) != 1 {
			t.Errorf("opened %q", p.hub.opened)
		}
	})

	// A new one takes its place, also while the list still has it.
	p.newInItsPlace()
	p.wait("a new shell", func() bool { return strings.Contains(p.screen(), "this is term_new") })
	if p.tt.HasText("first") {
		t.Error("the shell that ended is still there to switch to")
	}
	p.hub.see(func() { p.hub.opened = nil })

	// One that ended while the phone was away isn't on the hub any more.
	p.sh.openPage(shellsPage, listedShell+"term_c")
	p.shows("term_c")
	p.hub.see(func() {
		p.hub.shells = slices.DeleteFunc(p.hub.shells, func(t protocol.TerminalSession) bool { return t.ID == "term_c" })
		p.hub.opened = nil
		_ = p.hub.conns["term_c"].Close()
	})
	p.wait("the notice", func() bool { return p.tt.HasText("This shell has ended.") && p.tt.HasText("New shell") })
	advanceFrames(p.tt, 2*time.Second)
	p.openedOnly("term_c")
}

// newInItsPlace taps the "New shell" of a shell that ended, which is below the
// bar's + of the same name.
func (p *shellPhone) newInItsPlace() {
	var again ui.AccessInfo
	for _, a := range p.tt.AccessAll() {
		if a.Name == "New shell" && a.Bounds.Y > again.Bounds.Y {
			again = a
		}
	}
	p.tt.ClickAt(again.Bounds.Center())
}

// A shell of the hub's may belong to a thread of another machine. One that is
// started beside it, or in its place, is the hub's too. The first of a thread
// is on the thread's machine.
func TestPhoneStartsAShellWhereTheLastOneIs(t *testing.T) {
	p := newShellPhone(t)
	th := &p.st.Threads[0]
	th.HostID = "gpu"
	p.st.Hosts = append(p.st.Hosts, protocol.Host{ID: "gpu", Name: "gpu-node", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
	p.hub.shells = []protocol.TerminalSession{{ID: "term_h", HostID: "local", ThreadID: th.ID, Title: "near", Cwd: "/work", Running: true}}
	p.st.Touch(state.DomainData, state.DomainThreads)
	made := func(host string) (id string) {
		t.Helper()
		p.wait("a new shell", func() bool {
			p.hub.see(func() { id = p.hub.shells[len(p.hub.shells)-1].ID })
			return strings.Contains(p.screen(), "this is "+id)
		})
		p.hub.see(func() {
			if n := p.hub.shells[len(p.hub.shells)-1]; n.HostID != host || n.ThreadID != th.ID {
				t.Errorf("the new shell is %+v, want it on %q", n, host)
			}
		})
		return id
	}
	p.sh.openPage(shellsPage, listedShell+"term_h")
	p.shows("term_h")
	id := "term_h"
	for range 2 { // from one that is listed, and from one just started
		p.hub.see(func() { code := 0; p.hub.conns[id].exit = &code; _ = p.hub.conns[id].Close() })
		p.wait("its end", func() bool { return p.tt.HasText("Exited (0)") })
		p.newInItsPlace()
		p.restarted(id)
		id = made("local")
		tapByLabel(t, p.tt, "New shell")
		p.restarted(id)
		id = made("local")
	}

	p.hub.see(func() { p.hub.shells = nil })
	p.sh.openPage(shellsPage, threadShells+th.ID)
	p.wait("the choice", func() bool { _, ok := p.tt.Find("New shell on gpu-node"); return ok })
	tapByLabel(t, p.tt, "New shell on gpu-node")
	p.wait("the first shell", func() (ok bool) { p.hub.see(func() { ok = len(p.hub.shells) == 1 }); return ok })
	made("gpu")
}

// openedOnly checks what was opened since the test last looked.
func (p *shellPhone) openedOnly(want ...string) {
	p.t.Helper()
	p.hub.see(func() {
		if !slices.Equal(p.hub.opened, want) {
			p.t.Errorf("opened %q, want %q", p.hub.opened, want)
		}
		p.hub.opened = nil
	})
}

func (p *shellPhone) endedShells() (ids []string) {
	p.hub.see(func() { ids = slices.Clone(p.hub.ended) })
	return ids
}

// The hub doesn't know the shells of a machine that it doesn't reach, whether or
// not it noticed. They may run on, so they aren't called ended, can't be said to
// have been ended, and come back with the machine.
func TestPhoneShellOfAMachineThatIsAway(t *testing.T) {
	p := newShellPhone(t)
	p.st.Hosts = append(p.st.Hosts, protocol.Host{ID: "gpu", Name: "gpu-node", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
	p.hub.shells = append(p.hub.shells, protocol.TerminalSession{ID: "term_r", HostID: "gpu", Title: "far", Cwd: "/work", Running: true})
	p.sh.openPage(shellsPage, listedShell+"term_r")
	p.shows("term_r")
	p.wait("its machine", func() bool { return perHub(p.sh, newShellsUI).open[listedShell+"term_r"].machine() == "gpu" })

	p.hub.see(func() { p.hub.away = "gpu"; _ = p.hub.conns["term_r"].Close() })
	const away = "gpu-node doesn't answer. The shell may run on."
	p.wait("the notice", func() bool { return p.tt.HasText(away) && p.tt.HasText("Reconnect") })
	advanceFrames(p.tt, 5*time.Second)
	if !p.tt.HasText(away) {
		t.Errorf("the screen has %q", p.tt.Texts())
	}
	advanceFrames(p.tt, 2*time.Minute)
	p.hub.see(func() { p.hub.lists = 0 })
	advanceFrames(p.tt, time.Minute)
	p.hub.see(func() {
		if p.hub.lists < 1 || p.hub.lists > 5 { // the tester's clock runs ahead
			t.Errorf("asked %d times in about a minute", p.hub.lists)
		}
	})
	p.hub.see(func() { p.hub.away = "" })
	advanceFrames(p.tt, shellRetryMost+time.Second)
	p.shows("term_r")

	p.hub.see(func() { p.hub.away = "gpu" })
	tapByLabel(t, p.tt, "End shell")
	p.wait("the question", func() bool { return p.tt.HasText("End this shell?") })
	tapByLabel(t, p.tt, "End Shell")
	p.wait("the reason", func() bool { return p.tt.HasText("The shell couldn't be ended") })
	p.hub.see(func() { p.hub.away = "" })
	p.sh.openPage(shellsPage, "")
	perHub(p.sh, newShellsUI).load(p.st)
	p.wait("it in the list", func() bool { return p.tt.HasText("far") })
}

// A shell that is ended while it is looked for isn't attached to after.
func TestPhoneEndsAShellThatIsLookedFor(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	u := perHub(p.sh, newShellsUI)
	p.wait("its machine", func() bool { return u.open[listedShell+"term_a"].found })
	sh := u.open[listedShell+"term_a"]
	searched := false
	p.hub.see(func() {
		// Calls run on the UI thread here, so what End does comes in between.
		p.hub.during = func() { searched, sh.discard = true, true; sh.Detach(); delete(u.open, listedShell+"term_a") }
		p.hub.opened = nil
		p.hub.conns["term_a"].gone = true
		_ = p.hub.conns["term_a"].Close()
	})
	p.wait("a search", func() bool { return searched })
	advanceFrames(p.tt, time.Second)
	p.openedOnly()
	if sh.Term.Peek() != nil {
		t.Error("the shell that ended is attached to")
	}
}

// A search that a newer try has overtaken changes nothing.
func TestPhoneShellSearchThatIsOvertaken(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	u := perHub(p.sh, newShellsUI)
	p.wait("its machine", func() bool { return u.open[listedShell+"term_a"].found })
	sh := u.open[listedShell+"term_a"]
	searched := false
	p.hub.see(func() {
		p.hub.during = func() {
			if !searched {
				sh.tried = sh.tried.Add(time.Millisecond) // as attach does
				p.hub.see(func() { p.hub.shells = nil })
			}
			searched = true
		}
		p.hub.conns["term_a"].gone = true
		_ = p.hub.conns["term_a"].Close()
	})
	p.wait("a search", func() bool { return searched })
	advanceFrames(p.tt, 100*time.Millisecond)
	if sh.lost.Peek() || p.tt.HasText("This shell has ended.") {
		t.Error("the overtaken search says that the shell has ended")
	}
}

// A new shell that fails as the hub is switched asks the next one nothing.
func TestPhoneNewShellFailsAfterAHubSwitch(t *testing.T) {
	p := newShellPhone(t)
	p.hub.gate = make(chan struct{})
	p.sh.startShell(p.st, perHub(p.sh, newShellsUI), terminals.Place{Root: "/work/new"})
	p.wait("its page", func() bool { return p.tt.HasText("Connecting…") })
	old := perHub(p.sh, newShellsUI)
	p.st.ResetForHubSwitch()
	p.st.Touch(state.DomainConnection)
	advanceFrames(p.tt, time.Second)
	asked := old.asked
	p.hub.see(func() { p.hub.fail = errors.New("no hub") })
	close(p.hub.gate)
	time.Sleep(20 * time.Millisecond)
	advanceFrames(p.tt, time.Second)
	if old.asked != asked {
		t.Error("the last hub's page asked the next hub for shells")
	}
}

// If the hub's answer to a new shell is lost, it isn't made again unasked.
func TestPhoneNewShellWithoutAnAnswer(t *testing.T) {
	for _, leave := range []bool{false, true} {
		p := newShellPhone(t)
		p.hub.gate = make(chan struct{})
		p.sh.startShell(p.st, perHub(p.sh, newShellsUI), terminals.Place{Root: "/work/new"})
		p.wait("its page", func() bool { return p.tt.HasText("Connecting…") })
		page := p.sh.Page
		if leave {
			p.sh.openThread(p.st, "n1")
			advanceFrames(p.tt, 500*time.Millisecond)
		}
		p.hub.see(func() { p.hub.fail = errors.New("timeout") })
		close(p.hub.gate)
		if leave {
			p.wait("the answer", func() bool { return !perHub(p.sh, newShellsUI).open[page.ID].making.Peek() })
			p.sh.openPage(page.Key, page.ID)
		}
		p.hub.see(func() { p.hub.fail = nil })
		p.wait("the choice", func() bool { return p.tt.HasText("New shell") && !p.tt.HasText("Connecting…") })
		advanceFrames(p.tt, 5*time.Second)
		p.openedOnly("")
	}
}

// A new shell that can't be attached to is tried again, not made again.
func TestPhoneNewShellIsMadeOnce(t *testing.T) {
	p := newShellPhone(t)
	p.hub.noLink = errors.New("the link broke")
	u := perHub(p.sh, newShellsUI)
	p.sh.startShell(p.st, u, terminals.Place{Root: "/work/a"})
	p.wait("the reason", func() bool { return p.tt.HasText("the link broke") })
	p.hub.see(func() { p.hub.noLink = nil })
	tapByLabel(t, p.tt, "Try again")
	p.shows("term_new4")
	p.hub.see(func() {
		if len(p.hub.shells) != 5 || p.hub.opened[0] != "" || slices.Contains(p.hub.opened[1:], "") {
			t.Errorf("opened %q", p.hub.opened)
		}
	})
}

// What is ended, or left, before the hub has made it is neither lost nor made
// twice.
func TestPhoneLeavesAShellThatIsBeingMade(t *testing.T) {
	for _, end := range []bool{true, false} {
		p := newShellPhone(t)
		p.hub.gate = make(chan struct{})
		p.sh.openPage(shellsPage, "")
		p.wait("list", func() bool { return p.tt.HasText("at home") })
		p.sh.startShell(p.st, perHub(p.sh, newShellsUI), terminals.Place{Root: "/work/new"})
		p.wait("its page", func() bool { return p.tt.HasText("Connecting…") })
		if end {
			tapByLabel(t, p.tt, "End shell")
			p.wait("the list", func() bool { return p.sh.Page.ID == "" })
			close(p.hub.gate)
			p.wait("its end", func() bool { return slices.Equal(p.endedShells(), []string{"term_new4"}) })
			continue
		}
		page := p.sh.Page
		p.sh.openThread(p.st, "n1")
		advanceFrames(p.tt, 500*time.Millisecond)
		p.sh.openPage(page.Key, page.ID)
		p.wait("its page", func() bool { return p.tt.HasText("Connecting…") })
		close(p.hub.gate)
		p.shows("term_new4")
		p.openedOnly("", "term_new4")
		if len(p.endedShells()) != 0 {
			t.Errorf("ended %q", p.endedShells())
		}
	}
}

// Shells aren't watched once the page is left, and are there again after.
func TestPhoneLeavesTheShells(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	p.sh.switchShell(p.st, listedShell+"term_b")
	p.shows("term_b")
	p.openedOnly("term_a", "term_b")
	p.sh.openThread(p.st, "n1")
	p.wait("links to close", func() bool {
		open := 0
		p.hub.see(func() {
			for _, c := range p.hub.conns {
				select {
				case <-c.done:
				default:
					open++
				}
			}
		})
		return open == 0
	})
	p.sh.openPage(shellsPage, listedShell+"term_b")
	p.shows("term_b")
	p.openedOnly("term_b")
	if len(p.endedShells()) != 0 {
		t.Errorf("ended %q", p.endedShells())
	}
}

// A shell that is opened while the hub is away comes with the hub.
func TestPhoneShellOpenedOffline(t *testing.T) {
	p := newShellPhone(t)
	p.st.Connection = state.ConnReconnecting
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.wait("the notice", func() bool { return p.tt.HasText("Not connected to the hub. The shell runs on.") })
	advanceFrames(p.tt, 2*time.Second)
	p.openedOnly()
	p.st.Connection = state.ConnConnected
	p.st.Touch(state.DomainConnection)
	p.shows("term_a")
}

// Without an answer about what runs in a shell, ending it is asked about.
func TestPhoneAsksBeforeItEndsWhatItDoesNotKnow(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_b")
	p.shows("term_b")
	p.hub.see(func() { p.hub.noList = errors.New("timeout") })
	tapByLabel(t, p.tt, "End shell")
	p.wait("the question", func() bool { return p.tt.HasText("End this shell?") })
	if len(p.endedShells()) != 0 {
		t.Error("it ended before the answer")
	}
}

func TestPhoneEndsAShell(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, "")
	p.wait("list", func() bool { return p.tt.HasText("at home") })
	tapByLabel(t, p.tt, "second")
	p.shows("term_b")
	tapByLabel(t, p.tt, "End shell")
	p.wait("the question", func() bool { return p.tt.HasText("End vim?") })
	tapByLabel(t, p.tt, "End Shell")
	p.wait("the list", func() bool { return p.sh.Page == PageRef{shellsPage, ""} && !p.tt.HasText("second") })
	p.wait("its end", func() bool { var n int; p.hub.see(func() { n = len(p.hub.ended) }); return n == 1 })
	if p.tt.HasText("second") {
		t.Error("the shell that ended is listed")
	}

	// One that couldn't be ended is still there to reach.
	p.hub.see(func() { p.hub.fail = errors.New("the machine is away") })
	tapByLabel(t, p.tt, "End first")
	p.wait("the reason", func() bool { return p.tt.HasText("The shell couldn't be ended") && p.tt.HasText("first") })
}

// What was asked about a shell of one hub does nothing on the next, and what
// the shell still sends is shown nowhere.
func TestPhoneShellsStayOnTheirHub(t *testing.T) {
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_b")
	p.shows("term_b")
	old := perHub(p.sh, newShellsUI).open[listedShell+"term_b"]
	tapByLabel(t, p.tt, "End shell")
	p.wait("the question", func() bool { return p.st.Modal != nil })
	end := p.st.Modal.OnConfirm

	p.st.ResetForHubSwitch()
	p.st.Touch(state.DomainConnection)
	p.tt.Frame()
	end()
	advanceFrames(p.tt, 300*time.Millisecond)
	p.hub.see(func() {
		if len(p.hub.ended) != 0 {
			t.Errorf("ended %q on another hub", p.hub.ended)
		}
		select {
		case <-p.hub.conns["term_b"].done:
		default:
			t.Error("the link to the last hub's shell is still open")
		}
	})
	if old.Term.Peek() != nil || p.sh.Page.ID != "" || len(perHub(p.sh, newShellsUI).open) != 0 {
		t.Errorf("the last hub's shell is kept: page %+v", p.sh.Page)
	}
}

// The list that a new link asks for isn't asked of the next hub.
func TestPhoneAsksForShellsOnTheirHub(t *testing.T) {
	p := newShellPhone(t)
	sh, leave := NewShell(), false
	tt := ui.NewTester(func() {
		renderShellsPage(p.st, sh, "")
		ui.Watch(func() bool { _ = p.st.Track(state.DomainConnection); return p.st.Connection == state.ConnConnected }, func(up, _ bool) {
			if up && leave {
				p.st.ResetForHubSwitch()
				p.st.Connection = state.ConnConnected
			}
		})
	}, 390, 844)
	asked := func() (n int) { p.hub.see(func() { n = p.hub.lists }); return }
	connect := func(c state.ConnectionStatus) {
		p.st.Connection = c
		p.st.Touch(state.DomainConnection)
		advanceFrames(tt, 300*time.Millisecond)
	}
	connect(state.ConnReconnecting)
	before := asked()
	connect(state.ConnConnected)
	if n := asked(); n != before+1 {
		t.Fatalf("a new link asked %d times for the shells", n-before)
	}
	connect(state.ConnReconnecting)
	leave = true
	connect(state.ConnConnected)
	if n := asked(); n != before+1 {
		t.Error("the next hub was asked for the last one's page")
	}
}

func TestPhoneStartsNoShellOnADisabledMachine(t *testing.T) {
	p := newShellPhone(t)
	p.st.Hosts = append(p.st.Hosts, protocol.Host{ID: "gpu", Name: "gpu-node", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
	p.hub.shells = append(p.hub.shells, protocol.TerminalSession{ID: "term_r", HostID: "gpu", ThreadID: p.st.Threads[0].ID, Title: "far", Cwd: "/work", Running: true})
	p.st.Threads[0].HostID = "gpu"
	p.st.Touch(state.DomainData, state.DomainThreads)
	p.sh.openPage(shellsPage, "")
	p.wait("the machine", func() bool { _, ok := p.tt.Find("New shell on gpu-node"); return ok })
	p.st.Hosts[len(p.st.Hosts)-1].Enabled = false
	p.st.Touch(state.DomainData)
	p.wait("the machine to go", func() bool { _, ok := p.tt.Find("New shell on gpu-node"); return !ok })
	p.sh.openPage(shellsPage, threadShells+p.st.Threads[0].ID)
	p.wait("the reason", func() bool {
		return p.tt.HasText("gpu-node is disabled, so shells can't be started there.") && !p.tt.HasText("New shell")
	})

	// Nor from a shell that was open.
	tapByLabel(t, p.tt, "far")
	p.shows("term_r")
	tapByLabel(t, p.tt, "New shell")
	if !hasToast(p.st, "gpu-node is disabled") || p.sh.Page.ID != listedShell+"term_r" {
		t.Errorf("a new shell was asked for: %+v", p.sh.Page)
	}
	p.hub.see(func() { code := 0; p.hub.conns["term_r"].exit = &code })
	_ = p.hub.conns["term_r"].Close()
	p.st.Toasts = nil
	p.wait("its end", func() bool { return p.tt.HasText("Exited (0)") })
	p.newInItsPlace()
	advanceFrames(p.tt, 300*time.Millisecond)
	if !hasToast(p.st, "gpu-node is disabled") || perHub(p.sh, newShellsUI).open[listedShell+"term_r"].ID.Peek() != "term_r" {
		t.Error("the shell that ended made way for one that can't be")
	}
	p.hub.see(func() {
		if slices.Contains(p.hub.opened, "") {
			t.Error("a new shell was asked for")
		}
	})
}

// shellScene shows the page of the shells in the gallery, with item open.
func shellScene(item string, then func(g *mobileGallery)) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		hub := &phoneShellHub{mockMobileBackend: g.be, conns: make(map[string]*shellConn)}
		for _, t := range phoneShells() {
			if t.ThreadID != "" {
				t.ThreadID = g.st.Threads[0].ID
			}
			hub.shells = append(hub.shells, t)
		}
		g.st.Backend = hub
		g.sh.openPage(shellsPage, item)
		g.settle()
		if c := hub.conns[strings.TrimPrefix(item, listedShell)]; c != nil {
			c.out <- "\x1b[2J\x1b[H\x1b[1;32mdeploy@builder\x1b[0m:\x1b[1;34m~/work/nova\x1b[0m$ go test ./internal/ui/mobile\r\n\x1b[32mok\x1b[0m  \tnova/internal/ui/mobile\t24.1s\r\n\x1b[31mFAIL\x1b[0m\tnova/internal/ui/panes\t0.8s\r\n\x1b[1;32mdeploy@builder\x1b[0m:\x1b[1;34m~/work/nova\x1b[0m$ "
		}
		if then != nil {
			then(g)
		}
		g.settle()
	}
}
