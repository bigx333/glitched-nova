package mobile

import (
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"golang.org/x/net/idna"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// sendToShell shows a shell of the thread with cmd typed into it, which the user
// runs. It is one where no program runs, or else a new one.
func (s *Shell) sendToShell(c *ui.Context, st *state.AppState, threadID, cmd string) {
	mygo.Haptics.Selection()
	u := perHub(s, newShellsUI)
	u.loadThen(st, func(err error) {
		if s.currentChatThreadID(st) != threadID {
			return // the user went on
		}
		if err != nil {
			st.PushToast(state.ToastError, "The shells couldn't be listed", err.Error())
			return
		}
		idle := func(t protocol.TerminalSession) bool {
			return t.ThreadID == threadID && t.Running && t.Foreground == "" && !u.ending[t.ID]
		}
		list := slices.DeleteFunc(slices.Clone(u.list.Peek()), func(t protocol.TerminalSession) bool { return !idle(t) })
		if len(list) == 0 {
			if sh := s.startShell(st, u, newShellPlaces(st, threadID)[0]); sh != nil {
				sh.Stage(c, cmd)
			}
			return
		}
		newest := slices.MaxFunc(list, func(a, b protocol.TerminalSession) int { return a.CreatedAt.Compare(b.CreatedAt) })
		item := u.item(newest.ID)
		u.at(item).Stage(c, cmd)
		s.openPage(shellsPage, item)
	})
}

// shellFile returns the file that a link in a shell's output names.
func shellFile(link string) (path string, line int, ok bool) {
	if state.IsWebLink(link) {
		return "", 0, false
	}
	if path, line, ok = state.ParseFileTarget(link); !ok && state.LooksLikeFilePath(link) {
		path, line, ok = state.ParseFileTarget("./" + link)
	}
	return path, line, ok
}

// openShellFile opens the file of a thread that a link in its shell names.
func openShellFile(st *state.AppState, threadID, link string) bool {
	path, line, ok := shellFile(link)
	if !ok || threadID == "" {
		return false
	}
	mygo.Haptics.Selection()
	panes.OpenFileFromChat(st, threadID, path, line)
	return true
}

// phoneOpens says whether the phone can open a web address. Those of the
// machine itself are of the shell's, not of the phone.
func phoneOpens(link string) bool {
	link = strings.TrimSpace(link)
	// Browsers take a path that is none for Go.
	if scheme, rest, ok := strings.Cut(link, "://"); ok {
		if i := strings.IndexAny(rest, `/\?#`); i >= 0 {
			rest = rest[:i]
		}
		link = scheme + "://" + rest
	}
	at, err := url.Parse(link)
	if err != nil || !state.IsWebLink(link) {
		return false
	}
	host := at.Hostname()
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii // Browsers read ｌｏｃａｌｈｏｓｔ and 127。0。0。1 so too.
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	ip := net.ParseIP(host)
	switch {
	case strings.EqualFold(at.Scheme, "mailto"):
		return true
	case host == "", host == "localhost", strings.HasSuffix(host, ".localhost"):
		return false
	}
	// A browser reads 127.1 and 0x7f000001 as addresses as well.
	if _, err := strconv.ParseUint(host[strings.LastIndexByte(host, '.')+1:], 0, 64); err == nil && ip == nil {
		return false
	}
	return ip == nil || !ip.IsLoopback() && !ip.IsUnspecified()
}

// shellServer says whether the Preview of a shell's thread can show a link in the
// shell.
func shellServer(st *state.AppState, sh *phoneShell, link string) bool {
	at := sh.place
	if _, ok := chatThread(st, at.ThreadID); !ok {
		return false
	}
	if !st.IsRemoteHost(at.HostID) {
		at.HostID = ""
	}
	if threadFolderOf(st, at.ThreadID).hostID != at.HostID {
		return false // The thread has moved since.
	}
	return serverLink(link) > 0
}

// renderShellLink shows a button over the output while the word that is held
// there is of a link: a finger has no Ctrl to click it with.
func (s *Shell) renderShellLink(st *state.AppState, sh *phoneShell, t *terminal.Terminal) {
	c := ui.Current()
	type link struct {
		to, label string
		top       bool
	}
	ui.DynamicOn(func() link {
		to := sh.Link.Get()
		l := link{to: to}
		if phoneOpens(to) {
			l.label = "Open link"
		} else if shellServer(st, sh, to) {
			l.label = "Open in Preview"
		} else if _, _, ok := shellFile(to); ok && sh.place.ThreadID != "" {
			l.label = "Open file"
		}
		if height, _, ok := t.RowMetrics(); ok { // away from the word
			l.top = t.Selection().End.Y > height*float32(t.Viewport().Rows)/2
		}
		return l
	}, func(l link) {
		if l.label == "" {
			return
		}
		edge := style.Bottom(8)
		if l.top {
			edge = style.Top(8)
		}
		ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), edge, style.Justify(style.Center)).Children(func() {
			Button("mobile-shell-link", ButtonSpec{Label: l.label, Compact: true, AccessLabel: l.label + " " + l.to}).OnClick(func() {
				if shellServer(st, sh, l.to) {
					s.openServerLink(st, sh.place.ThreadID, l.to)
				} else if !openShellFile(st, sh.place.ThreadID, l.to) && phoneOpens(l.to) {
					c.OpenURL(l.to)
				}
			})
		})
	})
}
