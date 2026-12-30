package panes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsertool"
	"glitched-nova/internal/ui/preview"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/webtarget"
)

// AgentBrowser answers agents' browser tools (package browsermcp), which reach
// the desktop app on its browser socket. Tools act on Nova's PaneBrowser tabs
// so the user sees what an agent does, while per-thread tab leasing keeps
// concurrent threads from overwriting one another's tabs.
//
// Tool calls arrive on their own goroutines. Tab state and navigation calls run
// on the view's UI thread via onView / st.Dispatch; page scripts (webtarget)
// and screenshot captures run on the caller goroutine so the UI thread never
// blocks or deadlocks.
type AgentBrowser struct {
	mgr    *Manager
	st     *state.AppState
	onView func(fn func())

	// Optional handler for internal html_preview offscreen captures. When nil,
	// falls back to Manager.SetVisualPreviewHandler.
	VisualPreviewFn func(ctx context.Context, req browsertool.VisualPreviewRequest) (*browsertool.VisualPreviewResult, error)

	// headlessMu serializes view callbacks when running headless without a
	// live MyGo window (e.g. unit tests).
	headlessMu sync.Mutex

	// settle is how long an action waits for a load it may have started to
	// register, and load is the longest it waits for one to finish.
	settle   time.Duration
	load     time.Duration
	leaseTTL time.Duration
	clock    func() time.Time
	// paint is how long a screenshot waits for a page placed unseen to lay
	// out before it captures again.
	paint time.Duration

	mu     sync.Mutex
	snaps  map[int]webtarget.Snapshot
	pages  map[int]chan struct{}
	leases map[int]tabLease
	// reap fires by reapAt (wall time) to destroy detached pages no lease
	// holds any more: as a lease ends, or at once as one is found expired.
	// There is one, made once and reset to the earliest time asked, so none
	// is ever left running unseen and no reap asked for is put off. reapAt
	// is zero while none is pending; reaping is set while a reap pass runs,
	// which frees the pages of any lease it finds ended.
	reap    *time.Timer
	reapAt  time.Time
	reaping bool
}

type tabLease struct {
	thread  string
	expires time.Time
}

// toolTime bounds a single tool call, past which the agent hears it timed out.
const agentBrowserToolTime = 60 * time.Second

// NewAgentBrowser constructs an AgentBrowser backed by mgr and st.
// If onView is nil, view work dispatches via st.Dispatch when a live window is
// attached, or runs serialized under headlessMu when headless. Its leases
// keep mgr's pages past their pane tabs.
func NewAgentBrowser(mgr *Manager, st *state.AppState, onView func(func())) *AgentBrowser {
	ab := &AgentBrowser{
		mgr:      mgr,
		st:       st,
		onView:   onView,
		settle:   300 * time.Millisecond,
		load:     15 * time.Second,
		leaseTTL: 5 * time.Minute,
		clock:    time.Now,
		paint:    300 * time.Millisecond,
		snaps:    map[int]webtarget.Snapshot{},
		pages:    map[int]chan struct{}{},
		leases:   map[int]tabLease{},
	}
	mgr.setKeeper(ab)
	return ab
}

// keeps implements pageKeeper: a lease holds the page.
func (ab *AgentBrowser) keeps(id int) bool { return ab.leaseOwner(id) != "" }

// detached implements pageKeeper: a page outlives its pane until its lease
// ends, which the reap timer waits for.
func (ab *AgentBrowser) detached() { ab.armReap() }

// release implements pageKeeper: thread's leases end, as it is archived.
func (ab *AgentBrowser) release(thread string) { _ = ab.releaseLeases(nil, thread) }

// closed implements pageKeeper: tab id is gone, and all it held with it.
func (ab *AgentBrowser) closed(id int) {
	ab.mu.Lock()
	delete(ab.leases, id)
	delete(ab.snaps, id)
	delete(ab.pages, id)
	ab.mu.Unlock()
}

// armReap has the reap timer fire as the first lease ends; none while no
// lease is held. Each reap arms it again.
func (ab *AgentBrowser) armReap() {
	ab.mu.Lock()
	defer ab.mu.Unlock()
	now := ab.nowLocked()
	ab.pruneLeasesLocked(now)
	var next time.Time
	for _, l := range ab.leases {
		if next.IsZero() || l.expires.Before(next) {
			next = l.expires
		}
	}
	if !next.IsZero() {
		ab.reapInLocked(next.Sub(now))
	}
}

// reapInLocked has the reap timer fire within d, keeping a fire due sooner.
func (ab *AgentBrowser) reapInLocked(d time.Duration) {
	d = max(d, 0)
	at := time.Now().Add(d)
	if !ab.reapAt.IsZero() && !at.Before(ab.reapAt) {
		return
	}
	ab.reapAt = at
	if ab.reap == nil {
		ab.reap = time.AfterFunc(d, ab.reapDue)
	} else {
		ab.reap.Reset(d)
	}
}

