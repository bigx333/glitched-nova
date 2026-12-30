package mobile

import (
	"cmp"
	"context"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
)

// The page of the shells on the hub's machines. Its items are the shells of a
// thread, one shell, or one that was started here.
const (
	shellsPage     = "shells"
	threadShells   = "thread/"
	listedShell    = "shell/"
	startedShell   = "new/"
	shellRetryMost = 30 * time.Second
	newShellMost   = time.Minute
)

func init() {
	registerPage(phonePage{
		Key: shellsPage, Title: "Shells", Icon: "terminal", Order: 40,
		Render: renderShellsPage,
		ItemTitle: func(st *state.AppState, id string) string {
			if tid, ok := strings.CutPrefix(id, threadShells); ok {
				_ = st.Track(state.DomainThreads)
				if th, ok := chatThread(st, tid); ok {
					return threadDisplayTitle(*th)
				}
				return "Shells"
			}
			return "Shell"
		},
	})
}

// shellsUI is what the page holds of one hub.
type shellsUI struct {
	list    *ui.Signal[[]protocol.TerminalSession]
	loading *ui.Signal[bool]
	problem *ui.Signal[string]
	asked   int                    // the newest request for the list
	open    map[string]*phoneShell // by item, while they are attached
	ending  map[string]bool        // by ID, until the hub says that they have ended
	started int
	shown   int // how often the page is on the screen
	menu    *ui.Signal[bool]
}

// phoneShell is a shell that was opened here. It stays attached while others
// are shown.
type phoneShell struct {
	*terminals.Session
	place terminals.Place
	on    string    // the machine of the shell it was started beside: for "" the hub takes the thread's
	found bool      // place is what the hub says
	tried time.Time // when it was last attached or looked for
	fails int       // in a row

	making  *ui.Signal[bool] // asked for, and without an ID until the hub answers
	discard bool             // ended before the hub answered
	lost    *ui.Signal[bool] // its machine says that it isn't there
	misses  *ui.Signal[int]  // how often the machine didn't answer that

	restarts int // how often the user asked for one

	finding *ui.Signal[bool]   // the bar to find text is open
	query   *ui.Signal[string] // what it looks for
}

func newPhoneShell(id string, p terminals.Place) *phoneShell {
	sh := &phoneShell{Session: terminals.New(), place: p, making: ui.NewSignal(false), lost: ui.NewSignal(false), misses: ui.NewSignal(0),
		finding: ui.NewSignal(false), query: ui.NewSignal("")}
	sh.ID.Set(id)
	return sh
}

func newShellsUI() *shellsUI {
	return &shellsUI{
		list:    ui.NewSignalFunc[[]protocol.TerminalSession](nil, nil),
		loading: ui.NewSignal(false), problem: ui.NewSignal(""), menu: ui.NewSignal(false),
		open: make(map[string]*phoneShell), ending: make(map[string]bool),
	}
}

// onlyDrafts lets go of the last hub's shells, which run on there. What one of
// them still sends goes nowhere.
func (u *shellsUI) onlyDrafts() any {
	for _, sh := range u.open {
		sh.Detach()
	}
	return newShellsUI()
}

// leave detaches from all shells, once the page is left. They run on, and are
// attached to again when they are shown.
func (u *shellsUI) leave() {
	for _, sh := range u.open {
		sh.Detach()
		if sh.ID.Peek() != "" && !sh.gone() {
			sh.Exited.Set(false)
			sh.Err.Set("")
		}
	}
}

func (u *shellsUI) load(st *state.AppState) { u.loadThen(st, func(error) {}) }

// loadThen is load, and runs then unless another load overtakes it.
func (u *shellsUI) loadThen(st *state.AppState, then func(err error)) {
	u.asked++
	ask := u.asked
	u.loading.Set(true)
	var res protocol.TerminalListResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodTerminalList, protocol.TerminalListParams{}, &res)
	}, func(err error) {
		if ask != u.asked {
			return
		}
		u.loading.Set(false)
		u.problem.Set("")
		if err != nil {
			u.problem.Set(err.Error())
			then(err)
			return
		}
		for _, sh := range u.open {
			sh.learnPlace(res.Sessions)
		}
		u.list.Set(res.Sessions)
		then(nil)
	})
}

