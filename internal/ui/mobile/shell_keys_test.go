package mobile

import (
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func openShellPhone(t *testing.T) (*shellPhone, *phoneShell) {
	t.Helper()
	p := newShellPhone(t)
	p.sh.openPage(shellsPage, listedShell+"term_a")
	p.shows("term_a")
	return p, perHub(p.sh, newShellsUI).open[listedShell+"term_a"]
}

func (p *shellPhone) sent(want string) {
	p.t.Helper()
	p.wait("sent "+want, func() bool { return p.typed("term_a") == want })
}

func TestPhoneShellKeys(t *testing.T) {
	p, sh := openShellPhone(t)
	want := ""
	for _, k := range []struct{ label, sends string }{
		{"Escape", "\x1b"}, {"Tab", "\t"}, {"Left", "\x1b[D"}, {"Down", "\x1b[B"}, {"Up", "\x1b[A"}, {"Right", "\x1b[C"},
	} {
		tapByLabel(t, p.tt, k.label)
		want += k.sends
		p.sent(want)
	}

	// Ctrl is for one key, of either keyboard.
	tapByLabel(t, p.tt, "Ctrl")
	if !sh.Ctrl.Peek() {
		t.Fatal("Ctrl isn't held")
	}
	sh.Term.Peek().Send([]byte("c"))
	want += "\x03"
	p.sent(want)
	p.wait("Ctrl to be let go", func() bool { return !sh.Ctrl.Peek() })
	tapByLabel(t, p.tt, "Ctrl")
	tapByLabel(t, p.tt, "Left")
	want += "\x1b[1;5D"
	p.sent(want)
	p.wait("Ctrl to be let go", func() bool { return !sh.Ctrl.Peek() })
	tapByLabel(t, p.tt, "Ctrl")
	tapByLabel(t, p.tt, "Ctrl")
	sh.Term.Peek().Send([]byte("c"))
	want += "c"
	p.sent(want)

	// A full-screen program asks for other arrows.
	p.hub.conns["term_a"].out <- "\x1b[?1hfull"
	p.wait("the program", func() bool { return strings.Contains(p.screen(), "full") })
	tapByLabel(t, p.tt, "Up")
	want += "\x1bOA"
	p.sent(want)

	// Ctrl isn't for a paste, however short.
	p.tt.SetClipboard("c")
	tapByLabel(t, p.tt, "Ctrl")
	tapByLabel(t, p.tt, "Paste")
	want += "c"
	p.sent(want)
	if sh.Ctrl.Peek() {
		t.Error("Ctrl is held after a paste")
	}
}

// The terminal pastes on its own too, from its menu.
func TestPhoneShellPastesWithoutCtrl(t *testing.T) {
	p, sh := openShellPhone(t)
	sh.View.Focus()
	p.tt.SetClipboard("c")
	tapByLabel(t, p.tt, "Ctrl")
	paste := ui.Ctrl | ui.Shift
	if runtime.GOOS == "darwin" {
		paste = ui.Super
	}
	p.tt.Key(paste, ui.KeyV)
	p.sent("c")
	if sh.Ctrl.Peek() {
		t.Error("Ctrl is held after a paste")
	}
}

func TestPhoneShellKeysLeaveTheKeyboardOpen(t *testing.T) {
	p, sh := openShellPhone(t)
	sh.View.Focus()
	p.tt.Frame()
	if !sh.View.Focused() {
		t.Fatal("the terminal doesn't have the keyboard")
	}
	for _, label := range []string{"Escape", "Ctrl", "Up"} {
		tapByLabel(t, p.tt, label)
		if !sh.View.Focused() {
			t.Errorf("%s took the keyboard", label)
		}
	}
	if p.sh.Page.ID == "" {
		t.Error("Esc left the shell")
	}
}

// Ctrl held for a link that went isn't held on the next one.
func TestPhoneCtrlGoesWithItsLink(t *testing.T) {
	p, sh := openShellPhone(t)
	tapByLabel(t, p.tt, "Ctrl")
	p.hub.see(func() { _ = p.hub.conns["term_a"].Close() })
	p.wait("the end of the link", func() bool { return !sh.Ctrl.Peek() })
	p.shows("term_a")
	sh.Term.Peek().Send([]byte("c"))
	p.sent("c")
}

// A link that takes no keys any more is replaced, though it still shows output.
func TestPhoneShellThatTakesNoKeys(t *testing.T) {
	p, sh := openShellPhone(t)
	p.hub.see(func() { p.hub.conns["term_a"].deaf = true; p.hub.opened = nil })
	sh.Term.Peek().Send([]byte("lost"))
	p.wait("a new link", func() bool {
		return p.typed("term_a") == "" && func() (n int) { p.hub.see(func() { n = len(p.hub.opened) }); return }() == 1
	})
	p.shows("term_a")
	sh.Term.Peek().Send([]byte("ls"))
	p.sent("ls")
	p.openedOnly("term_a")
}

func TestPhoneFindsTextInAShell(t *testing.T) {
	p, sh := openShellPhone(t)
	p.hub.conns["term_a"].out <- "apple\r\npear\r\napple\r\n"
	p.wait("the output", func() bool { return strings.Contains(p.screen(), "pear") })
	tapByLabel(t, p.tt, "Find")
	p.wait("the bar", func() bool { _, ok := p.tt.Find("Next match"); return ok })
	if _, ok := p.tt.Find("Escape"); ok {
		t.Error("the keys of the shell show while the text goes to the bar")
	}
	p.tt.Type("apple")
	p.wait("the matches", func() bool { return p.tt.HasText("1 of 2") })
	tapByLabel(t, p.tt, "Next match")
	p.wait("the next match", func() bool { return p.tt.HasText("2 of 2") })
	tapByLabel(t, p.tt, "Previous match")
	p.wait("the match before", func() bool { return p.tt.HasText("1 of 2") })
	p.hub.see(func() { _ = p.hub.conns["term_a"].Close() })
	p.wait("the end of the link", func() bool { return !p.tt.HasText("1 of 2") })
	p.shows("term_a")
	p.hub.conns["term_a"].out <- "apple\r\n"
	p.wait("the match after a new link", func() bool { return p.tt.HasText("1 of 1") })
	sh.query.Set("plum")
	p.wait("no match", func() bool { return p.tt.HasText("No matches") })
	tapByLabel(t, p.tt, "Close find")
	p.wait("the keys", func() bool { _, ok := p.tt.Find("Escape"); return ok })
	if s := sh.Term.Peek().SearchStatus(); s.Text != "" {
		t.Errorf("still looks for %q", s.Text)
	}
	if got := p.typed("term_a"); got != "" {
		t.Errorf("the shell got %q", got)
	}
	p.tt.Type("ls")
	p.sent("ls")
	tapByLabel(t, p.tt, "Find")
	tapByLabel(t, p.tt, "Find") // closes it too
	p.tt.Type("!")
	p.sent("ls!")
}