// reapDue destroys the detached pages whose leases ended and tells the
// floats, whose leased tabs may have lost their leases, then waits for the
// next lease to end, or tries again if the view didn't answer.
func (ab *AgentBrowser) reapDue() {
	ab.mu.Lock()
	ab.reapAt, ab.reaping = time.Time{}, true
	ab.mu.Unlock()
	if ab.headless() {
		// The timer's goroutine is no view's: with no window to dispatch
		// to, the reap goes to the views mounted (Manager.postUI), whose
		// signals it writes.
		ab.mgr.postUI(ab.st, func() {
			ab.mgr.reapDetached()
			ab.mgr.bumpFloat()
			ab.mu.Lock()
			ab.reaping = false
			ab.mu.Unlock()
			ab.armReap()
		})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentBrowserToolTime)
	defer cancel()
	err := ab.view(ctx, func() error { ab.mgr.reapDetached(); return nil })
	ab.mu.Lock()
	ab.reaping = false
	if err != nil {
		ab.reapInLocked(0)
	}
	ab.mu.Unlock()
	if err == nil {
		ab.armReap()
	}
}

// SetTimings overrides settle, load, and leaseTTL durations (primarily for tests).
func (ab *AgentBrowser) SetTimings(settle, load, leaseTTL time.Duration) {
	ab.mu.Lock()
	if settle >= 0 {
		ab.settle = settle
	}
	if load > 0 {
		ab.load = load
	}
	if leaseTTL > 0 {
		ab.leaseTTL = leaseTTL
	}
	ab.mu.Unlock()
}

// SetClock overrides the clock used for tab lease expiration (primarily for tests).
func (ab *AgentBrowser) SetClock(fn func() time.Time) {
	ab.mu.Lock()
	ab.clock = fn
	ab.mu.Unlock()
}

type browserToolArgs struct {
	Action    string  `json:"action"`
	URL       string  `json:"url"`
	Tab       *int    `json:"tab"`
	Full      bool    `json:"full"`
	Ref       string  `json:"ref"`
	Text      string  `json:"text"`
	Submit    bool    `json:"submit"`
	Value     *string `json:"value"`
	Label     *string `json:"label"`
	Direction string  `json:"direction"`
	Amount    int     `json:"amount"`
	Selector  string  `json:"selector"`
	Gone      bool    `json:"gone"`
	TimeoutMS int     `json:"timeout_ms"`
}

// Call implements browsertool.Call, dispatching one browser_* tool invocation
// or the internal visual preview bridge tool.
func (ab *AgentBrowser) Call(ctx context.Context, tool string, raw json.RawMessage) (browsertool.Reply, error) {
	if tool == browsertool.InternalVisualPreviewTool {
		return ab.visualPreview(ctx, raw)
	}
	var args browserToolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return browsertool.Reply{}, fmt.Errorf("%s's arguments: %v", tool, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, agentBrowserToolTime)
	defer cancel()
	switch tool {
	case "browser_tabs":
		out, err := ab.tabs(ctx, args)
		return browsertool.Text(out), err
	case "browser_navigate":
		out, err := ab.navigate(ctx, args)
		return browsertool.Text(out), err
	case "browser_snapshot":
		thread := browsertool.ThreadFromContext(ctx)
		var t *browserTab
		var p browse.Page
		made := false
		err := ab.view(ctx, func() error {
			var err error
			if t, err = ab.leasedTab(args.Tab, thread); err == nil {
				made = t.page == nil
				p, err = ab.page(t)
			}
			return err
		})
		if err != nil {
			return browsertool.Reply{}, err
		}
		if made {
			out, err := ab.loaded(ctx, t, p, args.Full)
			return browsertool.Text(out), err
		}
		out, err := ab.snapshot(ctx, t, p, args.Full)
		return browsertool.Text(out), err
	case "browser_screenshot":
		return ab.screenshot(ctx, args)
	case "browser_click", "browser_type", "browser_select":
		out, err := ab.act(ctx, tool, args)
		return browsertool.Text(out), err
	case "browser_scroll":
		out, err := ab.scroll(ctx, args)
		return browsertool.Text(out), err
	case "browser_wait_for":
		out, err := ab.waitFor(ctx, args)
		return browsertool.Text(out), err
	}
	return browsertool.Reply{}, fmt.Errorf("no tool %s", tool)
}

