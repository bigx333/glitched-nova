package mobile

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/preview"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// previewPage is the desktop's Preview pane for the servers of a thread. Its
// items are a thread, and a port of its machine: "thread?3000". One that a link
// led to also has a key to the link: "thread?3000&key".
const previewPage = "preview"

func init() {
	registerPage(phonePage{Key: previewPage, Title: "Preview", InThread: true, Render: renderPreviewPage,
		ItemTitle: func(_ *state.AppState, id string) string {
			if _, port := previewItem(id); port > 0 {
				return "Port " + strconv.Itoa(port)
			}
			return "Preview"
		}})
}

func previewItem(id string) (threadID string, port int) {
	threadID, p, _ := strings.Cut(id, "?")
	p, _, _ = strings.Cut(p, "&")
	port, _ = strconv.Atoi(p)
	return threadID, port
}

// previewLinked is a page that a link led to, on the machine that it was of.
type previewLinked struct{ hostID, link string }

// openServerLink shows the page that link leads to on the thread's machine.
func (s *Shell) openServerLink(st *state.AppState, threadID, link string) {
	mygo.Haptics.Selection()
	links := perHub(s, newPreviewUI).links
	s.followPlace(st)
	maps.DeleteFunc(links, func(item string, _ previewLinked) bool { // no way leads back to it
		return s.at.page.ID != item && !slices.ContainsFunc(s.trail, func(v visited) bool { return v.page.ID == item })
	})
	item := threadID + "?" + strconv.Itoa(serverLink(link)) + "&" + rand.Text()
	links[item] = previewLinked{threadFolderOf(st, threadID).hostID, link}
	s.openPage(previewPage, item)
}

// serverLink is the port of a link to a server of the machine that the link is
// from, or 0. The phone shows none with TLS.
func serverLink(link string) int {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(link)), "https:") {
		return 0
	}
	return preview.LoopbackPort(strings.TrimSpace(link))
}

// PortGuard is a backend that can carry the port of a web server over to the
// phone for one web view alone. Every app of a phone can reach a port that is
// open on it, so the phone shows nothing over one without a guard.
type PortGuard interface {
	GuardPort(ctx context.Context, hostID string, port int) (address func(page url.URL) string, stop func(), err error)
}

// previewUI is what the phone keeps of previews while it is on one hub.
type previewUI struct {
	ports   *ui.Signal[listedPorts]
	loading *ui.Signal[bool]
	asked   int // the newest request for ports
	typed   *ui.Signal[string]

	at      string // the machine of servers, apart from all others
	servers *preview.Machine
	page    *ui.Signal[previewed]
	view    *mygo.WebView // of page

	// links are by item, for those that have one. They can hold logins, so they
	// aren't in the item, which the phone saves.
	links map[string]previewLinked
}

// threadFolder is where a thread's servers run.
type threadFolder struct{ thread, hostID, folder string }

func threadFolderOf(st *state.AppState, threadID string) threadFolder {
	_ = st.Track(state.DomainThreads, state.DomainData)
	p := newShellPlaces(st, threadID)[0]
	return threadFolder{threadID, p.HostID, p.Root}
}

// listedPorts are the ports that the hub found for a thread's folder, or why it
// didn't.
type listedPorts struct {
	of      threadFolder
	ports   []protocol.ListeningPort
	problem string
}

// previewed is what there is to show for an item, which is another one for a
// moment as the screen changes.
type previewed struct{ item, address, failed string }

func newPreviewUI() *previewUI {
	return &previewUI{ports: ui.NewSignalFunc(listedPorts{}, nil), loading: ui.NewSignal(false),
		typed: ui.NewSignal(""), page: ui.NewSignal(previewed{}), links: make(map[string]previewLinked)}
}

// onlyDrafts ends what is of the last hub.
func (u *previewUI) onlyDrafts() any {
	u.leave()
	return newPreviewUI()
}

