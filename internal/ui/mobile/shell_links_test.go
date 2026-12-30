package mobile

import (
	"context"
	"errors"
	"net/url"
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

// chatWithCommand shows a chat whose last message has a command in it.
func chatWithCommand(t *testing.T, code string) *shellPhone {
	t.Helper()
	p := newShellPhone(t)
	now := time.Now().Add(time.Hour)
	p.st.ActiveMessages["n1"] = []protocol.Message{{ID: "cmd", ThreadID: "n1", Role: protocol.RoleAssistant, Status: "complete", Text: "Run this:\n\n" + code, CreatedAt: now, UpdatedAt: now}}
	p.sh.openThread(p.st, "n1")
	advanceFrames(p.tt, 300*time.Millisecond)
	return p
}

const shellCommand = "```sh\n$ go test ./...\n```"

func TestPhoneSendsACommandToAShell(t *testing.T) {
	p := chatWithCommand(t, shellCommand)
	tapByLabel(t, p.tt, "Send to terminal")
	p.shows("term_a") // in term_b runs vim
	p.wait("the command", func() bool { return p.typed("term_a") == "go test ./..." })
	back(p.tt)
	if p.sh.currentChatThreadID(p.st) != "n1" {
		t.Error("back doesn't lead to the chat")
	}

	// And again, to the same shell, which was left since.
	tapByLabel(t, p.tt, "Send to terminal")
	p.shows("term_a")
	p.wait("the command", func() bool { return p.typed("term_a") == "go test ./..." })
}

func TestPhoneSendsACommandToANewShell(t *testing.T) {
	p := chatWithCommand(t, shellCommand)
	p.hub.see(func() { p.hub.shells[0].Foreground = "less" })
	tapByLabel(t, p.tt, "Send to terminal")
	p.shows("term_new4")
	p.wait("the command", func() bool { return p.typed("term_new4") == "go test ./..." })
	p.hub.see(func() {
		if got := p.hub.shells[4].ThreadID; got != "n1" {
			t.Errorf("the shell is of thread %q", got)
		}
	})
}

func TestPhoneSendsNoCommand(t *testing.T) {
	p := chatWithCommand(t, "```go\nfmt.Println()\n```")
	if _, ok := p.tt.Find("Send to terminal"); ok {
		t.Error("Go code can be sent")
	}

	p = chatWithCommand(t, shellCommand)
	p.hub.see(func() { p.hub.noList = errors.New("no answer") })
	tapByLabel(t, p.tt, "Send to terminal")
	advanceFrames(p.tt, 300*time.Millisecond)
	if p.sh.Page.Key == shellsPage || len(p.st.Toasts) != 1 || p.st.Toasts[0].Kind != state.ToastError {
		t.Errorf("without a list: page %+v, toasts %+v", p.sh.Page, p.st.Toasts)
	}
}

func TestPhoneSendsNothingOnceTheUserWentOn(t *testing.T) {
	p := chatWithCommand(t, shellCommand)
	p.hub.asked = sync.OnceFunc(func() { p.sh.openThread(p.st, "n2") })
	tapByLabel(t, p.tt, "Send to terminal")
	advanceFrames(p.tt, 300*time.Millisecond)
	if p.sh.currentChatThreadID(p.st) != "n2" {
		t.Errorf("the page is %+v", p.sh.Page)
	}
}

// hold holds the word at a cell of the shell's output.
func (p *shellPhone) hold(sh *phoneShell, col, row int) {
	p.t.Helper()
	view := sh.View.Bounds()
	h, top, ok := sh.Term.Peek().RowMetrics()
	if !ok {
		p.t.Fatal("the terminal isn't drawn")
	}
	w := (view.W - 2*top) / float32(sh.Term.Peek().Viewport().Cols+1)
	at := ui.Point{X: view.X + top + (float32(col)+0.5)*w, Y: view.Y + top + (float32(row)+0.5)*h}
	p.tt.FingerDown(at)
	p.tt.Advance(time.Second)
	p.tt.FingerUp(at)
	advanceFrames(p.tt, 100*time.Millisecond)
}

func TestPhoneOpensLinksOfAShell(t *testing.T) {
	p, sh := openShellPhone(t)
	var opened []string
	was := p.st.OnOpenWorkspaceFile
	p.st.OnOpenWorkspaceFile = func(thread, path string, line int) string {
		opened = append(opened, thread+" "+path)
		return was(thread, path, line)
	}
	long := strings.Repeat("deep/", 20) + "row.go"
	p.hub.conns["term_a"].out <- "\x1b[2J\x1b[Hui/row.go:42:7: undefined\r\nhttps://example.com/docs\r\nhttp://localhost:5173/\r\nplain\r\n" + long + ":9 is long"
	p.wait("output", func() bool { return strings.Contains(p.screen(), "is long") })

	button := func(col, row int, want string) {
		t.Helper()
		p.hold(sh, col, row)
		if got := sh.Link.Peek(); want != "" && !strings.HasSuffix(want, got) {
			t.Errorf("held is %q", got)
		}
		for _, kind := range []string{"Open file ", "Open link "} {
			_, ok := p.tt.Find(kind + sh.Link.Peek())
			if is := strings.HasPrefix(want, kind); ok != is {
				t.Errorf("at %d:%d %q is there: %v", col, row, kind, ok)
			}
		}
	}
	button(3, 2, "")
	button(2, 3, "")
	button(4, 4, "Open file "+long+":9")
	button(12, 1, "Open link https://example.com/docs")
	tapByLabel(t, p.tt, "Open link https://example.com/docs")
	if got := p.tt.OpenedURLs(); len(got) != 1 || got[0] != "https://example.com/docs" {
		t.Errorf("opened %q", got)
	}
	button(4, 0, "Open file ui/row.go:42:7")
	tapByLabel(t, p.tt, "Open file ui/row.go:42:7")
	advanceFrames(p.tt, 300*time.Millisecond)
	if len(opened) != 1 || opened[0] != "n1 ui/row.go" || parseFileAt(p.sh.Page.ID).line != 42 {
		t.Errorf("opened %q, and the page is %+v", opened, p.sh.Page)
	}
	back(p.tt)
	p.shows("term_a")
}

// A row that a link fills may be the end of its line, or go on in the next row.
func TestPhoneLinkAtTheEdgeOfAShell(t *testing.T) {
	p, sh := openShellPhone(t)
	cols := sh.Term.Peek().Viewport().Cols
	link := "https://example.com:8443/"
	link += strings.Repeat("p", cols-len(link))
	path := "ui/" + strings.Repeat("r", cols-3-len(".go:4")) + ".go:42"
	p.hub.conns["term_a"].out <- "\x1b[2J\x1b[H" + link + "\r\ndone\r\n" + path + "\r\nend"
	p.wait("output", func() bool { return strings.Contains(p.screen(), "end") })
	for row, want := range map[int]string{0: link, 1: "done", 2: path} {
		if p.hold(sh, 2+row%2, row); row == 0 {
			p.hold(sh, 12, row) // example.com
		}
		if got := sh.Link.Peek(); got != want {
			t.Errorf("row %d is of %q, want %q", row, got, want)
		}
	}

	// With the same rows as one line, neither is certain.
	p.hub.conns["term_a"].out <- "\r\n" + link + "done\r\nend of both"
	p.wait("output", func() bool { return strings.Contains(p.screen(), "end of both") })
	sh.Term.Peek().ClearSelection()
	advanceFrames(p.tt, 100*time.Millisecond)
	for _, row := range []int{0, 5} {
		if p.hold(sh, 12, row); sh.Link.Peek() != "" {
			t.Errorf("row %d is of %q", row, sh.Link.Peek())
		}
	}
}

func TestPhoneSendsSeveralLinesAsOne(t *testing.T) {
	for code, want := range map[string]string{
		"cd ui\ngo test ./...": "cd ui && go test ./...",
		"cat <<E\na 'b'\nE":    `eval "$(printf 'cat <<E\na \047b\047\nE')"`,
		"printf hello\\ ":      "printf hello\\ ", // one is sent as it is
	} {
		p := chatWithCommand(t, "```sh\n"+code+"\n```")
		tapByLabel(t, p.tt, "Send to terminal")
		p.shows("term_a")
		p.wait("the command", func() bool { return p.typed("term_a") == want })
	}
}

func TestPhoneOpensOnlyWhatItReaches(t *testing.T) {
	for link, want := range map[string]bool{
		"https://example.com/a": true, "mailto:a@b.c": true, "http://192.168.1.4:3000": true,
		"http://localhost:5173/": false, "http://LOCALHOST./": false, "http://app.localhost": false, "http://127.0.0.2": false,
		"http://[::1]:80/": false, "http://0.0.0.0:8080": false, "http://127.1/": false, "http://2130706433": false, "http://0x7f000001": false,
		"http://ｌｏｃａｌｈｏｓｔ:3000/": false, "http://127。0。0。1/": false, "https://bücher.example/": true, "http://my_box.example": true, "https://": false, "file:///etc/passwd": false, "ui/row.go": false,
	} {
		if got := phoneOpens(link); got != want {
			t.Errorf("%s: %v", link, got)
		}
	}
}

// serverShells is a hub with shells and servers.
type serverShells struct {
	*phoneShellHub
	servers *previewHub
}

func (h *serverShells) GuardPort(ctx context.Context, hostID string, port int) (func(url.URL) string, func(), error) {
	return h.servers.GuardPort(ctx, hostID, port)
}

// newServerPhone shows the shell term_a of n1, on a hub with servers.
func newServerPhone(t *testing.T) (*shellPhone, *phoneShell, func(n int) string) {
	t.Helper()
	p, hub := newShellPhone(t), &previewHub{}
	p.st.Backend = &serverShells{p.hub, hub}
	p.st.UpsertHost(protocol.Host{ID: "vps", Name: "builder", Status: protocol.HostStatusOnline, Enabled: true})
	p.sh.previewCookies.clear = func() error { return nil }
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	page := func(n int) string { // the one that was shown as the nth, without its server
		t.Helper()
		var got []string
		p.wait("the page", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			got = slices.Clone(hub.pages)
			return len(got) >= n
		})
		if len(got) != n {
			t.Fatalf("shown %q", got)
		}
		return strings.TrimPrefix(got[n-1], "http://")
	}
	return p, perHub(p.sh, newShellsUI).open[listedShell+"term_a"], page
}