func (ab *AgentBrowser) visualPreview(ctx context.Context, raw json.RawMessage) (browsertool.Reply, error) {
	fn := ab.VisualPreviewFn
	if fn == nil && ab.mgr != nil {
		fn = ab.mgr.getVisualPreviewHandler()
	}
	if fn == nil {
		return browsertool.Reply{}, browsertool.ErrNoApp
	}
	var req browsertool.VisualPreviewRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return browsertool.Reply{}, fmt.Errorf("visual preview arguments: %w", err)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, agentBrowserToolTime)
	defer cancel()
	res, err := fn(callCtx, req)
	if err != nil {
		return browsertool.Reply{}, err
	}
	if res == nil {
		return browsertool.Reply{}, errors.New("visual preview returned empty result")
	}
	metaJSON, err := json.Marshal(res)
	if err != nil {
		return browsertool.Reply{}, fmt.Errorf("encode visual preview metadata: %w", err)
	}
	reply := browsertool.Reply{
		Text: string(metaJSON),
	}
	if len(res.PNG) > 0 {
		reply.Image = res.PNG
		reply.MimeType = "image/png"
	}
	return reply, nil
}

func (ab *AgentBrowser) nowLocked() time.Time {
	if ab.clock != nil {
		return ab.clock()
	}
	return time.Now()
}

// pruneLeasesLocked drops the leases ended by now, and has the reap timer
// fire at once for any page one of them held past its pane.
func (ab *AgentBrowser) pruneLeasesLocked(now time.Time) {
	ended := false
	for id, l := range ab.leases {
		if !l.expires.After(now) {
			delete(ab.leases, id)
			ended = true
		}
	}
	if ended && !ab.reaping {
		ab.reapInLocked(0)
	}
}

func shortThreadID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// claimLease verifies tabID is unleased or leased to thread, and claims or
// renews the lease. A call naming no thread may use only an unleased tab, and
// leases none.
func (ab *AgentBrowser) claimLease(tabID int, thread string) error {
	ab.mu.Lock()
	defer ab.mu.Unlock()
	now := ab.nowLocked()
	ab.pruneLeasesLocked(now)
	if cur, ok := ab.leases[tabID]; ok && cur.thread != thread {
		return fmt.Errorf("Tab %d is leased by another thread (%s); open a new tab with browser_tabs action=\"new\" instead.", tabID, shortThreadID(cur.thread))
	}
	if thread != "" {
		ab.leases[tabID] = tabLease{thread: thread, expires: now.Add(ab.leaseTTL)}
		// As it ends the reap runs, which tells the floats: a tab hidden
		// in its pane floats only while leased.
		ab.reapInLocked(ab.leaseTTL)
	}
	return nil
}

func (ab *AgentBrowser) releaseLeases(tabID *int, thread string) error {
	ab.mu.Lock()
	defer ab.mu.Unlock()
	ab.pruneLeasesLocked(ab.nowLocked())
	if tabID != nil {
		if cur, ok := ab.leases[*tabID]; ok {
			if cur.thread != thread {
				return fmt.Errorf("Tab %d is leased by another thread (%s) and cannot be released by this thread.", *tabID, shortThreadID(cur.thread))
			}
			delete(ab.leases, *tabID)
		}
		return nil
	}
	for id, cur := range ab.leases {
		if cur.thread == thread {
			delete(ab.leases, id)
		}
	}
	return nil
}

func (ab *AgentBrowser) leaseOwner(tabID int) string {
	ab.mu.Lock()
	defer ab.mu.Unlock()
	ab.pruneLeasesLocked(ab.nowLocked())
	return ab.leases[tabID].thread
}

// threadTab is the open tab thread used last of those it leases, or nil.
// On the view's thread.
func (ab *AgentBrowser) threadTab(thread string) *browserTab {
	if thread == "" {
		return nil
	}
	tabs, _ := ab.mgr.browserTabsSnapshot()
	ab.mu.Lock()
	defer ab.mu.Unlock()
	ab.pruneLeasesLocked(ab.nowLocked())
	var last *browserTab
	var at time.Time
	for _, t := range tabs {
		if l, ok := ab.leases[t.id]; ok && l.thread == thread && l.expires.After(at) {
			last, at = t, l.expires
		}
	}
	return last
}

// callerTab is the tab a call of thread naming none uses, or nil for none.
// It never looks past thread's own tabs: the one thread used last of those
// it leases, else the newest the user floated (Manager.userFloatTab), else
// the one shown if it is thread's, else thread's newest, each if no other
// thread leases it. A call naming no thread uses the one shown.
// On the view's thread.
func (ab *AgentBrowser) callerTab(thread string) *browserTab {
	ab.forget()
	if thread == "" {
		return ab.mgr.activeBrowserTab()
	}
	if own := ab.threadTab(thread); own != nil {
		return own
	}
	free := func(t *browserTab) bool {
		owner := ab.leaseOwner(t.id)
		return t.threadID == thread && (owner == "" || owner == thread)
	}
	if floated := ab.mgr.userFloatTab(thread); floated != nil && free(floated) {
		return floated
	}
	if shown := ab.mgr.activeBrowserTab(); shown != nil && free(shown) {
		return shown
	}
	tabs, _ := ab.mgr.browserTabsSnapshot()
	for i := len(tabs) - 1; i >= 0; i-- {
		if free(tabs[i]) {
			return tabs[i]
		}
	}
	return nil
}