// leave ends all that is of the machine: its page first, then its ports.
func (u *previewUI) leave() {
	u.hide()
	u.servers.Close()
	u.at, u.servers = "", nil
}

// hide takes the page off the screen. Its server stays carried over, so that it
// is there again with what it has stored.
func (u *previewUI) hide() {
	if u.view != nil && !u.view.IsDestroyed() {
		u.view.Destroy()
	}
	u.view = nil
	u.page.Set(previewed{})
}

func (u *previewUI) load(st *state.AppState, threadID string) {
	of := threadFolderOf(st, threadID)
	u.asked++
	ask := u.asked
	u.loading.Set(true)
	var ports []protocol.ListeningPort
	runOnHub(st, func(ctx context.Context, hub state.Backend) (err error) {
		ports, err = preview.Ports(ctx, hub, cmp.Or(of.hostID, "local"), threadID, of.folder)
		return err
	}, func(err error) {
		if ask != u.asked {
			return
		}
		u.loading.Set(false)
		now := listedPorts{of: of, ports: ports}
		if err != nil {
			now.problem = err.Error()
		}
		u.ports.Set(now)
	})
}

// previewCookies says whose servers the web view has cookies of. All web views
// share them, and they belong to no port, so they are cleared before the page of
// another machine is shown. The guard has the page delete the rest.
type previewCookies struct {
	mu    sync.Mutex
	of    string       // the machine; "" for one of an earlier run of the app
	next  atomic.Int64 // counts the machines that were turned to
	clear func() error // nil for the real one
}

// errPreviewLeft is why a port isn't opened that is no longer asked for.
type errPreviewLeft struct{}

func (errPreviewLeft) Error() string { return "the preview was left" }

// ready clears the cookies unless they are the machine's. turn is what next was
// for it.
func (p *previewCookies) ready(machine string, turn int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next.Load() != turn {
		return errPreviewLeft{} // They are another machine's by now.
	}
	if p.of == machine {
		return nil
	}
	p.of = ""
	clearAll := p.clear
	if clearAll == nil {
		clearAll = func() error { return mygo.DefaultSession().ClearData(mygo.SiteDataCookies) }
	}
	if err := clearAll(); err != nil {
		return err
	}
	p.of = machine
	return nil
}

// show carries the port of an item over and shows its page.
func (u *previewUI) show(c *ui.Context, st *state.AppState, s *Shell, item string) {
	threadID, port := previewItem(item)
	hostID := newShellPlaces(st, threadID)[0].HostID
	// Another hub can be paired in the place of one, and keep its ID.
	if at := fmt.Sprint(st.HubEpoch(), " ", st.ActiveHub.ID, " ", hostID); u.at == at {
		u.hide()
	} else {
		u.leave()
		u.at, u.servers = at, &preview.Machine{HostID: hostID, Post: post(c, st)}
		s.previewCookies.next.Add(1)
	}
	if _, ok := chatThread(st, threadID); !ok { // Its machine isn't known, and is not the hub's.
		u.page.Set(previewed{item: item, failed: "The thread isn't there."})
		return
	}
	guard, ok := st.PinHub().(PortGuard)
	if !ok {
		u.page.Set(previewed{item: item, failed: "Nova isn't connected to that machine."})
		return
	}
	at, turn := u.at, s.previewCookies.next.Load()
	open := func(ctx context.Context, hostID string, port int) (preview.Server, error) {
		if err := s.previewCookies.ready(at, turn); err != nil {
			return preview.Server{}, err
		}
		address, stop, err := guard.GuardPort(ctx, hostID, port)
		return preview.Server{URL: address, Stop: stop}, err
	}
	page := u.links[item]
	if page.hostID != hostID {
		page.link = "" // The thread has moved, and it is no page of this machine.
	}
	u.servers.Show(open, port, page.link, func(address string, err error) {
		now := previewed{item: item, address: address}
		if err != nil {
			now.failed = err.Error()
		}
		if s.Page == (PageRef{previewPage, item}) { // or it is shown once the user is back
			u.page.Set(now)
		}
	})
}