// learnPlace finds out where a shell is that was opened by its ID alone.
func (sh *phoneShell) learnPlace(list []protocol.TerminalSession) {
	for _, t := range list {
		if t.ID == sh.ID.Peek() {
			sh.place, sh.found = shellPlace(t), true
		}
	}
}

// machine is the shell's for a question to the hub: "" is any of them.
func (sh *phoneShell) machine() string {
	if !sh.found {
		return ""
	}
	return cmp.Or(sh.place.HostID, "local")
}

// noShellAt says whether p's machine is disabled, and tells the user.
func noShellAt(st *state.AppState, p terminals.Place) bool {
	if !st.HostDisabled(p.HostID) {
		return false
	}
	st.PushToast(state.ToastWarning, st.HostDisplayName(p.HostID)+" is disabled", "Shells can't be started there.")
	return true
}

// startShell makes a new shell at p and shows it, in place of the one shown. It
// returns nil if there can't be one.
func (s *Shell) startShell(st *state.AppState, u *shellsUI, p terminals.Place) *phoneShell {
	if noShellAt(st, p) {
		return nil
	}
	mygo.Haptics.Selection()
	u.started++
	item := startedShell + strconv.Itoa(u.started)
	sh := newPhoneShell("", p)
	u.open[item] = sh
	if s.Page.Key == shellsPage && u.open[s.Page.ID] != nil {
		s.switchShell(st, item)
		return sh
	}
	s.openPage(shellsPage, item)
	return sh
}

// startBeside makes a new shell at sh's place, on the machine where sh is even
// if its thread is on another.
func (s *Shell) startBeside(st *state.AppState, u *shellsUI, sh *phoneShell) *phoneShell {
	next := s.startShell(st, u, sh.place)
	if next != nil {
		next.on = cmp.Or(sh.machine(), sh.on)
	}
	return next
}

// item returns the page's item for a listed shell.
func (u *shellsUI) item(id string) string {
	for item, sh := range u.open {
		if sh.ID.Peek() == id {
			return item
		}
	}
	return listedShell + id
}

// at returns the shell of an item, or nil if it is known only to an app that
// has quit since.
func (u *shellsUI) at(item string) *phoneShell {
	sh := u.open[item]
	if id, ok := strings.CutPrefix(item, listedShell); ok && sh == nil {
		sh = newPhoneShell(id, terminals.Place{})
		u.open[item] = sh
	}
	if sh != nil {
		sh.learnPlace(u.list.Peek())
	}
	return sh
}

func shellPlace(t protocol.TerminalSession) terminals.Place {
	p := terminals.Place{HostID: t.HostID, ThreadID: t.ThreadID, Root: t.Cwd}
	if p.HostID == "local" {
		p.HostID = ""
	}
	return p
}

func shellName(t protocol.TerminalSession) string {
	return cmp.Or(strings.TrimSpace(t.Title), path.Base(cmp.Or(t.Cwd, "Shell")))
}

func machineName(st *state.AppState, hostID string) string {
	if !st.IsRemoteHost(hostID) {
		return st.ActiveHubLabel()
	}
	return cmp.Or(st.HostDisplayName(hostID), "another machine")
}

func renderShellsPage(st *state.AppState, s *Shell, item string) {
	u := perHub(s, newShellsUI)
	c := ui.Current()
	ui.Watch(func() bool {
		_ = st.Track(state.DomainConnection)
		return !issuesOffline(st)
	}, func(up, _ bool) {
		if epoch := st.HubEpoch(); up {
			c.Post(func() {
				if st.HubEpoch() == epoch {
					u.load(st)
				}
			})
		}
	})
	u.shown++
	ui.OnCleanup(func() {
		u.shown--
		c.Post(func() { // another shell's page may take its place
			if u.shown == 0 {
				u.leave()
			}
		})
	})
	thread, ofThread := strings.CutPrefix(item, threadShells)
	if item != "" && !ofThread {
		if sh := u.at(item); sh != nil {
			renderShell(st, s, u, item, sh)
			return
		}
	}
	renderShellList(st, s, u, thread)
}