// leasedTab is the tab of id, or for none callerTab's, leased to thread,
// or why it can't be. On the view's thread.
func (ab *AgentBrowser) leasedTab(id *int, thread string) (*browserTab, error) {
	var t *browserTab
	if id != nil {
		var err error
		if t, err = ab.tab(id, thread); err != nil {
			return nil, err
		}
	} else if t = ab.callerTab(thread); t == nil {
		return nil, errors.New("This thread has no browser tab: open one with browser_navigate or browser_tabs new.")
	}
	if err := ab.claimLease(t.id, thread); err != nil {
		return nil, err
	}
	return t, nil
}

func (ab *AgentBrowser) targetThreadID(thread string) string {
	if strings.TrimSpace(thread) != "" {
		return strings.TrimSpace(thread)
	}
	if ab.st != nil {
		if tab := ab.st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteThread && tab.Route.ID != "" {
			return tab.Route.ID
		}
		if len(ab.st.Threads) > 0 && ab.st.Threads[0].ID != "" {
			return ab.st.Threads[0].ID
		}
	}
	return "default"
}

// headless reports whether view runs its work on the caller's goroutine:
// no onView and no window to dispatch to.
func (ab *AgentBrowser) headless() bool {
	return ab.onView == nil && (ab.st == nil || ab.st.Window() == nil)
}

// view runs fn on the view's UI thread and returns its result.
func (ab *AgentBrowser) view(ctx context.Context, fn func() error) error {
	done := make(chan error, 1)
	run := func() {
		if ctx.Err() != nil {
			done <- errBrowserGaveUp
			return
		}
		err := fn()
		// What fn did may change what floats: a lease, a tab, a page.
		ab.mgr.bumpFloat()
		done <- err
	}
	switch {
	case ab.onView != nil:
		ab.onView(run)
	case ab.st != nil && ab.st.Window() != nil:
		ab.st.Dispatch(run)
	default:
		ab.headlessMu.Lock()
		run()
		ab.headlessMu.Unlock()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
			return errBrowserGaveUp
		}
	}
}

var errBrowserGaveUp = errors.New("The browser didn't finish in time, or the call was cancelled.")

func browserWait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return errBrowserGaveUp
	}
}

// tab is the open tab of id, if thread may use it: a call of a thread
// reaches only that thread's tabs, which its pages' windows open too; a
// call naming no thread reaches any. On the view's thread.
func (ab *AgentBrowser) tab(id *int, thread string) (*browserTab, error) {
	ab.forget()
	tabs, _ := ab.mgr.browserTabsSnapshot()
	for _, t := range tabs {
		if t.id != *id {
			continue
		}
		if thread != "" && t.threadID != thread {
			return nil, fmt.Errorf("Tab %d belongs to another thread; open your own with browser_tabs action=\"new\".", *id)
		}
		return t, nil
	}
	return nil, fmt.Errorf("No tab %d is open: browser_tabs lists them.", *id)
}

// page is t's browse.Page, lazily opened if needed. On the view's thread.
func (ab *AgentBrowser) page(t *browserTab) (browse.Page, error) {
	if t.url != "" && !preview.IsWeb(t.url) {
		return nil, fmt.Errorf("Tab %d isn't at an http or https address, so tools can't use it: load one with browser_navigate.", t.id)
	}
	p := ab.mgr.ensureBrowserPage(ab.st, t)
	switch {
	case p != nil:
		return p, nil
	case t.errMsg != "":
		return nil, fmt.Errorf("Tab %d's page could not start: %s", t.id, t.errMsg)
	case t.url == "":
		return nil, fmt.Errorf("Tab %d has no address yet: load one with browser_navigate.", t.id)
	}
	return nil, errors.New("The browser has no pages here.")
}

// offWebCheck starts every script that runs in a page for an agent. A tab's
// address isn't enough: a page can move between the check and the script. The
// user can open files of this machine in a tab, which agents must not read.
const offWebCheck = `if (location.protocol !== "http:" && location.protocol !== "https:") throw new Error("The page isn't at an http or https address, so tools can't use it.");
`

// webPage is a page that runs scripts only while it is on the web.
type webPage struct{ browse.Page }

func (p webPage) EvalContext(ctx context.Context, js string) (any, error) {
	return p.Page.EvalContext(ctx, offWebCheck+js)
}

// checkOnWeb fails for a page that is not on the web.
func checkOnWeb(ctx context.Context, p browse.Page) error {
	_, err := webPage{p}.EvalContext(ctx, "return true;")
	return err
}

func agentBrowserURL(typed string) (string, error) {
	u := normalizeBrowserURL(typed)
	p, err := url.Parse(u)
	if u == "" || err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return "", fmt.Errorf("%q is not an http or https address.", typed)
	}
	return u, nil
}