// open makes the web view for the page, or says why it can't be. A link to anywhere else leaves it for the
// phone's browser: the cookie that opens the port may go to no other.
func (u *previewUI) open(c *ui.Context, st *state.AppState, address string) (*mygo.WebView, error) {
	if st.Window() == nil {
		return nil, nil // in a test
	}
	view, err := st.Window().NewWebView(mygo.WebViewOptions{URL: address, Page: mygo.PageOptions{Untrusted: true}})
	if err != nil {
		return nil, err
	}
	view.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		stays, leaves := previewLink(address, e.URL)
		if stays {
			return
		}
		e.PreventDefault()
		if leaves && e.UserInitiated {
			c.OpenURL(e.URL)
		}
	})
	u.view = view
	return view, nil
}

// previewLink says whether a link of the page at address stays on its server,
// and if not, whether the phone's browser can open it: a server of the machine
// itself isn't on the phone.
func previewLink(address, link string) (stays, leaves bool) {
	from, err := url.Parse(address)
	to, err2 := url.Parse(link)
	if err != nil || err2 != nil {
		return false, false
	}
	return to.Scheme == from.Scheme && to.Host == from.Host, preview.IsWeb(link) && preview.LoopbackPort(link) == 0
}

func renderPreviewPage(st *state.AppState, s *Shell, id string) {
	u := perHub(s, newPreviewUI)
	if threadID, port := previewItem(id); port > 0 {
		renderPreview(st, s, u, id, threadID, port)
	} else {
		renderPreviewPorts(st, s, u, threadID)
	}
}

// whileShown returns a function that runs another one after the screen is built,
// if the screen and its hub are still there.
func whileShown(st *state.AppState) func(fn func()) {
	c, shown := ui.Current(), true
	ui.OnCleanup(func() { shown = false })
	return func(fn func()) {
		epoch := st.HubEpoch()
		c.Post(func() {
			if shown && st.HubEpoch() == epoch && !issuesOffline(st) {
				fn()
			}
		})
	}
}

// renderPreviewPorts lists the ports of a thread's machine.
func renderPreviewPorts(st *state.AppState, s *Shell, u *previewUI, threadID string) {
	soon := whileShown(st)
	load := func() {
		if _, known := chatThread(st, threadID); known {
			u.load(st, threadID)
		}
	}
	type at struct {
		threadFolder
		known, offline bool
	}
	ui.Watch(func() at {
		_, known := chatThread(st, threadID)
		return at{threadFolderOf(st, threadID), known, issuesOffline(st)}
	}, func(_, _ at) {
		soon(load)
	})
	open := func(port int) {
		mygo.Haptics.Selection()
		s.openPage(previewPage, threadID+"?"+strconv.Itoa(port))
	}
	typed := func() {
		if port := preview.TypedPort(u.typed.Peek()); port > 0 {
			u.typed.Set("")
			open(port)
		}
	}
	ui.ScrollView().Key("mobile-preview-scroll").TrackScroll(s.screenScroll(st)).PullToRefresh(u.loading, load).
		Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.End)).Children(func() {
				ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
					Field("mobile-preview-typed", u.typed, FieldSpec{Label: "Port", Mono: true}).
						Placeholder("3000").Keyboard(ui.KeyboardNumber).OnSubmit(typed)
				})
				ui.DynamicOn(func() bool { return preview.TypedPort(u.typed.Get()) == 0 }, func(none bool) {
					Button("mobile-preview-open", ButtonSpec{Label: "Open", Disabled: none}).OnClick(typed)
				})
			})
			ui.Dynamic(func() {
				_ = st.Track(state.DomainConnection, state.DomainData, state.DomainThreads)
				now, listed := threadFolderOf(st, threadID), u.ports.Get()
				hostID := now.hostID
				_, known := chatThread(st, threadID)
				switch {
				case issuesOffline(st):
					Notice(theme.ToneWarning, "Not connected to the hub.")
				case !known:
					Notice(theme.ToneWarning, "The thread isn't there.")
				case st.HostDisabled(hostID):
					Notice(theme.ToneWarning, machineName(st, hostID)+" is disabled, so its servers can't be shown.")
				case listed.of != now: // at first, and when the thread has moved
					phoneLoading("Looking for servers…")
				case listed.problem != "":
					Notice(theme.ToneDanger, "The ports couldn't be listed. "+listed.problem)
				case len(listed.ports) > 0:
					groupSection("mobile-preview-ports", "Ports on "+machineName(st, hostID), strconv.Itoa(len(listed.ports)), func() {
						for _, p := range listed.ports {
							GroupRow("mobile-preview-port-"+strconv.Itoa(p.Port), GroupRowSpec{
								Leading: func() { IconTile("globe", nil) }, Title: preview.PortLabel(p), Subtitle: p.Cwd, Chevron: true,
							}).OnClick(func() { open(p.Port) })
						}
					})
				default:
					EmptyState(theme.EmptyStateSpec{Icon: "globe", Title: "No listening dev servers detected",
						Body: "Start one on " + machineName(st, hostID) + ", or enter its port above."})
				}
			})
		})
	})
}