// renderShellList lists the shells of a thread, or all for "".
func renderShellList(st *state.AppState, s *Shell, u *shellsUI, threadID string) {
	listed := func() []protocol.TerminalSession {
		return slices.DeleteFunc(slices.Clone(u.list.Get()), func(t protocol.TerminalSession) bool {
			return !t.Running || u.ending[t.ID] || threadID != "" && t.ThreadID != threadID
		})
	}
	ui.ScrollView().Key("mobile-shells-scroll").TrackScroll(s.screenScroll(st)).PullToRefresh(u.loading, func() { u.load(st) }).
		Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainConnection, state.DomainData, state.DomainThreads)
				offline := issuesOffline(st)
				switch {
				case offline:
					Notice(theme.ToneWarning, "Not connected to the hub. The shells run on.")
				case u.problem.Get() != "":
					Notice(theme.ToneDanger, "The shells couldn't be listed. "+u.problem.Get())
				}
				if shells := listed(); len(shells) > 0 {
					groupSection("mobile-shells-running", "Running", strconv.Itoa(len(shells)), func() {
						for _, t := range shells {
							shellRow(st, s, u, t, threadID == "")
						}
					})
				} else if u.loading.Get() && !offline {
					phoneLoading("Loading shells…")
				}
				if offline {
					return
				}
				places := newShellPlaces(st, threadID)
				if len(places) == 1 && st.HostDisabled(places[0].HostID) {
					Notice(theme.ToneWarning, machineName(st, places[0].HostID)+" is disabled, so shells can't be started there.")
					return
				}
				groupSection("mobile-shells-new", "New shell", "", func() {
					for _, p := range places {
						title, subtitle := machineName(st, p.HostID), p.Root
						GroupRow("mobile-shell-new-"+p.HostID, GroupRowSpec{
							Leading: func() { IconTile("plus", nil) }, Title: title, Subtitle: subtitle, Chevron: true,
							AccessLabel: "New shell on " + title,
						}).OnClick(func() { s.startShell(st, u, p) })
					}
				})
			})
		})
	})
}

// newShellPlaces are where a new shell can start: in the thread's folder, or on
// each machine that can be reached.
func newShellPlaces(st *state.AppState, threadID string) []terminals.Place {
	if threadID != "" {
		p := terminals.Place{ThreadID: threadID}
		if th, ok := chatThread(st, threadID); ok {
			p.HostID, p.Root = th.HostID, th.WorktreePath
			if pr, ok := st.ProjectOfThread(th); ok {
				p.HostID, p.Root = cmp.Or(p.HostID, pr.HostID), cmp.Or(p.Root, pr.RootPath)
			}
		}
		if !st.IsRemoteHost(p.HostID) {
			p.HostID = ""
		}
		return []terminals.Place{p}
	}
	places := []terminals.Place{{}}
	for _, h := range st.Hosts {
		if st.IsRemoteHost(h.ID) && h.Status == protocol.HostStatusOnline && !st.HostDisabled(h.ID) {
			places = append(places, terminals.Place{HostID: h.ID})
		}
	}
	return places
}

func shellRow(st *state.AppState, s *Shell, u *shellsUI, t protocol.TerminalSession, where bool) {
	name, meta := shellName(t), []string{}
	if where {
		meta = append(meta, machineName(st, t.HostID))
		if th, ok := chatThread(st, t.ThreadID); ok {
			meta = append(meta, threadDisplayTitle(*th))
		}
	}
	if t.Foreground != "" {
		meta = append(meta, t.Foreground)
	}
	GroupRow("mobile-shell-"+t.ID, GroupRowSpec{
		Leading: func() { IconTile("terminal", nil) }, Title: name, Subtitle: strings.Join(meta, " · "),
		Trailing: func() {
			navIconButton("mobile-shell-end-"+t.ID, "End "+name, func() {
				theme.Icon("xmark", IconRow, style.Palette.TextMuted)
			}).OnClick(func() { s.endShell(st, u, u.item(t.ID), t.ID, t.HostID) })
		},
	}).OnClick(func() {
		mygo.Haptics.Selection()
		s.openPage(shellsPage, u.item(t.ID))
	})
}

