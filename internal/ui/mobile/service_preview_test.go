package mobile

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// previewHub has servers, and says what is done with their ports.
type previewHub struct {
	*mockMobileBackend
	mu    sync.Mutex
	did   []string
	ports []protocol.ListeningPort
	fail  error
	pages []string      // that were shown
	gate  chan struct{} // holds back a port that is carried over, if set
}

func (h *previewHub) do(what string) {
	h.mu.Lock()
	h.did = append(h.did, what)
	h.mu.Unlock()
}

func (h *previewHub) all() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.did, ", ")
}

func (h *previewHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodPortsList {
		h.mu.Lock()
		defer h.mu.Unlock()
		p := params.(protocol.PortsListParams)
		h.did = append(h.did, "list "+p.ThreadID+" "+p.WorktreePath+" on "+p.HostID)
		*result.(*protocol.PortsListResult) = protocol.PortsListResult{Ports: h.ports}
		return h.fail
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func (h *previewHub) GuardPort(_ context.Context, hostID string, port int) (func(url.URL) string, func(), error) {
	h.mu.Lock()
	gate, fail := h.gate, h.fail
	h.mu.Unlock()
	what := fmt.Sprintf("%d on %q", port, hostID)
	h.do("open " + what)
	if gate != nil {
		<-gate
	}
	return func(page url.URL) string {
		h.do("show " + what)
		h.mu.Lock()
		h.pages = append(h.pages, page.String())
		h.mu.Unlock()
		return "http://127.0.0.1:1/x"
	}, func() { h.do("close " + what) }, fail
}

func newPreviewPhone(t *testing.T) (*shellPhone, *previewHub) {
	t.Helper()
	st, sh, tt := navPhone(t)
	hub := &previewHub{mockMobileBackend: st.Backend.(*mockMobileBackend), ports: []protocol.ListeningPort{{Port: 3000, Command: "node", Cwd: "/w/app", URL: "http://127.0.0.1:3000"}}}
	st.Backend = hub
	st.UpsertHost(protocol.Host{ID: "vps", Name: "builder", Status: protocol.HostStatusOnline, Enabled: true})
	sh.previewCookies.clear = func() error { hub.do("clear cookies"); return nil }
	return &shellPhone{t: t, st: st, sh: sh, tt: tt}, hub
}

func (p *shellPhone) moveThread(id, hostID string) {
	i := slices.IndexFunc(p.st.Threads, func(th protocol.Thread) bool { return th.ID == id })
	p.st.Threads[i].HostID, p.st.Threads[i].WorktreePath = hostID, "/w"
	p.st.Touch(state.DomainThreads)
	p.tt.Frame()
}

func TestPhonePreviewOfAThreadsServer(t *testing.T) {
	p, hub := newPreviewPhone(t)
	p.moveThread("n1", "vps")
	p.sh.openThread(p.st, "n1")
	p.tt.Frame()
	tapByLabel(t, p.tt, "Thread menu")
	advanceFrames(p.tt, 400*time.Millisecond)
	tapByLabel(t, p.tt, "Preview")
	p.wait("the port", func() bool { return p.tt.HasText(":3000 node") && p.tt.HasText("Ports on builder") })
	tapByLabel(t, p.tt, ":3000 node")
	p.wait("the page", func() bool { return strings.Contains(hub.all(), "show") })
	if got, want := hub.all(), `list n1 /w on vps, clear cookies, open 3000 on "vps", show 3000 on "vps"`; got != want {
		t.Errorf("it did %s, want %s", got, want)
	}
	if !p.tt.HasText(":3000 on builder") || !p.tt.HasText("Port 3000") {
		t.Errorf("it shows %q", p.tt.Texts())
	}
	// The way back leads to the ports, and then to the chat. The port stays open
	// for a page that is shown again.
	back(p.tt)
	p.wait("the ports", func() bool { return p.tt.HasText(":3000 node") })
	hub.mu.Lock()
	hub.did = nil
	hub.mu.Unlock()
	tapByLabel(t, p.tt, ":3000 node")
	p.wait("the page again", func() bool { return strings.Contains(hub.all(), "show") })
	if got := hub.all(); strings.Contains(got, "clear") || strings.Contains(got, "open") || strings.Contains(got, "close") {
		t.Errorf("shown again, it did %s", got)
	}
	back(p.tt)
	back(p.tt)
	if p.sh.ActiveThreadID != "n1" {
		t.Errorf("back leads to %q", p.sh.ActiveThreadID)
	}
}

// Nothing of one machine is there for the page of another: its ports are closed
// and the cookies cleared before a port of the next one is opened.
func TestPhonePreviewOfAnotherMachineOrHub(t *testing.T) {
	p, hub := newPreviewPhone(t)
	p.moveThread("n1", "vps")
	p.moveThread("n2", "")
	p.sh.openPage(previewPage, "n1?3000")
	p.wait("the page", func() bool { return strings.Contains(hub.all(), "show") })
	p.sh.openPage(previewPage, "n1?8080")
	p.wait("another port's page", func() bool { return strings.HasSuffix(hub.all(), `open 8080 on "vps", show 8080 on "vps"`) })
	p.sh.openPage(previewPage, "n2?3000")
	p.wait("the other machine's page", func() bool { return strings.Contains(hub.all(), `show 3000 on ""`) })
	first := `clear cookies, open 3000 on "vps", show 3000 on "vps", open 8080 on "vps", show 8080 on "vps", `
	second := `clear cookies, open 3000 on "", show 3000 on ""`
	// Both ports are closed, in any order, before the cookies are cleared.
	got := strings.TrimPrefix(hub.all(), first)
	ports, rest, _ := strings.Cut(got, second)
	if got == hub.all() || rest != "" || len(ports) != 2*len(`close 3000 on "vps", `) || !strings.Contains(ports, `close 3000 on "vps", `) || !strings.Contains(ports, `close 8080 on "vps", `) {
		t.Fatalf("it did %s", hub.all())
	}
	// Also when the thread moves while its page is shown.
	p.moveThread("n2", "vps")
	p.wait("the page on the new machine", func() bool {
		return strings.HasSuffix(hub.all(), `clear cookies, open 3000 on "vps", show 3000 on "vps"`)
	})
	// The next hub can have a machine with the same ID.
	p.st.ActiveHub.ID = "other-hub"
	p.st.Touch(state.DomainData)
	p.tt.Frame()
	if !strings.HasSuffix(hub.all(), `close 3000 on "vps"`) {
		t.Fatalf("leaving the hub, it did %s", hub.all())
	}
	p.sh.openPage(previewPage, "n1?3000")
	p.wait("the other hub's page", func() bool {
		return strings.HasSuffix(hub.all(), `close 3000 on "vps", clear cookies, open 3000 on "vps", show 3000 on "vps"`)
	})
}

// A port that is ready only once the hub was left is closed, and not shown.
func TestPhonePreviewReadyAfterItsHubWasLeft(t *testing.T) {
	p, hub := newPreviewPhone(t)
	hub.gate = make(chan struct{})
	p.moveThread("n1", "vps")
	p.sh.openPage(previewPage, "n1?3000")
	p.wait("the request", func() bool { return strings.Contains(hub.all(), "open") })
	p.st.ActiveHub.ID = "other-hub"
	p.st.Touch(state.DomainData)
	p.tt.Frame()
	close(hub.gate)
	p.wait("the end", func() bool { return strings.Contains(hub.all(), "close") })
	if strings.Contains(hub.all(), "show") {
		t.Errorf("it did %s", hub.all())
	}
}

// A hub that is paired anew at the address of another can keep its ID.
func TestPhonePreviewOfAHubPairedInPlaceOfAnother(t *testing.T) {
	p, hub := newPreviewPhone(t)
	p.moveThread("n2", "")
	p.sh.openPage(previewPage, "n2?3000")
	p.wait("the page", func() bool { return strings.Contains(hub.all(), "show") })
	threads := slices.Clone(p.st.Threads)
	p.st.SwitchToHub(p.st.ActiveHub)
	p.st.Threads, p.st.Backend = threads, hub
	p.st.Connection = state.ConnConnected
	p.st.Touch(state.DomainData, state.DomainThreads, state.DomainConnection)
	p.tt.Frame()
	p.sh.openPage(previewPage, "n2?3000")
	p.wait("its page", func() bool {
		return strings.HasSuffix(hub.all(), `close 3000 on "", clear cookies, open 3000 on "", show 3000 on ""`)
	})
}

// While the phone has no hub, a thread that moves takes its page off the
// screen, or the request for it, and the new machine's comes with the hub.
func TestPhonePreviewOfAThreadThatMovesOffline(t *testing.T) {
	for _, pending := range []bool{false, true} {
		p, hub := newPreviewPhone(t)
		gate := make(chan struct{})
		if pending {
			hub.gate = gate
		}
		p.moveThread("n1", "vps")
		p.sh.openPage(previewPage, "n1?3000")
		p.wait("the port", func() bool { return strings.Contains(hub.all(), map[bool]string{true: "open", false: "show"}[pending]) })
		p.st.Connection = state.ConnReconnecting
		p.st.Touch(state.DomainConnection)
		p.moveThread("n1", "")
		close(gate)
		p.wait("the end", func() bool { return strings.HasSuffix(hub.all(), `close 3000 on "vps"`) })
		if u := perHub(p.sh, newPreviewUI); u.page.Peek() != (previewed{}) || !p.tt.HasText("Not connected to the hub.") {
			t.Errorf("pending %t: it still has %+v and shows %q", pending, u.page.Peek(), p.tt.Texts())
		}
		p.st.Connection = state.ConnConnected
		p.st.Touch(state.DomainConnection)
		p.wait("the new machine's page", func() bool {
			return strings.HasSuffix(hub.all(), `close 3000 on "vps", clear cookies, open 3000 on "", show 3000 on ""`)
		})
	}
}

// The ports of the machine that a thread has left aren't those of the next.
func TestPhonePreviewPortsOfAThreadThatMoves(t *testing.T) {
	p, hub := newPreviewPhone(t)
	p.moveThread("n1", "vps")
	p.sh.openPage(previewPage, "n1")
	p.wait("the ports", func() bool { return p.tt.HasText(":3000 node") })
	p.st.Connection = state.ConnReconnecting
	p.st.Touch(state.DomainConnection)
	p.moveThread("n1", "")
	if p.tt.HasText(":3000 node") {
		t.Error("the old machine's ports stay")
	}
	hub.mu.Lock()
	hub.ports = []protocol.ListeningPort{{Port: 4000, Command: "go"}}
	hub.mu.Unlock()
	p.st.Connection = state.ConnConnected
	p.st.Touch(state.DomainConnection)
	p.wait("the new ports", func() bool { return p.tt.HasText(":4000 go") && !p.tt.HasText(":3000 node") })
	hub.mu.Lock()
	hub.ports = []protocol.ListeningPort{{Port: 5000, Command: "go"}}
	hub.mu.Unlock()
	p.moveThread("n1", "vps")
	p.wait("those after a move", func() bool { return p.tt.HasText(":5000 go") && !p.tt.HasText(":4000 go") })
	// An answer for the machine before, whenever it comes, isn't shown.
	u := perHub(p.sh, newPreviewUI)
	late := u.ports.Peek()
	late.of.hostID = ""
	u.ports.Set(late)
	p.tt.Frame()
	if p.tt.HasText(":5000 go") {
		t.Error("another machine's ports are shown")
	}
	// Nor why that one couldn't be asked.
	hub.mu.Lock()
	hub.fail = errors.New("no answer")
	hub.mu.Unlock()
	p.moveThread("n1", "")
	p.wait("the reason", func() bool { return p.tt.HasText("The ports couldn't be listed. no answer") })
	if !strings.HasSuffix(hub.all(), "list n1 /w on local") {
		t.Errorf("it asks for %s", hub.all())
	}
	failed := u.ports.Peek()
	failed.of.hostID = "vps"
	u.ports.Set(failed)
	p.tt.Frame()
	if p.tt.HasText("The ports couldn't be listed. no answer") || !p.tt.HasText("Looking for servers…") {
		t.Errorf("another machine's problem is shown: %q", p.tt.Texts())
	}
}

// What a screen was about to ask isn't asked once it is gone, or of another hub.
func TestPhonePreviewAsksOnlyItsOwnHub(t *testing.T) {
	st, _, _ := navPhone(t)
	asked := 0
	var soon func(func())
	there := ui.NewSignal(true)
	tt := ui.NewTester(func() { ui.Show(there.Get, func() { soon = whileShown(st) }) }, 100, 100)
	defer tt.Close()
	ask := func() { soon(func() { asked++ }) }
	ask()
	tt.Frame()
	if asked != 1 {
		t.Fatalf("asked %d times", asked)
	}
	ask()
	st.SetActiveHub(state.HubProfileView{ID: "other-hub"})
	tt.Frame()
	ask()
	there.Set(false)
	tt.Frame()
	if asked != 1 {
		t.Errorf("asked %d times after the hub changed and the screen went", asked)
	}
}

// Without its cookies cleared, nothing is opened, now or later.
func TestPhonePreviewNeedsClearedCookies(t *testing.T) {
	p, hub := newPreviewPhone(t)
	p.moveThread("n1", "vps")
	broken := p.sh.previewCookies.clear
	p.sh.previewCookies.clear = func() error { return errors.New("the store is busy") }
	p.sh.openPage(previewPage, "n1?3000")
	p.wait("the reason", func() bool {
		return p.tt.HasText("Can't show port 3000 on builder") && p.tt.HasText("the store is busy")
	})
	if hub.all() != "" {
		t.Fatalf("it did %s", hub.all())
	}
	p.sh.previewCookies.clear = broken
	tapByLabel(t, p.tt, "Try Again")
	p.wait("the page", func() bool {
		return strings.HasPrefix(hub.all(), "clear cookies, open") && strings.Contains(hub.all(), "show")
	})
	// A request for the last machine that comes late clears nothing of this one.
	late := p.sh.previewCookies.next.Load()
	p.sh.previewCookies.next.Add(1)
	if err := p.sh.previewCookies.ready("another", late); err == nil {
		t.Error("a late request clears the cookies")
	}
}

func TestPhonePreviewOfATypedPort(t *testing.T) {
	p, hub := newPreviewPhone(t)
	hub.ports = nil
	p.tt.Resize(320, 640)
	p.sh.openPage(previewPage, "n1")
	p.wait("no servers", func() bool { return p.tt.HasText("No listening dev servers detected") })
	u := perHub(p.sh, newPreviewUI)
	u.typed.Set("70000")
	p.tt.Frame()
	if err := p.tt.Click("Open"); err == nil && p.sh.Page.ID != "n1" {
		t.Errorf("it opens %q", p.sh.Page.ID)
	}
	u.typed.Set(":8080")
	p.tt.Frame()
	tapByLabel(t, p.tt, "Open")
	p.wait("the page", func() bool { return strings.Contains(hub.all(), `show 8080 on ""`) })
}

func TestPreviewLinks(t *testing.T) {
	const at = "http://127.0.0.1:3000/.nova-preview/x"
	for link, want := range map[string][2]bool{
		"http://127.0.0.1:3000/a":     {true, false},
		"http://127.0.0.1:3001/a":     {false, false}, // another app could wait there for the cookie
		"http://127.0.0.1:3000@evil/": {false, true},
		"http://localhost:3000/":      {false, false},
		"https://127.0.0.1:3000/":     {false, false},
		"https://example.com/":        {false, true},
		"file:///etc/hosts":           {false, false},
		"about:blank":                 {false, false},
	} {
		if stays, leaves := previewLink(at, link); [2]bool{stays, leaves} != want {
			t.Errorf("%s: stays %t, leaves %t", link, stays, leaves)
		}
	}
}

// previewScene shows the page of the first thread's servers, or of a port.
func previewScene(item string, then func(g *mobileGallery, hub *previewHub)) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		hub := &previewHub{mockMobileBackend: g.be, ports: []protocol.ListeningPort{
			{Port: 3000, Command: "node", Cwd: "/home/dev/work/glitched-nova/web"}, {Port: 8080, Command: "go", Cwd: "/home/dev/work/glitched-nova"}}}
		g.sh.previewCookies.clear = func() error { return nil }
		g.st.Backend = hub
		g.tt.Resize(320, 640)
		if then != nil {
			then(g, hub)
		}
		g.sh.openPage(previewPage, g.st.Threads[0].ID+item)
		g.settle()
	}
}