func (ab *AgentBrowser) tabs(ctx context.Context, args browserToolArgs) (string, error) {
	thread := browsertool.ThreadFromContext(ctx)
	var opened *browserTab
	var p browse.Page
	err := ab.view(ctx, func() error {
		switch args.Action {
		case "list":
		case "new":
			if args.URL == "" {
				return errors.New("browser_tabs new needs a url.")
			}
			u, err := agentBrowserURL(args.URL)
			if err != nil {
				return err
			}
			prevActive := ab.mgr.activeBrowserTab()
			opened = ab.mgr.openBrowserTab(ab.st, ab.targetThreadID(thread), u)
			if p, err = ab.page(opened); err != nil {
				ab.mgr.closeBrowserTab(ab.st, opened)
				if prevActive != nil {
					ab.mgr.setActiveBrowserID(prevActive.id)
				}
				opened = nil
				return err
			}
			_ = ab.claimLease(opened.id, thread)
			return nil
		case "select":
			t, err := ab.needTab(args.Tab, "select", thread)
			if err != nil {
				return err
			}
			if err := ab.claimLease(t.id, thread); err != nil {
				return err
			}
			t.floatClosed = false
			ab.mgr.raiseFloat(t)
			ab.mgr.showBrowserTab(ab.st, t)
		case "close":
			t, err := ab.needTab(args.Tab, "close", thread)
			if err != nil {
				return err
			}
			if err := ab.claimLease(t.id, thread); err != nil {
				return err
			}
			ab.mgr.closeBrowserTab(ab.st, t)
		case "release":
			if args.Tab != nil {
				if _, err := ab.tab(args.Tab, thread); err != nil {
					return err
				}
			}
			if err := ab.releaseLeases(args.Tab, thread); err != nil {
				return err
			}
			ab.mgr.reapDetached()
		default:
			return fmt.Errorf("browser_tabs takes list, new, select, close or release, not %q.", args.Action)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if opened != nil {
		return ab.loaded(ctx, opened, p, false)
	}
	var out string
	err = ab.view(ctx, func() error {
		out = ab.list(thread)
		return nil
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

func (ab *AgentBrowser) needTab(id *int, action, thread string) (*browserTab, error) {
	if id == nil {
		return nil, fmt.Errorf("browser_tabs %s needs a tab.", action)
	}
	return ab.tab(id, thread)
}

func (ab *AgentBrowser) list(thread string) string {
	ab.forget()
	all, activeID := ab.mgr.browserTabsSnapshot()
	tabs := slices.DeleteFunc(all, func(t *browserTab) bool { return thread != "" && t.threadID != thread })
	if len(tabs) == 0 {
		return "No tabs are open."
	}
	var s strings.Builder
	for _, t := range tabs {
		fmt.Fprintf(&s, "- tab %d: %q %s", t.id, browserTabLabel(t), t.url)
		if t.id == activeID {
			s.WriteString(" (shown")
			if !ab.mgr.isBrowserTabVisible(ab.st, t) {
				s.WriteString(", the pane closed")
			}
			s.WriteString(")")
		}
		if owner := ab.leaseOwner(t.id); owner != "" {
			if owner == thread {
				s.WriteString(" [leased]")
			} else {
				fmt.Fprintf(&s, " [leased by %s]", shortThreadID(owner))
			}
		}
		s.WriteString("\n")
	}
	return s.String()
}

func (ab *AgentBrowser) navigate(ctx context.Context, args browserToolArgs) (string, error) {
	thread := browsertool.ThreadFromContext(ctx)
	var u string
	switch {
	case args.URL != "" && args.Action != "":
		return "", errors.New("browser_navigate takes a url or an action, not both.")
	case args.URL != "":
		var err error
		if u, err = agentBrowserURL(args.URL); err != nil {
			return "", err
		}
	case args.Action == "":
		return "", errors.New("browser_navigate needs a url, or an action: back, forward or reload.")
	case args.Action != "back" && args.Action != "forward" && args.Action != "reload":
		return "", fmt.Errorf("browser_navigate's action is back, forward or reload, not %q.", args.Action)
	}
	var t *browserTab
	var p browse.Page
	err := ab.view(ctx, func() error {
		var err error
		openedFresh := false
		switch {
		case args.Tab != nil:
			if t, err = ab.tab(args.Tab, thread); err != nil {
				return err
			}
		case u != "":
			if t = ab.callerTab(thread); t == nil {
				t = ab.mgr.openBrowserTab(ab.st, ab.targetThreadID(thread), u)
				openedFresh = true
			}
		default:
			if t, err = ab.leasedTab(nil, thread); err != nil {
				return err
			}
		}
		if err := ab.claimLease(t.id, thread); err != nil {
			return err
		}
		t.floatClosed = false
		ab.mgr.raiseFloat(t)
		switch {
		case u != "" && !openedFresh:
			ab.mgr.navigateBrowserTab(ab.st, t, u)
		case args.Action == "reload":
			ab.mgr.reloadBrowserTab(ab.st, t)
		}
		if p, err = ab.page(t); err != nil {
			if openedFresh {
				ab.mgr.closeBrowserTab(ab.st, t)
			}
			return err
		}
		switch args.Action {
		case "back":
			if !p.CanGoBack() {
				return fmt.Errorf("Tab %d has no page to go back to.", t.id)
			}
			p.GoBack()
		case "forward":
			if !p.CanGoForward() {
				return fmt.Errorf("Tab %d has no page to go forward to.", t.id)
			}
			p.GoForward()
		}
		ab.mgr.showBrowserTab(ab.st, t)
		return nil
	})
	if err != nil {
		return "", err
	}
	return ab.loaded(ctx, t, p, false)
}

func (ab *AgentBrowser) screenshot(ctx context.Context, args browserToolArgs) (browsertool.Reply, error) {
	thread := browsertool.ThreadFromContext(ctx)
	var t *browserTab
	var p browse.Page
	var tabURL string
	made := false
	err := ab.view(ctx, func() error {
		var err error
		if t, err = ab.leasedTab(args.Tab, thread); err != nil {
			return err
		}
		made = t.page == nil
		if p, err = ab.page(t); err != nil {
			return err
		}
		tabURL = t.url
		ab.mgr.showBrowserTab(ab.st, t)
		return nil
	})
	if err != nil {
		return browsertool.Reply{}, err
	}
	if made {
		if _, err := ab.waitForLoad(ctx, t, p); err != nil {
			return browsertool.Reply{}, err
		}
	}
	capturer, ok := p.(browse.Capturer)
	if !ok {
		return browsertool.Reply{}, errors.New("Screenshots are not supported by this browser engine.")
	}
	if err := checkOnWeb(ctx, p); err != nil {
		return browsertool.Reply{}, agentBrowserError(err)
	}
	png, err := capturer.CapturePage(ctx)
	if errors.Is(err, browse.ErrNotLaidOut) {
		png, err = ab.captureWarmed(ctx, t, capturer)
	}
	if err == nil {
		// It may have gone elsewhere while the picture was taken.
		err = checkOnWeb(ctx, p)
	}
	if err != nil {
		return browsertool.Reply{}, fmt.Errorf("Tab %d's screenshot failed: %w", t.id, agentBrowserError(err))
	}
	return browsertool.Reply{
		Text:     fmt.Sprintf("Screenshot of tab %d (%s).", t.id, tabURL),
		Image:    png,
		MimeType: "image/png",
	}, nil
}

// captureWarmed captures t's page, which has never been shown, once the
// browser host has placed it unseen for a frame to give it a size. It
// tries once: a page the host can't place stays unable to be captured.
func (ab *AgentBrowser) captureWarmed(ctx context.Context, t *browserTab, capturer browse.Capturer) ([]byte, error) {
	err := ab.view(ctx, func() error {
		if !ab.mgr.isBrowserTabOpen(t) {
			return fmt.Errorf("Tab %d was closed.", t.id)
		}
		t.warm = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		// The warm-up ends even if the call gave up, or the host would keep
		// placing the page.
		done, cancel := context.WithTimeout(context.Background(), agentBrowserToolTime)
		defer cancel()
		_ = ab.view(done, func() error { t.warm = false; return nil })
	}()
	ab.mu.Lock()
	paint := ab.paint
	ab.mu.Unlock()
	if err := browserWait(ctx, paint); err != nil {
		return nil, err
	}
	png, err := capturer.CapturePage(ctx)
	if errors.Is(err, browse.ErrNotLaidOut) {
		return nil, errors.New("the page has never been on screen, so it has no size to capture yet. Open the browser pane or the floating browser for this thread and try again.")
	}
	return png, err
}

func (ab *AgentBrowser) snapForRef(ref string) (int, webtarget.Snapshot, error) {
	epoch, _, err := webtarget.ParseRef(ref)
	if err != nil {
		return 0, webtarget.Snapshot{}, err
	}
	ab.mu.Lock()
	defer ab.mu.Unlock()
	for tab, s := range ab.snaps {
		if s.Epoch == epoch {
			return tab, s, nil
		}
	}
	return 0, webtarget.Snapshot{}, fmt.Errorf("%s is from no tab's latest snapshot; take a new snapshot.", ref)
}

func (ab *AgentBrowser) act(ctx context.Context, tool string, args browserToolArgs) (string, error) {
	thread := browsertool.ThreadFromContext(ctx)
	id, snap, err := ab.snapForRef(args.Ref)
	if err != nil {
		return "", err
	}
	var t *browserTab
	var p browse.Page
	var before []*browserTab
	err = ab.view(ctx, func() error {
		var err error
		if t, err = ab.tab(&id, thread); err != nil {
			return err
		}
		if err := ab.claimLease(t.id, thread); err != nil {
			return err
		}
		before, _ = ab.mgr.browserTabsSnapshot()
		p, err = ab.page(t)
		return err
	})
	if err != nil {
		return "", err
	}
	unlock, err := ab.lock(ctx, t.id)
	if err != nil {
		return "", err
	}
	switch tool {
	case "browser_click":
		err = webtarget.Click(ctx, webPage{p}, snap, args.Ref)
	case "browser_type":
		err = webtarget.Type(ctx, webPage{p}, snap, args.Ref, args.Text, args.Submit)
	case "browser_select":
		err = webtarget.Select(ctx, webPage{p}, snap, args.Ref, webtarget.SelectOptions{Value: args.Value, Label: args.Label})
	}
	unlock()
	if err != nil {
		return "", agentBrowserError(err)
	}
	acted := func(err error) (string, error) {
		verb := "click"
		switch tool {
		case "browser_type":
			verb = "typing"
		case "browser_select":
			verb = "selection"
		}
		return fmt.Sprintf("The %s went through, but what followed didn't finish: %v Take a new snapshot to see the page.\n", verb, agentBrowserError(err)), nil
	}
	if err := ab.view(ctx, func() error { ab.mgr.showBrowserTab(ab.st, t); return nil }); err != nil {
		return acted(err)
	}
	out, err := ab.loaded(ctx, t, p, false)
	if err != nil {
		return acted(err)
	}
	var opened strings.Builder
	err = ab.view(ctx, func() error {
		after, _ := ab.mgr.browserTabsSnapshot()
		for _, o := range after {
			// Others' tabs may have opened meanwhile, with addresses that are
			// none of this agent's business.
			if o.threadID == t.threadID && !slices.Contains(before, o) {
				fmt.Fprintf(&opened, "The page opened tab %d at %s.\n", o.id, o.url)
			}
		}
		return nil
	})
	if err != nil {
		return out, nil
	}
	return opened.String() + out, nil
}

func (ab *AgentBrowser) scroll(ctx context.Context, args browserToolArgs) (string, error) {
	thread := browsertool.ThreadFromContext(ctx)
	var snap *webtarget.Snapshot
	tabHint := args.Tab
	if args.Ref != "" {
		id, s, err := ab.snapForRef(args.Ref)
		if err != nil {
			return "", err
		}
		if tabHint != nil && *tabHint != id {
			return "", fmt.Errorf("%s belongs to tab %d, not tab %d.", args.Ref, id, *tabHint)
		}
		tabHint = &id
		snap = &s
	}
	var t *browserTab
	var p browse.Page
	err := ab.view(ctx, func() error {
		var err error
		if t, err = ab.leasedTab(tabHint, thread); err != nil {
			return err
		}
		if p, err = ab.page(t); err != nil {
			return err
		}
		ab.mgr.showBrowserTab(ab.st, t)
		return nil
	})
	if err != nil {
		return "", err
	}
	unlock, err := ab.lock(ctx, t.id)
	if err != nil {
		return "", err
	}
	err = webtarget.Scroll(ctx, webPage{p}, webtarget.ScrollOptions{
		Ref:       args.Ref,
		Snapshot:  snap,
		Direction: args.Direction,
		Amount:    args.Amount,
	})
	unlock()
	if err != nil {
		return "", agentBrowserError(err)
	}
	return ab.snapshot(ctx, t, p, false)
}

func (ab *AgentBrowser) waitFor(ctx context.Context, args browserToolArgs) (string, error) {
	if args.Text == "" && args.Selector == "" && args.URL == "" {
		return "", errors.New("browser_wait_for needs at least one of text, selector or url.")
	}
	thread := browsertool.ThreadFromContext(ctx)
	timeout := 10 * time.Second
	if args.TimeoutMS > 0 {
		timeout = min(max(time.Duration(args.TimeoutMS)*time.Millisecond, 100*time.Millisecond), 30*time.Second)
	}
	var t *browserTab
	var p browse.Page
	err := ab.view(ctx, func() error {
		var err error
		if t, err = ab.leasedTab(args.Tab, thread); err != nil {
			return err
		}
		p, err = ab.page(t)
		return err
	})
	if err != nil {
		return "", err
	}
	cond := webtarget.WaitCondition{
		Text:     args.Text,
		Selector: args.Selector,
		URL:      args.URL,
		Gone:     args.Gone,
	}
	deadline := time.Now().Add(timeout)
	for {
		unlock, err := ab.lock(ctx, t.id)
		if err != nil {
			return "", err
		}
		matched, err := webtarget.CheckCondition(ctx, webPage{p}, cond)
		unlock()
		if err != nil {
			return "", agentBrowserError(err)
		}
		if matched {
			return ab.snapshot(ctx, t, p, false)
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return "", fmt.Errorf("Timed out after %s waiting on tab %d.", timeout.Round(time.Millisecond), t.id)
		}
		if err := browserWait(ctx, min(150*time.Millisecond, rem)); err != nil {
			return "", err
		}
	}
}

func agentBrowserError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.New("The page didn't answer in time. It may be showing a dialog (alert, confirm) the user must answer in the browser pane.")
	}
	msg := err.Error()
	for _, prefix := range []string{"mygo: javascript error: ", "Error: ", "webtarget: "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return errors.New(msg)
}

func (ab *AgentBrowser) waitForLoad(ctx context.Context, t *browserTab, p browse.Page) (bool, error) {
	ab.mu.Lock()
	settle, load := ab.settle, ab.load
	ab.mu.Unlock()
	if err := browserWait(ctx, settle); err != nil {
		return false, err
	}
	deadline := time.Now().Add(load)
	var loading, failed bool
	var why string
	for {
		err := ab.view(ctx, func() error {
			if !ab.mgr.isBrowserTabOpen(t) {
				return fmt.Errorf("Tab %d was closed.", t.id)
			}
			loading, failed, why = p.IsLoading(), t.failed, t.url
			return nil
		})
		if err != nil {
			return false, err
		}
		if !loading || time.Now().After(deadline) {
			break
		}
		if err := browserWait(ctx, 100*time.Millisecond); err != nil {
			return false, err
		}
	}
	if failed {
		return false, fmt.Errorf("Tab %d couldn't load %s; the tab says why.", t.id, why)
	}
	return loading, nil
}

func (ab *AgentBrowser) loaded(ctx context.Context, t *browserTab, p browse.Page, full bool) (string, error) {
	loading, err := ab.waitForLoad(ctx, t, p)
	if err != nil {
		return "", err
	}
	out, err := ab.snapshot(ctx, t, p, full)
	if loading && err == nil {
		out = "The page is still loading.\n" + out
	}
	return out, err
}

func (ab *AgentBrowser) snapshot(ctx context.Context, t *browserTab, p browse.Page, full bool) (string, error) {
	unlock, err := ab.lock(ctx, t.id)
	if err != nil {
		return "", err
	}
	s, err := webtarget.Take(ctx, webPage{p}, webtarget.Options{Full: full})
	if err == nil {
		ab.keep(t.id, s)
	}
	unlock()
	if err != nil {
		return "", fmt.Errorf("Tab %d's page couldn't be read: %w", t.id, agentBrowserError(err))
	}
	_ = ab.view(ctx, func() error {
		if !ab.mgr.isBrowserTabOpen(t) {
			return nil
		}
		if spaRouteChanged(t.url, s.URL) {
			ab.mgr.browserTabNavigated(ab.st, t, s.URL)
			if s.Title != "" && s.Title != t.title {
				ab.mgr.browserTabTitled(ab.st, t, s.Title)
			}
		}
		return nil
	})
	var out strings.Builder
	fmt.Fprintf(&out, "Tab %d: %q\nURL: %s\n", t.id, s.Title, s.URL)
	if s.Truncated {
		out.WriteString("The snapshot was cut short; its end says where.\n")
	}
	out.WriteString("\n")
	out.WriteString(s.Text)
	return out.String(), nil
}

func spaRouteChanged(curURL, snapURL string) bool {
	if snapURL == "" || curURL == "" || curURL == snapURL {
		return false
	}
	cu, cerr := url.Parse(curURL)
	su, serr := url.Parse(snapURL)
	if cerr != nil || serr != nil || cu.Host == "" || su.Host == "" {
		return false
	}
	if !strings.EqualFold(cu.Scheme, su.Scheme) || !strings.EqualFold(cu.Host, su.Host) {
		return false
	}
	if su.Scheme != "http" && su.Scheme != "https" {
		return false
	}
	normPath := func(p string) string {
		if p == "" {
			return "/"
		}
		return p
	}
	return normPath(cu.Path) != normPath(su.Path) || cu.RawQuery != su.RawQuery || cu.Fragment != su.Fragment
}

func (ab *AgentBrowser) keep(id int, s webtarget.Snapshot) {
	ab.mu.Lock()
	defer ab.mu.Unlock()
	if old, ok := ab.snaps[id]; ok && old.Epoch > s.Epoch {
		return
	}
	ab.snaps[id] = s
}

func (ab *AgentBrowser) lock(ctx context.Context, id int) (func(), error) {
	ab.mu.Lock()
	turn := ab.pages[id]
	if turn == nil {
		turn = make(chan struct{}, 1)
		ab.pages[id] = turn
	}
	ab.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, errBrowserGaveUp
	}
}

func (ab *AgentBrowser) forget() {
	tabs, _ := ab.mgr.browserTabsSnapshot()
	ab.mu.Lock()
	defer ab.mu.Unlock()
	for id := range ab.snaps {
		if !slices.ContainsFunc(tabs, func(t *browserTab) bool { return t.id == id }) {
			delete(ab.snaps, id)
		}
	}
	for id := range ab.leases {
		if !slices.ContainsFunc(tabs, func(t *browserTab) bool { return t.id == id }) {
			delete(ab.leases, id)
		}
	}
	ab.pruneLeasesLocked(ab.nowLocked())
}