// post runs fn on the UI thread, for what c's screen began.
func post(c *ui.Context, st *state.AppState) func(fn func()) {
	return func(fn func()) {
		if st.Window() != nil {
			st.Dispatch(fn)
			return
		}
		c.Post(func() { fn(); st.Notify() })
	}
}

// endShell ends a shell, after a question if a program runs in it, and leaves
// it if it is shown.
func (s *Shell) endShell(st *state.AppState, u *shellsUI, item, id, hostID string) {
	sh := u.open[item]
	ended := func() {
		if sh != nil {
			sh.discard = true
			sh.Detach()
			delete(u.open, item)
		}
		if id != "" {
			u.ending[id] = true
			u.list.Set(u.list.Peek())
		}
		if s.Page == (PageRef{shellsPage, item}) {
			s.goBack(st)
		}
	}
	if id == "" || sh != nil && sh.gone() {
		ended()
		return
	}
	terminals.AskAndEnd(st, id, hostID, true, post(ui.Current(), st), ended, func(ok bool) {
		if !ok {
			delete(u.ending, id) // it is still there
		}
		u.load(st)
	})
}

// attach connects sh to its shell, or to a new one if it has none.
func (sh *phoneShell) attach(c *ui.Context, st *state.AppState, s *Shell, u *shellsUI) {
	sh.Reattach()
	sh.tried = c.Now()
	size := st.Preferences.CodeFontSize
	if size <= 0 {
		size = 13
	}
	hub, _ := st.PinHub().(terminals.Hub)
	place, epoch := sh.place, st.HubEpoch()
	t := terminals.Target{Root: place.Root, HostID: place.HostID, SessionID: sh.ID.Peek(), FontSize: size, Ctx: c, Post: post(c, st), ScreenKeys: true}
	t.OnKey = func(mods ui.Modifiers, key ui.Key) bool {
		// Android's back comes as Escape, before the shortcut of backButton.
		if key != ui.KeyEscape || mods != 0 {
			return false
		}
		s.goBack(st)
		return true
	}
	t.OpenLink = func(link string) bool { return openShellFile(st, sh.place.ThreadID, link) }
	t.Dropped = func(id string) {
		if st.HubEpoch() != epoch {
			return // it is in the list of its own hub
		}
		sh.making.Set(false)
		sh.ID.Set(id)
		if id == "" {
			sh.Err.Set("The hub didn't say whether it made the shell.")
		}
		if sh.discard && id != "" {
			terminals.End(st, id, t.Post, func(bool) { u.load(st) })
			return
		}
		u.load(st)
	}
	if hub != nil {
		at := place
		at.HostID = cmp.Or(sh.machine(), sh.on, place.HostID)
		t.Open = func(ctx context.Context, _, id string) (io.ReadWriteCloser, string, error) {
			if id == "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, newShellMost)
				defer cancel()
			}
			conn, got, err := hub.OpenShell(ctx, id, at)
			if got == "" && err != nil {
				t.Post(func() {
					if st.HubEpoch() == epoch {
						u.load(st) // the hub may have made it all the same
					}
				})
			}
			return conn, got, err
		}
	}
	sh.lost.Set(false)
	sh.making.Set(t.SessionID == "")
	sh.Attach(t)
}

// again attaches anew to the shell, or to a new one in its place if it ended.
// Only the user asks for that.
func (sh *phoneShell) again(c *ui.Context, st *state.AppState, s *Shell, u *shellsUI) {
	ended := sh.gone()
	if (ended || sh.ID.Peek() == "") && noShellAt(st, sh.place) {
		return
	}
	if ended {
		u.ending[sh.ID.Peek()] = true // the list may still have it
		sh.ID.Set("")
	}
	sh.attach(c, st, s, u)
}

// gone says that the shell has ended.
func (sh *phoneShell) gone() bool {
	return sh.Exited.Get() && (sh.Exit.Get().Known || sh.lost.Get())
}

// missing says that the hub doesn't know the shell. It ended, or the hub doesn't
// reach its machine: find finds out.
func (sh *phoneShell) missing() bool {
	return sh.Exited.Get() && sh.Exit.Get().Missing && !sh.gone()
}