// A server that a shell or a chat names is on the machine of the thread, so it
// is shown in the Preview, and not by the phone's browser.
func TestPhoneOpensServersInThePreview(t *testing.T) {
	const link = "http://[::1]:5173/a%2Fb?token=made-up#top"
	p, sh, page := newServerPhone(t)
	p.hub.conns["term_a"].out <- "\x1b[2J\x1b[H" + link + "\r\nhttps://localhost:5174/ is ready"
	p.wait("output", func() bool { return strings.Contains(p.screen(), "is ready") })

	p.hold(sh, 12, 1)
	if _, ok := p.tt.Find("Open in Preview " + sh.Link.Peek()); ok || sh.Link.Peek() == "" {
		t.Errorf("a server with TLS can be opened: %q", sh.Link.Peek())
	}
	p.hold(sh, 15, 0)
	tapByLabel(t, p.tt, "Open in Preview "+link)
	if got := page(1); got != "/a%2Fb?token=made-up#top" || !p.tt.HasText("Port 5173") {
		t.Errorf("shown %q", got)
	}
	if strings.Contains(p.sh.Page.ID, "made-up") || p.sh.Page.thread() != "n1" {
		t.Errorf("the phone saves %q", p.sh.Page.ID)
	}

	// Each page on the way back is the one that it was.
	open := func(id string) {
		p.sh.openThread(p.st, id)
		advanceFrames(p.tt, 200*time.Millisecond)
	}
	open("n1")
	p.sh.MarkdownOpts.OnLink("http://127.0.0.1:5173/chat")
	if got := page(2); got != "/chat" {
		t.Errorf("the chat shows %q", got)
	}
	p.sh.openPage(previewPage, "n1?5173")
	if got := page(3); got != "/" {
		t.Errorf("the port alone shows %q", got)
	}
	back(p.tt)
	if got := page(4); got != "/chat" {
		t.Errorf("back leads to %q", got)
	}
	back(p.tt)
	back(p.tt)
	if got := page(5); got != "/a%2Fb?token=made-up#top" {
		t.Errorf("back leads to %q", got)
	}
	back(p.tt)
	p.shows("term_a")

	open("n1")
	for _, link := range []string{"https://localhost:5173/?token=made-up", "http://127.1/", "http://localhost:0", "https://localhost/a%", `http://localhost\a`} {
		p.sh.MarkdownOpts.OnLink(link)
		advanceFrames(p.tt, 100*time.Millisecond)
	}
	if got := p.tt.OpenedURLs(); len(got) != 0 || !p.tt.HasText("The phone can't open this link") {
		t.Errorf("the phone's browser got %q", got)
	}
	p.sh.MarkdownOpts.OnLink("https://example.com/100%")
	if got := p.tt.OpenedURLs(); len(got) != 1 {
		t.Errorf("the phone's browser got %q", got)
	}

	// An address is kept for the way back only.
	p.sh.openTab(TabInbox)
	p.tt.Frame()
	p.sh.openServerLink(p.st, "n1", "http://localhost:5173/last")
	if got := page(6); got != "/last" || len(perHub(p.sh, newPreviewUI).links) != 1 {
		t.Errorf("shown %q, and it keeps %v", got, perHub(p.sh, newPreviewUI).links)
	}
}

