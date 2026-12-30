package mobile

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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
		"printf hello\\ ":      "printf hello\\ ", // one is sent as it is
	} {
		p := chatWithCommand(t, "```sh\n"+code+"\n```")
		tapByLabel(t, p.tt, "Send to terminal")
		p.shows("term_a")
		p.wait("the command", func() bool { return p.typed("term_a") == want })
	}
}

// A command that can't be one line isn't sent, not even in part.
func TestPhoneSendsNoHereDocument(t *testing.T) {
	p := chatWithCommand(t, "```sh\ncat <<EOF\necho no\nEOF\n```")
	tapByLabel(t, p.tt, "Send to terminal")
	advanceFrames(p.tt, 300*time.Millisecond)
	if p.sh.Page.Key == shellsPage || len(p.st.Toasts) != 1 || p.st.Toasts[0].Title != state.CommandNotSentTitle {
		t.Errorf("page %+v, toasts %+v", p.sh.Page, p.st.Toasts)
	}
	p.hub.see(func() {
		if len(p.hub.conns) != 0 {
			t.Errorf("%d shells were opened", len(p.hub.conns))
		}
	})
}

func TestPhoneOpensOnlyWhatItReaches(t *testing.T) {
	for link, want := range map[string]bool{
		"https://example.com/a": true, "mailto:a@b.c": true, "http://192.168.1.4:3000": true,
		"http://localhost:5173/": false, "http://LOCALHOST./": false, "http://app.localhost": false, "http://127.0.0.2": false,
		"http://[::1]:80/": false, "http://0.0.0.0:8080": false, "http://127.1/": false, "http://2130706433": false, "http://0x7f000001": false, "https://": false, "file:///etc/passwd": false, "ui/row.go": false,
	} {
		if got := phoneOpens(link); got != want {
			t.Errorf("%s: %v", link, got)
		}
	}
}