// find attaches to a shell that was missing if its machine has it.
func (sh *phoneShell) find(c *ui.Context, st *state.AppState, s *Shell, u *shellsUI) {
	sh.tried = c.Now()
	try, machine := sh.tried, sh.machine()
	var res protocol.TerminalListResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodTerminalList, protocol.TerminalListParams{HostID: machine}, &res)
	}, func(err error) {
		if sh.discard || sh.tried != try || !sh.missing() {
			return
		}
		sh.learnPlace(res.Sessions)
		i := slices.IndexFunc(res.Sessions, func(t protocol.TerminalSession) bool { return t.ID == sh.ID.Peek() })
		switch {
		case err == nil && i >= 0:
			sh.attach(c, st, s, u)
		case err == nil && machine != "":
			sh.lost.Set(true)
		default:
			sh.misses.Set(sh.misses.Peek() + 1)
		}
	})
}

// unlinked says that a shell that may run isn't attached: not yet, or not any
// more. fresh is the first.
func (sh *phoneShell) unlinked() (yes, fresh bool) {
	id, exited, err := sh.ID.Get(), sh.Exited.Get(), sh.Err.Get()
	switch {
	case sh.Connecting.Get(), id == "" && (sh.making.Get() || err != ""):
		return false, false
	case exited:
		return !sh.gone(), false
	case err != "":
		return true, false
	}
	return sh.Term.Get() == nil, true
}

// keepAttached links the shell while it is shown: at once at first and as the
// hub is reached again, and else after a while that grows with each failure.
func (sh *phoneShell) keepAttached(st *state.AppState, s *Shell, u *shellsUI) {
	c := ui.Current()
	type link struct {
		up, unlinked, fresh, missing bool
		misses                       int
	}
	stop := func() {}
	ui.OnCleanup(func() { stop() })
	ui.Watch(func() link {
		_ = st.Track(state.DomainConnection)
		unlinked, fresh := sh.unlinked()
		return link{!issuesOffline(st), unlinked, fresh, sh.missing(), sh.misses.Get()}
	}, func(now, was link) {
		stop()
		stop = func() {}
		if !now.up || !now.unlinked {
			return
		}
		if !was.up || now.fresh || c.Now().Sub(sh.tried) > 2*shellRetryMost {
			sh.fails = 0
		}
		wait, again := min(time.Duration(sh.fails*sh.fails)*time.Second, shellRetryMost), sh.attach
		sh.fails++
		if now.missing {
			again = sh.find
			if !was.missing {
				wait = 0
			}
		}
		stop = c.After(wait, func() { again(c, st, s, u) })
	})
}

func renderShell(st *state.AppState, s *Shell, u *shellsUI, item string, sh *phoneShell) {
	sh.keepAttached(st, s, u)
	renderShellMenu(st, s, u, item, sh)
	ui.Watch(sh.ID.Get, func(id, _ string) {
		if id != "" && !sh.found {
			u.load(st) // for its place and name
		}
	})
	ui.Column().Key("mobile-shell-"+item).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		renderShellBar(st, s, u, item, sh)
		theme.Divider()
		renderShellStatus(st, s, u, sh)
		ui.Show(sh.finding, func() { renderShellFind(sh) })
		ui.DynamicOn(sh.Term.Get, func(t *terminal.Terminal) {
			if t == nil {
				ui.Spacer()
				return
			}
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				terminal.View(t).Key("mobile-shell-view").Ref(&sh.View).
					Style(style.Width(style.Fill), style.Height(style.Fill))
				s.renderShellLink(st, sh, t)
			})
			ui.OnCleanup(func() { sh.View = ui.Element{} })
		})
		ui.Show(func() bool { return sh.Term.Get() != nil && !sh.Exited.Get() && !sh.finding.Get() }, func() { renderShellKeys(sh) })
	})
}