// A page is one of the machine that its link was of: another one gets neither
// its path nor a login in it.
func TestPhoneKeepsALinkFromAnotherMachine(t *testing.T) {
	p, _, page := newServerPhone(t)
	p.sh.openServerLink(p.st, "n1", "http://localhost:5173/a?token=made-up")
	if got := page(1); got != "/a?token=made-up" {
		t.Fatalf("shown %q", got)
	}
	p.moveThread("n1", "vps")
	if got := page(2); got != "/" {
		t.Errorf("the other machine is asked for %q", got)
	}
}

// The phone has saved a page of a thread that it doesn't know, or not yet.
func TestPhonePreviewOfAnUnknownThread(t *testing.T) {
	p, _, page := newServerPhone(t)
	i := slices.IndexFunc(p.st.Threads, func(th protocol.Thread) bool { return th.ID == "n1" })
	th := p.st.Threads[i]
	p.st.Threads = slices.Delete(slices.Clone(p.st.Threads), i, i+1)
	p.st.Touch(state.DomainThreads)
	p.sh.openPage(previewPage, "n1")
	p.wait("the reason", func() bool { return p.tt.HasText("The thread isn't there.") })
	p.sh.openPage(previewPage, "n1?5173")
	p.wait("the reason", func() bool { return p.tt.HasText("The thread isn't there.") })
	if hub := p.st.Backend.(*serverShells).servers.all(); hub != "" {
		t.Errorf("it did %s", hub)
	}
	p.st.Threads = append(p.st.Threads, th)
	p.st.Touch(state.DomainThreads)
	if got := page(1); got != "/" {
		t.Errorf("shown %q", got)
	}
}