// renderPreview shows the page of the server at a port.
func renderPreview(st *state.AppState, s *Shell, u *previewUI, item, threadID string, port int) {
	c := ui.Current()
	page := ui.NewMemo(func() previewed {
		if now := u.page.Get(); now.item == item {
			return now
		}
		return previewed{}
	})
	soon := whileShown(st)
	again := func() { soon(func() { u.show(c, st, s, item) }) }
	// Its server is on another machine once the thread moves there.
	type at struct {
		hostID         string
		known, offline bool
	}
	ui.Watch(func() at {
		_, known := chatThread(st, threadID)
		return at{threadFolderOf(st, threadID).hostID, known, issuesOffline(st)}
	}, func(now, _ at) {
		if u.servers != nil && u.servers.HostID != now.hostID {
			u.leave() // at once: without the hub, the new one can't be shown yet
		}
		if page.Peek().address == "" {
			again()
		}
	})
	ui.OnCleanup(func() {
		if u.page.Peek().item == item {
			u.hide()
		}
	})
	where := func() string {
		return machineName(st, threadFolderOf(st, threadID).hostID)
	}
	ui.Column().Key("mobile-preview").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Align(style.Center), style.NoShrink(true), style.Padding(0, navPad, 0, ScreenMargin)).Children(func() {
			LabelBind(Meta, func() string { return ":" + strconv.Itoa(port) + " on " + where() }, style.Color{}).
				Style(style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
			navIconButton("mobile-preview-reload", "Reload", func() {
				theme.Icon("arrow.clockwise", IconNav, style.Palette.Text)
			}).OnClick(func() {
				mygo.Haptics.Selection()
				if u.view != nil && !u.view.IsDestroyed() {
					u.view.Page().Reload()
				} else if page.Peek().failed != "" {
					again()
				}
			})
		})
		theme.Divider()
		ui.DynamicOn(page.Get, func(now previewed) {
			if now.address != "" && now.failed == "" {
				view, err := u.open(c, st, now.address)
				if err == nil {
					if view != nil {
						ui.WebView(view).Key("mobile-preview-view").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill))
					}
					return
				}
				now.failed = err.Error()
			}
			ui.Dynamic(func() {
				title, body := "Port "+strconv.Itoa(port)+" is on "+where(), "Connecting to it…"
				var action func()
				if now.failed != "" {
					title, body = "Can't show port "+strconv.Itoa(port)+" on "+where(), now.failed
					action = func() {
						Button("mobile-preview-again", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Try Again"}).OnClick(again)
					}
				} else if issuesOffline(st) {
					body = "Not connected to the hub."
				}
				EmptyState(theme.EmptyStateSpec{Icon: "globe", Title: title, Body: body, Action: action})
			})
		})
	})
}