// renderShellBar shows the other shells of the same thread or machine, to
// switch to, and the buttons to start and end one.
func renderShellBar(st *state.AppState, s *Shell, u *shellsUI, item string, sh *phoneShell) {
	type tab struct{ item, name string }
	tabs := ui.NewMemoFunc(func() []tab {
		id := sh.ID.Get()
		var out []tab
		here := false
		for _, t := range u.list.Get() {
			p := shellPlace(t)
			if t.ID != id && (!t.Running || u.ending[t.ID] || p.HostID != sh.place.HostID || p.ThreadID != sh.place.ThreadID) {
				continue
			}
			here = here || t.ID == id
			out = append(out, tab{u.item(t.ID), shellName(t)})
		}
		if !here {
			out = append(out, tab{item, path.Base(cmp.Or(sh.place.Root, "Shell"))})
		}
		return out
	}, slices.Equal)
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true), style.Padding(0, navPad, 0, 0)).Children(func() {
		edgeScroll(ui.ScrollView().Key("mobile-shell-tabs").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Grow(1), style.Basis(0), style.MinWidth(0)), ScreenMargin, 8, func() {
			ui.Dynamic(func() {
				for _, t := range tabs.Get() {
					ChoiceChip("mobile-shell-tab-"+t.item, ChoiceChipSpec{Label: t.name, Selected: t.item == item}).OnClick(func() {
						if t.item != item {
							mygo.Haptics.Selection()
							s.switchShell(st, t.item)
						}
					})
				}
			})
		})
		navIconButton("mobile-shell-find-open", "Find", func() {
			theme.Icon("magnifyingglass", IconNav, style.Palette.Text)
		}).OnClick(func() {
			if sh.finding.Peek() {
				sh.endFind()
				return
			}
			sh.finding.Set(true)
		})
		navIconButton("mobile-shell-add", "New shell", func() {
			theme.Icon("plus", IconNav, style.Palette.Text)
		}).OnClick(func() { s.startBeside(st, u, sh) })
		navIconButton("mobile-shell-close", "End shell", func() {
			theme.Icon("xmark", IconNav, style.Palette.Text)
		}).OnClick(func() { s.endShell(st, u, item, sh.ID.Peek(), sh.machine()) })
		renderShellMenuButton(u, sh)
	})
}

// switchShell shows another shell in place of this one, so that back leads to
// where the first was opened.
func (s *Shell) switchShell(st *state.AppState, item string) {
	s.followPlace(st)
	s.at.page.ID = item
	s.openPage(shellsPage, item)
}

// renderShellStatus says what keeps the shell from being used, or nothing.
func renderShellStatus(st *state.AppState, s *Shell, u *shellsUI, sh *phoneShell) {
	c := ui.Current()
	type status struct {
		text, action string
		tone         theme.Tone
	}
	ui.DynamicOn(func() status {
		_ = st.Track(state.DomainConnection)
		switch err, exit := sh.Err.Get(), sh.Exit.Get(); {
		case issuesOffline(st):
			return status{text: "Not connected to the hub. The shell runs on.", tone: theme.ToneWarning}
		case sh.Connecting.Get(), sh.ID.Get() == "" && sh.making.Get() && err == "":
			return status{text: "Connecting…"}
		case err != "" && sh.ID.Get() == "":
			return status{err, "New shell", theme.ToneDanger} // the last may be in the list
		case err != "":
			return status{err, "Try again", theme.ToneDanger}
		case !sh.Exited.Get():
			return status{}
		case exit.Known:
			return status{exit.Label(), "New shell", exit.Tone()}
		case sh.gone():
			return status{"This shell has ended.", "New shell", theme.ToneWarning}
		case sh.missing() && !sh.found:
			return status{"The hub can't find this shell. It may run on.", "Reconnect", theme.ToneWarning}
		case sh.missing():
			return status{machineName(st, sh.place.HostID) + " doesn't answer. The shell may run on.", "Reconnect", theme.ToneWarning}
		default:
			return status{exit.Label(), "Reconnect", theme.ToneWarning}
		}
	}, func(now status) {
		if now.text == "" {
			return
		}
		ui.Row().Key("mobile-shell-status").Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(4, ScreenMargin), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				if now.tone == theme.ToneNeutral {
					Label(Meta, now.text, style.Color{})
					return
				}
				Notice(now.tone, now.text)
			})
			if now.action != "" {
				Button("mobile-shell-again", ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: now.action}).OnClick(func() { sh.again(c, st, s, u) })
			}
		})
	})
}