// A shell stays where it was started. The Preview shows the servers of where
// its thread is now.
func TestPhoneOpensNoServerOfAnotherMachine(t *testing.T) {
	p, sh, _ := newServerPhone(t)
	is := func(what string, want bool) {
		t.Helper()
		if got := shellServer(p.st, sh, "http://localhost:5173/"); got != want {
			t.Errorf("%s: %v", what, got)
		}
	}
	is("beside its thread", true)
	p.moveThread("n1", "vps")
	is("after the thread moved", false)
	sh.place.HostID = "vps"
	is("there too", true)
	sh.place = terminals.Place{ThreadID: "gone"}
	is("of a thread that is gone", false)
	sh.place.ThreadID = ""
	is("without a thread", false)
}

func TestServerLinks(t *testing.T) {
	for link, want := range map[string]int{
		"http://localhost:5173/a": 5173, " HTTP://LOCALHOST ": 80, "http://[::1]:80/": 80, "http://0.0.0.0:8080": 8080,
		"https://localhost:5173": 0, "http://localhost:99999": 0, "http://localhost:0": 0, "http://example.com:3000": 0, "http://192.168.1.4:3000": 0, "ui/row.go": 0, "": 0,
	} {
		if got := serverLink(link); got != want {
			t.Errorf("%q: %d, want %d", link, got, want)
		}
	}
}
