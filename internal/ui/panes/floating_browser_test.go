package panes_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	threadA = "thread-alpha-1111"
	threadB = "thread-beta-2222"
)

// browserRig is a Manager with fake pages, an AgentBrowser on it, and the
// pages it opened, in order.
type browserRig struct {
	st  *state.AppState
	mgr *panes.Manager
	ab  *panes.AgentBrowser

	mu    sync.Mutex
	pages []*fakeBrowsePage
	now   time.Time

	// hideChat takes the chat out of freeRig's window, as when another
	// pane is expanded over it.
	hideChat *ui.Signal[bool]
}

func newBrowserRig(t *testing.T, onView func(func())) *browserRig {
	t.Helper()
	r := &browserRig{st: state.NewAppState(nil), mgr: panes.NewManager(), now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), hideChat: ui.NewSignal(false)}
	t.Cleanup(r.mgr.Close)
	r.mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
		p := newFakeBrowsePage(u, events)
		r.mu.Lock()
		r.pages = append(r.pages, p)
		r.mu.Unlock()
		return p, nil
	})
	r.ab = panes.NewAgentBrowser(r.mgr, r.st, onView)
	r.ab.SetClock(func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	})
	r.ab.SetTimings(0, 2*time.Second, 5*time.Minute)
	return r
}

func (r *browserRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *browserRig) page(i int) *fakeBrowsePage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pages[i]
}

func (r *browserRig) pageCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pages)
}

func (p *fakeBrowsePage) showCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shows
}

func (p *fakeBrowsePage) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (r *browserRig) call(t *testing.T, thread, tool string, args map[string]any) (browsermcp.Reply, error) {
	t.Helper()
	return callBrowserTool(t, r.ab, browsermcp.WithThread(context.Background(), thread), tool, args)
}

func (r *browserRig) mustCall(t *testing.T, thread, tool string, args map[string]any) browsermcp.Reply {
	t.Helper()
	rep, err := r.call(t, thread, tool, args)
	if err != nil {
		t.Fatalf("%s %s %v: %v", thread, tool, args, err)
	}
	return rep
}

// browserPaneTab is thread's PaneBrowser tab and the leaf holding it.
func browserPaneTab(st *state.AppState, thread string) (leafID string, tab state.PaneTab, ok bool) {
	var walk func(n *state.TileNode) bool
	walk = func(n *state.TileNode) bool {
		if n == nil {
			return false
		}
		if n.IsSplit {
			return walk(n.First) || walk(n.Second)
		}
		for _, pt := range n.Tabs {
			if pt.Kind == state.PaneBrowser {
				leafID, tab = n.ID, pt
				return true
			}
		}
		return false
	}
	ok = walk(st.LayoutForThread(thread).Root)
	return leafID, tab, ok
}

// closeBrowserPane closes thread's browser pane tab as the user does: the
// tab leaves the layout and the next render prunes it.
func (r *browserRig) closeBrowserPane(t *testing.T, thread string) {
	t.Helper()
	leafID, tab, ok := browserPaneTab(r.st, thread)
	if !ok {
		t.Fatalf("%s has no browser pane tab to close", thread)
	}
	r.st.ClosePaneTab(thread, leafID, tab.ID)
	r.mgr.PruneThread(thread, r.st.LayoutForThread(thread))
}

// hostWindow is a window with the browser host at its root, as the app
// has: the reap timer, with no window to dispatch to, posts its work to
// it, which its frames run, on this goroutine.
func (r *browserRig) hostWindow(t *testing.T) *ui.Tester {
	tt := ui.NewTester(func() { r.mgr.RenderBrowserHost(r.st) }, 100, 100)
	t.Cleanup(tt.Close)
	return tt
}

// floating renders the window's float layer with thread routed.
func (r *browserRig) floating(t *testing.T, thread string) *ui.Tester {
	t.Helper()
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: thread})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			r.mgr.RenderFloatingBrowser(r.st)
		})
	}, 1200, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	return tt
}

func TestPaneCloseKeepsLeasedPageAlive(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})

	r.closeBrowserPane(t, threadA)
	if r.page(0).isClosed() {
		t.Fatal("closing the pane destroyed a page the agent still leases")
	}

	rep := r.mustCall(t, threadA, "browser_snapshot", map[string]any{})
	if !strings.Contains(rep.Text, "Tab 1:") || r.pageCount() != 1 {
		t.Fatalf("snapshot after pane close = %q with %d pages; want tab 1's own page", rep.Text, r.pageCount())
	}

	// The agent working on doesn't reopen the pane the user closed.
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000/next"})
	r.mustCall(t, threadA, "browser_screenshot", map[string]any{})
	if _, _, ok := browserPaneTab(r.st, threadA); ok {
		t.Fatal("an agent call reopened the browser pane the user closed")
	}

	// Releasing the lease lets the detached page go.
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "release"})
	if !r.page(0).isClosed() {
		t.Fatal("a released detached page was not destroyed")
	}
	if rep := r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "list"}); !strings.Contains(rep.Text, "No tabs are open.") {
		t.Fatalf("list after release = %q, want no tabs", rep.Text)
	}
}

func TestPaneCloseDestroysReleasedPage(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "release"})

	r.closeBrowserPane(t, threadA)
	if !r.page(0).isClosed() {
		t.Fatal("closing the pane of an unleased tab kept its page")
	}
}

func TestDetachedPageGoesWhenLeaseExpires(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.ab.SetClock(time.Now)
	r.ab.SetTimings(0, 2*time.Second, 80*time.Millisecond)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	if r.page(0).isClosed() {
		t.Fatal("closing the pane destroyed a leased page")
	}
	host := r.hostWindow(t)
	deadline := time.Now().Add(3 * time.Second)
	for !r.page(0).isClosed() {
		if time.Now().After(deadline) {
			t.Fatal("a detached page outlived its lease with nothing else happening")
		}
		time.Sleep(10 * time.Millisecond)
		host.Frame()
	}
}

func TestNoTabCallsStayInCallerThread(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	// Thread A's tab is unleased now, but still thread A's, and the one shown.
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "release"})

	if rep, err := r.call(t, threadB, "browser_snapshot", map[string]any{}); err == nil {
		t.Fatalf("thread B's snapshot naming no tab used another thread's tab:\n%s", rep.Text)
	}
	if rep, err := r.call(t, threadB, "browser_screenshot", map[string]any{}); err == nil {
		t.Fatalf("thread B's screenshot naming no tab used another thread's tab: %q", rep.Text)
	}

	r.mustCall(t, threadB, "browser_navigate", map[string]any{"url": "http://b.example/"})
	listA := r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "list"}).Text
	listB := r.mustCall(t, threadB, "browser_tabs", map[string]any{"action": "list"}).Text
	if !strings.Contains(listA, "tab 1: ") || !strings.Contains(listA, "http://a.example/") || !strings.Contains(listB, "tab 2: ") || !strings.Contains(listB, "http://b.example/") {
		t.Fatalf("thread B's navigate naming no tab must open its own tab, leaving tab 1 alone:\nA:\n%s\nB:\n%s", listA, listB)
	}
	if _, _, ok := browserPaneTab(r.st, threadB); !ok {
		t.Fatal("thread B's new tab has no pane in thread B")
	}

	// Thread A still finds its own unleased tab.
	if rep := r.mustCall(t, threadA, "browser_snapshot", map[string]any{}); !strings.Contains(rep.Text, "Tab 1:") {
		t.Fatalf("thread A's snapshot = %q, want its tab 1", rep.Text)
	}
}

func TestFloatingBrowserShowRules(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	const page = "FakePage: http://localhost:3000"

	if tt := r.floating(t, threadA); tt.HasText(page) {
		t.Fatal("the popover showed a tab its pane shows")
	}

	// Hidden behind another tab of its leaf.
	leafID, browserTab, _ := browserPaneTab(r.st, threadA)
	r.st.OpenPaneTab(threadA, leafID, state.PaneTab{Kind: state.PaneFiles})
	if tt := r.floating(t, threadA); !tt.HasText(page) {
		t.Fatalf("the popover didn't show a leased tab hidden behind another; texts=%q", tt.Texts())
	}
	r.st.FocusPaneTab(threadA, leafID, browserTab.ID)

	// Hidden behind another pane expanded.
	layout := r.st.LayoutForThread(threadA)
	layout.ExpandedPaneID = layout.Root.FirstLeaf().ID
	if tt := r.floating(t, threadA); !tt.HasText(page) {
		t.Fatalf("the popover didn't show a leased tab behind an expanded pane; texts=%q", tt.Texts())
	}
	layout.ExpandedPaneID = ""

	// Pane closed.
	r.closeBrowserPane(t, threadA)
	if tt := r.floating(t, threadA); !tt.HasText(page) {
		t.Fatalf("the popover didn't show a leased tab whose pane closed; texts=%q", tt.Texts())
	}
	if tt := r.floating(t, threadB); tt.HasText(page) {
		t.Fatal("thread B's view showed thread A's tab")
	}

	// The setting turns it off.
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	if tt := r.floating(t, threadA); tt.HasText(page) {
		t.Fatal("the popover showed with Auto-show floating browser off")
	}
	r.st.Preferences.AutoShowFloatingBrowser = nil

	// Close hides it, and leaves the page; the agent's next navigation brings it back.
	tt := r.floating(t, threadA)
	if err := tt.Click("Close floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(page) {
		t.Fatal("the popover stayed after Close")
	}
	if r.page(0).isClosed() {
		t.Fatal("closing the popover destroyed the agent's page")
	}
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	if tt := r.floating(t, threadA); !tt.HasText(page) {
		t.Fatal("the agent's next navigation didn't bring the popover back")
	}

	// Dock puts the same tab back in a pane.
	tt = r.floating(t, threadA)
	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(page) {
		t.Fatal("the popover stayed after Dock")
	}
	_, docked, ok := browserPaneTab(r.st, threadA)
	if !ok || docked.ID != browserTab.ID {
		t.Fatalf("Dock opened pane tab %+v (ok=%v), want tab %q back", docked, ok, browserTab.ID)
	}
	if rep := r.mustCall(t, threadA, "browser_snapshot", map[string]any{}); !strings.Contains(rep.Text, "Tab 1:") || r.pageCount() != 1 {
		t.Fatalf("after Dock: %q with %d pages, want tab 1's page", rep.Text, r.pageCount())
	}
	// Docked, the page belongs to its pane again: the lease ending leaves it.
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "release"})
	if r.page(0).isClosed() {
		t.Fatal("a docked page was destroyed as its lease ended, under its open pane")
	}
}

func TestForgetBrowserThreadClosesItsPages(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.closeBrowserPane(t, threadA) // detached, leased
	r.mustCall(t, threadB, "browser_navigate", map[string]any{"url": "http://b.example/"})

	r.mgr.ForgetBrowserThread(threadA)
	if !r.page(0).isClosed() || r.page(1).isClosed() {
		t.Fatalf("forgetting thread A: page A closed=%v, page B closed=%v; want only A's", r.page(0).isClosed(), r.page(1).isClosed())
	}
	if list := r.mustCall(t, threadB, "browser_tabs", map[string]any{"action": "list"}).Text; strings.Contains(list, "a.example") {
		t.Fatalf("thread A's tab outlived its thread:\n%s", list)
	}

	r.mgr.ForgetBrowserThread("")
	if !r.page(1).isClosed() {
		t.Fatal("forgetting every thread (a hub switch) kept a page")
	}
}

func TestStateThreadGoneClosesBrowserPages(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.OnThreadGone = r.mgr.ForgetBrowserThread
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.closeBrowserPane(t, threadA)
	r.mustCall(t, threadB, "browser_navigate", map[string]any{"url": "http://b.example/"})

	r.st.RemoveThread(threadA)
	if !r.page(0).isClosed() || r.page(1).isClosed() {
		t.Fatal("removing thread A must close only thread A's pages")
	}
	r.st.ResetForHubSwitch()
	if !r.page(1).isClosed() {
		t.Fatal("a hub switch kept a browser page")
	}
}

func TestArchivedThreadBrowserPagesClose(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.Threads = []protocol.Thread{{ID: threadA}, {ID: threadB}}
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.closeBrowserPane(t, threadA)
	r.mustCall(t, threadB, "browser_navigate", map[string]any{"url": "http://b.example/"})

	host := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		r.mgr.RenderBrowserHost(r.st)
	}, 800, 600)
	t.Cleanup(host.Close)
	host.Frame()
	if r.page(0).isClosed() {
		t.Fatal("the host closed a live thread's page")
	}
	r.st.Threads[0].Archived = true
	r.st.Touch(state.DomainThreads)
	host.Frame()
	if !r.page(0).isClosed() || r.page(1).isClosed() {
		t.Fatal("archiving thread A must close only thread A's pages")
	}
}

// uiLoop runs view work and frames on the test goroutine, as the window
// does, while a tool call runs on another.
type uiLoop struct {
	work chan func()
	// afterFrame, when set, runs after each frame of run.
	afterFrame func()
}

func (l *uiLoop) onView(fn func()) { l.work <- fn }

func (l *uiLoop) run(t *testing.T, tt *ui.Tester, call func() (browsermcp.Reply, error)) (browsermcp.Reply, error) {
	t.Helper()
	type result struct {
		rep browsermcp.Reply
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := call()
		done <- result{rep, err}
	}()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case fn := <-l.work:
			fn()
			tt.Frame()
			if l.afterFrame != nil {
				l.afterFrame()
			}
		case r := <-done:
			return r.rep, r.err
		case <-timeout:
			t.Fatal("the tool call never finished")
		}
	}
}

func TestScreenshotWarmsPageNeverShown(t *testing.T) {
	loop := &uiLoop{work: make(chan func(), 64)}
	r := newBrowserRig(t, loop.onView)
	hostMounted := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Show(hostMounted.Get, func() {
			r.mgr.RenderBrowserHost(r.st)
		})
	}, 800, 600)
	t.Cleanup(tt.Close)
	ctx := browsermcp.WithThread(context.Background(), threadA)
	call := func(tool string, args map[string]any) func() (browsermcp.Reply, error) {
		raw, _ := json.Marshal(args)
		return func() (browsermcp.Reply, error) { return r.ab.Call(ctx, tool, raw) }
	}

	if _, err := loop.run(t, tt, call("browser_navigate", map[string]any{"url": "http://localhost:3000"})); err != nil {
		t.Fatal(err)
	}
	p := r.page(0)
	p.mu.Lock()
	p.notLaidOut = true
	p.mu.Unlock()

	rep, err := loop.run(t, tt, call("browser_screenshot", map[string]any{}))
	if err != nil {
		t.Fatalf("screenshot of a page never shown: %v", err)
	}
	if len(rep.Image) == 0 {
		t.Fatal("screenshot has no image")
	}
	p.mu.Lock()
	captures, shows := p.captures, p.shows
	p.mu.Unlock()
	if captures != 2 || shows == 0 {
		t.Fatalf("captures=%d shows=%d; want one failed capture, a placement, one retry", captures, shows)
	}

	// The warm-up ends with the screenshot: the host stops placing the page.
	tt.Frame()
	tt.Frame()
	p.mu.Lock()
	after := p.shows
	p.mu.Unlock()
	if after != shows {
		t.Fatalf("the host kept placing the page after the screenshot (%d -> %d shows)", shows, after)
	}

	// With nothing to place it, the retry fails once and says why.
	hostMounted.Set(false)
	tt.Frame()
	p.mu.Lock()
	p.notLaidOut, p.captures = true, 0
	p.mu.Unlock()
	if _, err := loop.run(t, tt, call("browser_screenshot", map[string]any{})); err == nil {
		t.Fatal("a page that never got placed still gave a screenshot")
	}
	p.mu.Lock()
	captures = p.captures
	p.mu.Unlock()
	if captures != 2 {
		t.Fatalf("captures=%d, want exactly one retry", captures)
	}
}

func TestArchivedThreadPaneKeepsOnePage(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.Threads = []protocol.Thread{{ID: threadA}}
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	_, pane, _ := browserPaneTab(r.st, threadA)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			r.mgr.RenderPane(r.st, threadA, pane, "side", true)
		})
		r.mgr.RenderBrowserHost(r.st)
	}, 1000, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	r.st.Threads[0].Archived = true
	r.st.Touch(state.DomainThreads)
	for range 5 {
		tt.Frame()
	}
	if n := r.pageCount(); n != 1 || r.page(0).isClosed() {
		t.Fatalf("an archived thread's open pane churned its page: %d pages opened, first closed=%v", n, r.page(0).isClosed())
	}
	rep := r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "list"})
	if !strings.Contains(rep.Text, "tab 1:") {
		t.Fatalf("the pane's tab id changed:\n%s", rep.Text)
	}
	if strings.Contains(rep.Text, "[leased]") {
		t.Fatalf("archiving the thread left its lease:\n%s", rep.Text)
	}
}

func TestBrowserWarmupTakesNoClicks(t *testing.T) {
	loop := &uiLoop{work: make(chan func(), 64)}
	r := newBrowserRig(t, loop.onView)
	under := 0
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).OnClick(func() { under++ }).Children(func() {
			r.mgr.RenderBrowserHost(r.st)
		})
	}, 1000, 700)
	t.Cleanup(tt.Close)
	ctx := browsermcp.WithThread(context.Background(), threadA)
	navigate, _ := json.Marshal(map[string]any{"url": "http://localhost:3000"})
	if _, err := loop.run(t, tt, func() (browsermcp.Reply, error) { return r.ab.Call(ctx, "browser_navigate", navigate) }); err != nil {
		t.Fatal(err)
	}
	p := r.page(0)
	p.mu.Lock()
	p.notLaidOut = true
	p.mu.Unlock()

	// Click mid-window while the warm-up places the page.
	clicked := false
	loop.afterFrame = func() {
		p.mu.Lock()
		placed := p.shows > 0
		p.mu.Unlock()
		if placed && !clicked {
			clicked = true
			tt.ClickAt(ui.Point{X: 500, Y: 350})
			tt.Frame()
		}
	}
	shot, _ := json.Marshal(map[string]any{})
	if _, err := loop.run(t, tt, func() (browsermcp.Reply, error) { return r.ab.Call(ctx, "browser_screenshot", shot) }); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	clicks := p.clicks
	p.mu.Unlock()
	if !clicked || clicks != 0 || under != 1 {
		t.Fatalf("a click during the warm-up: page took %d, the app under it %d (clicked=%v); want the app to take it", clicks, under, clicked)
	}
}

func TestTabIdsStayInCallerThread(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "release"})
	tab1 := 1
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"browser_snapshot", map[string]any{"tab": tab1}},
		{"browser_screenshot", map[string]any{"tab": tab1}},
		{"browser_navigate", map[string]any{"tab": tab1, "url": "http://b.example/"}},
		{"browser_tabs", map[string]any{"action": "select", "tab": tab1}},
	} {
		if rep, err := r.call(t, threadB, c.tool, c.args); err == nil {
			t.Fatalf("thread B's %s reached thread A's tab 1: %q", c.tool, rep.Text)
		}
	}
	if list := r.mustCall(t, threadB, "browser_tabs", map[string]any{"action": "list"}).Text; strings.Contains(list, "a.example") {
		t.Fatalf("thread B's list shows thread A's tab:\n%s", list)
	}
	// B's view never floats A's tab.
	if tt := r.floating(t, threadB); tt.HasText("FakePage: http://a.example/") {
		t.Fatal("thread A's tab floated in thread B's workspace")
	}
}

// TestReapTimerFiresOnceAfterRearmMidReap: a page detached while a reap is
// under way arms the one reap timer, which fires once for the next lease to
// end, not once per timer armed.
func TestReapTimerFiresOnceAfterRearmMidReap(t *testing.T) {
	work := make(chan func(), 64)
	r := newBrowserRig(t, func(fn func()) { work <- fn })
	r.ab.SetClock(time.Now)
	// drain runs view work on this goroutine until a call ends.
	drain := func(call func()) {
		done := make(chan struct{})
		go func() { call(); close(done) }()
		for {
			select {
			case fn := <-work:
				fn()
			case <-done:
				return
			}
		}
	}
	navigate := func(thread, u string) {
		drain(func() {
			raw, _ := json.Marshal(map[string]any{"url": u})
			if _, err := r.ab.Call(browsermcp.WithThread(context.Background(), thread), "browser_navigate", raw); err != nil {
				t.Error(err)
			}
		})
	}
	r.ab.SetTimings(0, 2*time.Second, 100*time.Millisecond)
	navigate(threadA, "http://a.example/")
	r.ab.SetTimings(0, 2*time.Second, 600*time.Millisecond)
	navigate(threadB, "http://b.example/")
	r.closeBrowserPane(t, threadA) // arms the reap timer for A's lease

	// A's reap: before running it, detach B, which arms the timer again.
	select {
	case fn := <-work:
		r.closeBrowserPane(t, threadB)
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("no reap came for A's lease")
	}
	if !r.page(0).isClosed() || r.page(1).isClosed() {
		t.Fatal("A's reap must close only A's page")
	}

	// B's lease ends once: one reap, not one per timer armed.
	reaps := 0
	deadline := time.After(1500 * time.Millisecond)
	for wait := true; wait; {
		select {
		case fn := <-work:
			reaps++
			fn()
		case <-deadline:
			wait = false
		}
	}
	if !r.page(1).isClosed() || reaps != 1 {
		t.Fatalf("B's lease end: page closed=%v after %d reaps; want closed after exactly 1", r.page(1).isClosed(), reaps)
	}
}

// TestArchivedThreadAgentKeepsWorking: archiving cleans up once, as the
// thread is archived; an agent that works on in the archived thread keeps
// the page it opens after, even detached.
func TestArchivedThreadAgentKeepsWorking(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.Threads = []protocol.Thread{{ID: threadA}}
	host := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		r.mgr.RenderBrowserHost(r.st)
	}, 800, 600)
	t.Cleanup(host.Close)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.closeBrowserPane(t, threadA)
	host.Frame()
	r.st.Threads[0].Archived = true
	r.st.Touch(state.DomainThreads)
	host.Frame()
	if !r.page(0).isClosed() {
		t.Fatal("archiving didn't close the detached page")
	}

	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a2.example/"})
	r.closeBrowserPane(t, threadA)
	for range 3 {
		host.Frame()
	}
	if r.page(1).isClosed() {
		t.Fatal("an agent's page in an already archived thread was destroyed")
	}
	if rep := r.mustCall(t, threadA, "browser_snapshot", map[string]any{}); !strings.Contains(rep.Text, "a2.example") {
		t.Fatalf("snapshot = %q", rep.Text)
	}
}

// TestDetachedPageGoesWhenItsLeaseIsPrunedSilently: a lease another call
// prunes as expired still frees its detached page, at once, not at the
// next lease's end.
func TestDetachedPageGoesWhenItsLeaseIsPrunedSilently(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://a.example/"})
	r.closeBrowserPane(t, threadA) // the reap timer waits for the lease: 5 minutes
	r.advance(6 * time.Minute)
	// B's call prunes A's expired lease.
	r.mustCall(t, threadB, "browser_navigate", map[string]any{"url": "http://b.example/"})
	host := r.hostWindow(t)
	deadline := time.Now().Add(2 * time.Second)
	for !r.page(0).isClosed() {
		if time.Now().After(deadline) {
			t.Fatal("a detached page whose lease was pruned waited for the next lease's end")
		}
		time.Sleep(10 * time.Millisecond)
		host.Frame()
	}
}

// TestFloatShowsOnlyAtWindowLevel: the chat renders no float of its own
// (FloatingBrowserInChat only follows its composer); the window's float
// layer shows it, its page built once, with or without a chat.
func TestFloatShowsOnlyAtWindowLevel(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
	chat, layer := ui.NewSignal(true), ui.NewSignal(false)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			col := ui.Column().Key("chat").Style(s.Grow(1), s.Width(s.Fill))
			col.Children(func() {
				timeline := ui.Column().Key("timeline").Style(s.Width(s.Fill), s.Height(600), s.NoShrink(true))
				ui.Show(chat.Get, func() {
					r.mgr.FloatingBrowserInChat(r.st, threadA, timeline, col)
				})
			})
			ui.Show(layer.Get, func() {
				r.mgr.RenderFloatingBrowser(r.st)
			})
		})
	}, 1200, 800)
	t.Cleanup(tt.Close)
	step := func(what string, change func(), want int) {
		t.Helper()
		before := r.page(0).showCount()
		change()
		tt.Frame()
		tt.Frame()
		if got := r.page(0).showCount() - before; got != want {
			t.Fatalf("%s: the page was built %d times, want %d", what, got, want)
		}
	}
	step("chat alone", func() {}, 0)
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("the chat rendered a float of its own")
	}
	step("with the float layer", func() { layer.Set(true) }, 1)
	step("with no chat", func() { chat.Set(false) }, 0)
	if f := findFloat(t, tt); f.X+f.W != 1200-12 || f.Y+f.H != 800-12 {
		t.Fatalf("with no chat the float is at %+v, want the window's bottom-right corner", f)
	}
}

// freeRig renders threadA's floating browser as the app does: docked over
// a chat column on the window's right half, the workspace fallback, then
// the shell's free layer over the whole window. threadA is the route.
func (r *browserRig) freeRig(t *testing.T) *ui.Tester {
	t.Helper()
	tt, _ := r.freeRigCounted(t)
	return tt
}

// freeRigCounted is freeRig, with the count of the builds it ran.
func (r *browserRig) freeRigCounted(t *testing.T) (*ui.Tester, *int) {
	t.Helper()
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	return r.chatRig(t)
}

// chatRig is freeRigCounted's window, on threadA, with no page opened:
// a 600-wide sidebar, then the chat (rigChat), its timeline (rigTimeline)
// above its dock, the composer; then the window's float layer.
func (r *browserRig) chatRig(t *testing.T) (*ui.Tester, *int) {
	t.Helper()
	builds := new(int)
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
	tt := ui.NewTester(func() {
		*builds++
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Key("root").Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Row().Key("body").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Key("sidebar").Style(s.Width(600), s.Height(s.Fill), s.NoShrink(true))
				chat := ui.Column().Key("chat").Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip))
				chat.Children(func() {
					timeline := ui.Column().Key("timeline").Style(s.Height(rigTimeline.H), s.Width(s.Fill), s.NoShrink(true))
					ui.Show(func() bool { return !r.hideChat.Get() }, func() {
						r.mgr.FloatingBrowserInChat(r.st, threadA, timeline, chat)
					})
				})
			})
			r.mgr.RenderFloatingBrowser(r.st)
		})
	}, 1200, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame() // the chat's boxes, laid out, place the float
	return tt, builds
}

// The freeRig chat's last-laid-out boxes: the right half of the window,
// its timeline above a 200-tall dock (the composer).
var (
	rigChat     = ui.Rect{X: 600, Y: 0, W: 600, H: 800}
	rigTimeline = ui.Rect{X: 600, Y: 0, W: 600, H: 600}
)

// drag presses at from, moves by (dx, dy) in steps, and lets go.
func drag(tt *ui.Tester, from ui.Rect, dx, dy float32) {
	x, y := from.X+from.W/2, from.Y+from.H/2
	tt.Press(ui.Point{X: x, Y: y}, 0)
	for i := float32(1); i <= 4; i++ {
		tt.MoveTo(ui.Point{X: x + dx*i/4, Y: y + dy*i/4})
	}
	tt.Release(ui.Point{X: x + dx, Y: y + dy})
	tt.Frame()
}

func findFloat(t *testing.T, tt *ui.Tester) ui.Rect {
	t.Helper()
	pop, ok := tt.Find("Floating browser")
	if !ok {
		t.Fatalf("no floating browser; texts=%q", tt.Texts())
	}
	return pop
}

// barOf is the float's title bar: its top 36 DIPs, left of its buttons.
func barOf(pop ui.Rect) ui.Rect { return ui.Rect{X: pop.X + 8, Y: pop.Y + 4, W: 120, H: 28} }

// TestFloatingBrowserDragsAnywhere: the title bar drags the float out of
// the chat, over the rest of the window, in one drag; the page shows once
// a frame throughout, and nothing asks for a frame once it rests.
func TestFloatingBrowserDragsAnywhere(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt, builds := r.freeRigCounted(t)
	docked := findFloat(t, tt)
	if docked.X < 600 {
		t.Fatalf("the float starts docked in the chat, right of x=600: %+v", docked)
	}
	if tt.FrameRequested() {
		t.Fatal("the docked float asks for frames while idle")
	}

	shows, built := r.page(0).showCount(), *builds
	x, y := docked.X+40, docked.Y+18
	tt.Press(ui.Point{X: x, Y: y}, 0)
	for i := float32(1); i <= 5; i++ {
		tt.MoveTo(ui.Point{X: x - 100*i, Y: y - 20*i})
		if got, n := r.page(0).showCount()-shows, *builds-built; got > n {
			t.Fatalf("the page showed %d times in %d builds", got, n)
		}
	}
	tt.Release(ui.Point{X: x - 500, Y: y - 100})
	tt.Frame()
	moved := findFloat(t, tt)
	if dx, dy := moved.X-docked.X, moved.Y-docked.Y; dx > -480 || dx < -520 || dy > -80 || dy < -120 {
		t.Fatalf("dragged by (-500, -100), the float moved by (%.0f, %.0f): %+v -> %+v", dx, dy, docked, moved)
	}
	if moved.X >= 600 {
		t.Fatalf("the float stayed in the chat: %+v", moved)
	}
	if !tt.HasText("FakePage: http://localhost:3000") {
		t.Fatal("the moved float lost its page")
	}
	tt.Advance(time.Minute)
	if tt.FrameRequested() {
		t.Fatal("the moved float asks for frames while idle")
	}

	// It stays where the user put it, frame after frame, and a second drag
	// moves it on from there.
	tt.Frame()
	if again := findFloat(t, tt); again != moved {
		t.Fatalf("the float moved by itself: %+v -> %+v", moved, again)
	}
	drag(tt, barOf(moved), 50, -40)
	if next := findFloat(t, tt); next.X-moved.X < 40 || next.X-moved.X > 60 || moved.Y-next.Y < 30 || moved.Y-next.Y > 50 {
		t.Fatalf("a second drag by (50, -40) moved it %+v -> %+v", moved, next)
	}
}

// TestFloatingBrowserClampsToWindow: dragged past an edge, or left out by
// a shrinking window, the float stays whole inside the window.
func TestFloatingBrowserClampsToWindow(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	drag(tt, barOf(findFloat(t, tt)), 2000, 2000)
	pop := findFloat(t, tt)
	if pop.X+pop.W > 1188.5 || pop.Y+pop.H > 788.5 || pop.X < 11.5 || pop.Y < 11.5 {
		t.Fatalf("dragged past the corner, the float isn't 12 inside the 1200x800 window: %+v", pop)
	}
	tt.Resize(700, 500)
	tt.Frame()
	pop = findFloat(t, tt)
	if pop.X+pop.W > 688.5 || pop.Y+pop.H > 488.5 || pop.X < 11.5 || pop.Y < 11.5 {
		t.Fatalf("the window shrank to 700x500 and the float isn't 12 inside it: %+v", pop)
	}
	drag(tt, barOf(pop), -3000, -3000)
	if pop = findFloat(t, tt); pop.X < 11.5 || pop.Y < 11.5 {
		t.Fatalf("dragged past the top-left, the float isn't 12 inside the window: %+v", pop)
	}
}

// TestFloatingBrowserResizes: the corner grip resizes the float, never
// under its least size.
func TestFloatingBrowserResizes(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	drag(tt, barOf(findFloat(t, tt)), -400, -200) // clear of the composer as it grows
	before := findFloat(t, tt)
	grip, ok := tt.Find("Resize floating browser")
	if !ok {
		t.Fatal("the float has no resize grip")
	}
	drag(tt, grip, 120, 80)
	after := findFloat(t, tt)
	if dw, dh := after.W-before.W, after.H-before.H; dw < 110 || dw > 130 || dh < 70 || dh > 90 || after.X != before.X || after.Y != before.Y {
		t.Fatalf("the grip dragged by (120, 80) took the float %+v -> %+v", before, after)
	}
	grip, _ = tt.Find("Resize floating browser")
	drag(tt, grip, -2000, -2000)
	if least := findFloat(t, tt); least.W < 320 || least.H < 200 {
		t.Fatalf("the float shrank under its least size: %+v", least)
	}
	if tt.FrameRequested() {
		t.Fatal("the resized float asks for frames while idle")
	}
}

// TestFreeFloatKeepsClearOfComposer: as T3's mini player does, a float the
// user drops over the chat's composer shows above or beside it instead,
// keeping where the user put it for when the composer moves away.
func TestFreeFloatKeepsClearOfComposer(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	docked := findFloat(t, tt)
	// Drop its bar at the composer's top, in the middle of the chat.
	drag(tt, barOf(docked), 900-(docked.X+68), 640-(docked.Y+18))
	pop := findFloat(t, tt)
	composer := ui.Rect{X: rigChat.X, Y: rigTimeline.Y + rigTimeline.H, W: rigChat.W, H: rigChat.H - rigTimeline.H}
	overlaps := pop.X < composer.X+composer.W && pop.X+pop.W > composer.X && pop.Y < composer.Y+composer.H && pop.Y+pop.H > composer.Y
	if overlaps {
		t.Fatalf("the float %+v covers the composer %+v", pop, composer)
	}
	if pop.Y+pop.H > composer.Y-11.5 && pop.X+pop.W > composer.X-11.5 {
		t.Fatalf("the float %+v isn't 12 clear of the composer %+v", pop, composer)
	}
	if tt.FrameRequested() {
		t.Fatal("keeping clear of the composer asks for frames while idle")
	}
	// With the chat hidden there is no composer to keep clear of: the
	// float goes back where the user put it.
	r.hideChat.Set(true)
	tt.Frame()
	if back := findFloat(t, tt); back.Y+back.H <= composer.Y {
		t.Fatalf("with no chat showing, the float still keeps clear of its composer: %+v", back)
	}
	r.hideChat.Set(false)
	tt.Frame()

	// The next drag starts from where it shows: up 100 moves it up 100.
	drag(tt, barOf(pop), 0, -100)
	if up := findFloat(t, tt); pop.Y-up.Y < 90 || pop.Y-up.Y > 110 {
		t.Fatalf("dragged up 100 from %+v, the float went to %+v", pop, up)
	}
}

// TestGripStopsAtWindowEdge: dragged past the window's edges, the grip
// grows the float up to them, its top-left corner staying put.
func TestGripStopsAtWindowEdge(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	// To the window's top, where, grown to its edges, it has no room
	// above the composer to move to.
	drag(tt, barOf(findFloat(t, tt)), -400, -1000)
	before := findFloat(t, tt)
	grip, _ := tt.Find("Resize floating browser")
	drag(tt, grip, 2000, 2000)
	after := findFloat(t, tt)
	if after.X != before.X || after.Y != before.Y {
		t.Fatalf("the grip moved the float's corner: %+v -> %+v", before, after)
	}
	if after.X+after.W > 1188.5 || after.Y+after.H > 788.5 || after.W < before.W || after.H < before.H {
		t.Fatalf("the grip didn't grow the float to 12 inside the window's edges: %+v -> %+v", before, after)
	}
}

// TestDragKeepsBarUnderPointer: the bar stays under the pointer through a
// drag, even over the composer, and the float leaves the composer as the
// pointer lets go (T3's mini player keeps clear of its composer at rest).
func TestDragKeepsBarUnderPointer(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	drag(tt, barOf(findFloat(t, tt)), -100, -1000) // to the window's top
	pop := findFloat(t, tt)
	x, y := pop.X+40, pop.Y+18
	tt.Press(ui.Point{X: x, Y: y}, 0)
	for i := float32(1); i <= 6; i++ {
		px, py := x+10*i, y+60*i // down over the composer, below y=600
		tt.MoveTo(ui.Point{X: px, Y: py})
		if now := findFloat(t, tt); now.X+40 != px || now.Y+18 != py {
			t.Fatalf("move %v: the bar left the pointer at (%.0f, %.0f): float %+v", i, px, py, now)
		}
	}
	tt.Release(ui.Point{X: x + 60, Y: y + 360})
	tt.Frame()
	rest := findFloat(t, tt)
	composer := ui.Rect{X: rigChat.X, Y: rigTimeline.Y + rigTimeline.H, W: rigChat.W, H: rigChat.H - rigTimeline.H}
	if rest.X < composer.X+composer.W && rest.X+rest.W > composer.X && rest.Y+rest.H > composer.Y {
		t.Fatalf("let go over the composer %+v, the float stays on it: %+v", composer, rest)
	}
	if tt.FrameRequested() {
		t.Fatal("the float asks for frames after the drag")
	}
}

// TestThreadGoneForgetsFloatPlace: a thread's removal, or a hub switch,
// forgets where the user put its float; a new one docks again.
func TestThreadGoneForgetsFloatPlace(t *testing.T) {
	for _, forget := range []string{threadA, ""} {
		r := newBrowserRig(t, nil)
		tt := r.freeRig(t)
		drag(tt, barOf(findFloat(t, tt)), -400, 0)
		if moved := findFloat(t, tt); moved.X >= 600 {
			t.Fatalf("the float didn't leave the chat: %+v", moved)
		}
		r.mgr.ForgetBrowserThread(forget)
		r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
		r.closeBrowserPane(t, threadA)
		tt.Frame()
		if again := findFloat(t, tt); again.X < 600 {
			t.Fatalf("ForgetBrowserThread(%q) kept the float's place: %+v", forget, again)
		}
	}
}

// TestDragEndedElsewhereLeavesComposer: a drag over the composer that ends
// while the float isn't shown (another thread routed, say) ends as a
// release where the float next shows: back, it keeps clear of the
// composer. Both for a free float and for the first drag, of the docked
// one.
func TestDragEndedElsewhereLeavesComposer(t *testing.T) {
	for _, docked := range []bool{false, true} {
		r := newBrowserRig(t, nil)
		tt := r.freeRig(t)
		if !docked {
			drag(tt, barOf(findFloat(t, tt)), -100, 0)
		}
		pop := findFloat(t, tt)
		x, y := pop.X+40, pop.Y+18
		tt.Press(ui.Point{X: x, Y: y}, 0)
		for i := float32(1); i <= 6; i++ {
			tt.MoveTo(ui.Point{X: x - 10*i, Y: y + 60*i})
		}
		if over := findFloat(t, tt); over.Y+over.H <= 600 {
			t.Fatalf("docked=%v: the held float didn't reach over the composer: %+v", docked, over)
		}
		r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadB})
		tt.Frame()
		tt.Release(ui.Point{X: x - 60, Y: y + 360})
		tt.Frame()
		r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
		tt.Frame()
		back := findFloat(t, tt)
		composer := ui.Rect{X: rigChat.X, Y: rigTimeline.Y + rigTimeline.H, W: rigChat.W, H: rigChat.H - rigTimeline.H}
		if back.X < composer.X+composer.W && back.X+back.W > composer.X && back.Y+back.H > composer.Y {
			t.Fatalf("docked=%v: a drag let go elsewhere left the float on the composer %+v: %+v", docked, composer, back)
		}
		if tt.FrameRequested() {
			t.Fatalf("docked=%v: the float asks for frames after the drag", docked)
		}
	}
}

// TestFloatShowsDesktopLayoutScaled: floating, the page lays out at the
// desktop width and is zoomed down to the float's (browse.Zoomer); a wider
// float zooms less, rest frames zoom nothing, and docked it is at 1 again.
func TestFloatShowsDesktopLayoutScaled(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	pg := r.page(0)
	if z, _ := pg.zoomed(); z != 0.4 {
		t.Fatalf("the 480-wide float's page zoom = %v, want 0.4, the least zoom (laid out 1200 wide)", z)
	}
	drag(tt, barOf(findFloat(t, tt)), -400, 0)
	grip, _ := tt.Find("Resize floating browser")
	drag(tt, grip, 160, 0) // 640 wide
	z, calls := pg.zoomed()
	if w := findFloat(t, tt).W; w != 640 || z != 0.5 {
		t.Fatalf("the float %v wide zooms its page to %v, want 640 wide at 0.5", w, z)
	}
	for range 3 {
		tt.Frame()
	}
	if _, again := pg.zoomed(); again != calls {
		t.Fatalf("frames at rest zoomed the page %d more times", again-calls)
	}

	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	leafID, tab, ok := browserPaneTab(r.st, threadA)
	if !ok {
		t.Fatal("Dock to pane didn't bring the pane back")
	}
	pane := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		r.mgr.RenderPane(r.st, threadA, tab, leafID, true)
	}, 900, 700)
	t.Cleanup(pane.Close)
	pane.Frame()
	if z, _ := pg.zoomed(); z != 1 {
		t.Fatalf("docked, the page's zoom = %v, want 1", z)
	}
}

// TestBrowserToggleReopensClosedFloat: a float the user closed comes back
// with BrowserToggle, the same tab where the user left it; a second
// toggle hides it; a thread without a page has no toggle.
func TestBrowserToggleReopensClosedFloat(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	drag(tt, barOf(findFloat(t, tt)), -300, 40)
	where := findFloat(t, tt)
	if err := tt.Click("Close floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("Close left the float showing")
	}
	mode, toggle := r.mgr.BrowserToggle(r.st, threadA)
	if mode != state.BrowserToggleShow || toggle == nil {
		t.Fatalf("a closed float's toggle is %v, want Show", mode)
	}
	toggle()
	tt.Frame()
	if back := findFloat(t, tt); back != where || !tt.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("toggled back, the float is at %+v, want %+v with its page", back, where)
	}
	if r.pageCount() != 1 {
		t.Fatalf("the toggle opened %d pages, want the one", r.pageCount())
	}
	if mode, toggle = r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleHide {
		t.Fatalf("a showing float's toggle is %v, want Hide", mode)
	}
	toggle()
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("the second toggle didn't hide the float")
	}
	if tt.FrameRequested() {
		t.Fatal("the toggled float asks for frames while idle")
	}
	if mode, _ := r.mgr.BrowserToggle(r.st, threadB); mode != state.BrowserToggleOpen {
		t.Fatalf("a thread without a browser page has toggle %v, want Open", mode)
	}
}

// TestBrowserToggleShowsWithAutoShowOff: with Auto-show off, no float pops
// up by itself, and the toggle still shows it.
func TestBrowserToggleShowsWithAutoShowOff(t *testing.T) {
	r := newBrowserRig(t, nil)
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	tt := r.freeRig(t)
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("the float showed itself with Auto-show off")
	}
	mode, toggle := r.mgr.BrowserToggle(r.st, threadA)
	if mode != state.BrowserToggleShow {
		t.Fatalf("with Auto-show off the toggle is %v, want Show", mode)
	}
	toggle()
	tt.Frame()
	findFloat(t, tt)
}

// TestOpeningBrowserPaneReShowsDetachedPage: a Browser pane the user opens
// (the leaf's + menu) while the thread's page is detached shows that page,
// and opens no second one.
func TestOpeningBrowserPaneReShowsDetachedPage(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	tabID := r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Closable: true})
	leafID, tab, ok := browserPaneTab(r.st, threadA)
	if !ok || tab.ID != tabID {
		t.Fatalf("no new Browser pane tab: ok=%v tab=%+v", ok, tab)
	}
	pane := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		r.mgr.RenderPane(r.st, threadA, tab, leafID, true)
	}, 900, 700)
	t.Cleanup(pane.Close)
	pane.Frame()
	if r.pageCount() != 1 || !pane.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("the new Browser pane opened %d pages, showing %q; want the detached page", r.pageCount(), pane.Texts())
	}
	if mode, _ := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleInPane {
		t.Fatalf("a page its pane shows has toggle %v, want InPane", mode)
	}
}

// TestGlobeOpensFloatingBrowser: with no page, the header toggle opens a
// new page for the thread in its floating browser, Auto-show off or not,
// its address field focused; the agent's next call uses that page rather
// than opening a second; nothing asks for frames at rest.
func TestGlobeOpensFloatingBrowser(t *testing.T) {
	r := newBrowserRig(t, nil)
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	tt, _ := r.chatRig(t)
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("a float shows before any page opened")
	}
	mode, toggle := r.mgr.BrowserToggle(r.st, threadA)
	if mode != state.BrowserToggleOpen || toggle == nil {
		t.Fatalf("a thread without a page has toggle %v, want Open", mode)
	}
	toggle()
	tt.Frame()
	findFloat(t, tt)
	if r.pageCount() != 1 || !tt.HasText("FakePage: https://example.com") {
		t.Fatalf("Open made %d pages, showing %q; want one, the start page", r.pageCount(), tt.Texts())
	}
	if _, _, ok := browserPaneTab(r.st, threadA); ok {
		t.Fatal("Open put the page in a pane")
	}
	if !tt.Focused("Address") {
		t.Fatal("the opened float's address field isn't focused")
	}
	if mode, _ = r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleHide {
		t.Fatalf("an opened float's toggle is %v, want Hide", mode)
	}

	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	tt.Frame()
	if r.pageCount() != 1 || !tt.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("the agent's call made %d pages, the float shows %q; want it in the opened one", r.pageCount(), tt.Texts())
	}
	if _, _, ok := browserPaneTab(r.st, threadA); ok {
		t.Fatal("the agent's call put the user's float in a pane")
	}

	// The page is the user's: it outlives the agent's lease.
	r.advance(10 * time.Minute)
	r.mgr.PruneThread(threadA, r.st.LayoutForThread(threadA))
	tt.Frame()
	if r.page(0).isClosed() {
		t.Fatal("the user's float page went with the agent's lease")
	}
	findFloat(t, tt)
	tt.Advance(2 * time.Second)
	if tt.FrameRequested() {
		t.Fatal("the opened float asks for frames while idle")
	}
}

// TestPopOutMovesPaneToFloat: the pane's pop-out puts its page, the same
// page, in the floating browser and takes it out of the pane; the float's
// Dock puts it back in a pane, the same page still.
func TestPopOutMovesPaneToFloat(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "http://localhost:3000", Closable: true})
	leafID, tab, ok := browserPaneTab(r.st, threadA)
	if !ok {
		t.Fatal("no Browser pane tab")
	}
	pane := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.DynamicOn(func() string {
			_ = r.st.Track(state.DomainTiles)
			_, tab, _ := browserPaneTab(r.st, threadA)
			return tab.ID
		}, func(id string) {
			if _, tab, ok := browserPaneTab(r.st, threadA); ok && tab.ID == id {
				r.mgr.RenderPane(r.st, threadA, tab, leafID, true)
			}
		})
	}, 900, 700)
	t.Cleanup(pane.Close)
	pane.Frame()
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	r.mgr.PruneThread(threadA, r.st.LayoutForThread(threadA))
	if _, _, ok := browserPaneTab(r.st, threadA); ok {
		t.Fatal("the popped-out page's pane tab is still open")
	}
	tt, _ := r.chatRig(t)
	findFloat(t, tt)
	if r.pageCount() != 1 || r.page(0).isClosed() || !tt.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("after pop-out: %d pages, first closed=%v, float shows %q; want the pane's page", r.pageCount(), r.page(0).isClosed(), tt.Texts())
	}
	if mode, _ := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleHide {
		t.Fatalf("a popped-out float's toggle is %v, want Hide", mode)
	}

	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	_, back, ok := browserPaneTab(r.st, threadA)
	if !ok || back.ID != tab.ID {
		t.Fatalf("Dock: pane tab %+v (ok=%v), want %q back", back, ok, tab.ID)
	}
	pane.Frame()
	if r.pageCount() != 1 || !pane.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("docked: %d pages, pane shows %q; want the one page", r.pageCount(), pane.Texts())
	}
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("the docked page still floats")
	}
	// Docked, it is the pane's again: closing the pane destroys it.
	r.closeBrowserPane(t, threadA)
	if !r.page(0).isClosed() {
		t.Fatal("a docked page outlived its pane")
	}
}

// TestAgentUsesUserFloatOverShownPane: a call naming no tab uses the page
// the user floated, even while a Browser pane of the thread shows another.
func TestAgentUsesUserFloatOverShownPane(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Pane", Path: "http://pane.example/", Closable: true, ResourceID: "pane-a"})
	leafID, paneTab, _ := browserPaneTab(r.st, threadA)
	floatTab := state.PaneTab{Kind: state.PaneBrowser, Title: "Float", Path: "http://float.example/", Closable: true, ResourceID: "pane-b"}
	floatTab.ID = r.st.OpenPaneTab(threadA, leafID, floatTab)
	pane := r.paneRig(t, paneTab, leafID)
	float := r.paneRig(t, floatTab, leafID)
	if err := float.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	pane.Frame() // the pane's is the shown tab
	if mode, _ := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleHide {
		t.Fatalf("with a page floated the toggle is %v, want Hide", mode)
	}
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	if r.pageCount() != 2 || r.page(1).currentURL() != "http://localhost:3000" || r.page(0).currentURL() != "http://pane.example/" {
		t.Fatalf("the agent's call: %d pages, float %q, pane %q; want it in the float", r.pageCount(), r.page(1).currentURL(), r.page(0).currentURL())
	}
}

func (p *fakeBrowsePage) currentURL() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.url
}

// chatViewRig is a 900 by 700 window that is all chat view (windowRig).
func (r *browserRig) chatViewRig(t *testing.T, dockH *ui.Signal[float32]) *ui.Tester {
	t.Helper()
	return r.windowRig(t, dockH, ui.NewSignal(float32(0)))
}

// windowRig is a 900 by 700 window: a chat view, as the thread's ChatView
// lays it out (a 48-tall header, its timeline, where ChatOverlay runs, and
// the dock, the composer, dockH tall), left of a pane paneW wide, then the
// window's float layer. threadA has a hidden leased page and is the route.
func (r *browserRig) windowRig(t *testing.T, dockH, paneW *ui.Signal[float32]) *ui.Tester {
	t.Helper()
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Key("window").Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Row().Key("panes").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				chat := ui.Column().Key("chat").Style(s.Grow(1), s.Height(s.Fill))
				chat.Children(func() {
					ui.Box().Key("header").Style(s.Height(48), s.Width(s.Fill), s.NoShrink(true))
					timeline := ui.Column().Key("timeline").Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip))
					timeline.Children(func() {
						r.mgr.FloatingBrowserInChat(r.st, threadA, timeline, chat)
					})
					ui.Box().Key("dock").Style(s.Height(func() float32 { return dockH.Get() }), s.Width(s.Fill), s.NoShrink(true))
				})
				ui.Show(func() bool { return paneW.Get() > 0 }, func() {
					ui.Box().Key("pane").Style(s.Width(func() float32 { return paneW.Get() }), s.Height(s.Fill), s.NoShrink(true))
				})
			})
			r.mgr.RenderFloatingBrowser(r.st)
		})
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame() // the chat's boxes, laid out, place the float
	return tt
}

// TestUnplacedFloatSitsInWindowCorner: a float the user hasn't moved shows
// at its default size in the window's bottom-right corner, 12 in, over the
// pane right of the chat; as the only pane, the chat's composer moves it up
// to end 12 above the composer, following the composer as it grows, and a
// short window shrinks it. It keeps to the corner as the window resizes.
// Nothing asks for frames at rest.
func TestUnplacedFloatSitsInWindowCorner(t *testing.T) {
	r := newBrowserRig(t, nil)
	dockH, paneW := ui.NewSignal(float32(160)), ui.NewSignal(float32(600))
	tt := r.windowRig(t, dockH, paneW)
	const gap = 12
	at := func(what string, wantRight, wantBottom, wantH float32) {
		t.Helper()
		f := findFloat(t, tt)
		if f.X+f.W != wantRight || f.Y+f.H != wantBottom || f.H != wantH || f.W != 480 {
			t.Fatalf("%s: the float is at %+v; want 480x%v, right %v, bottom %v", what, f, wantH, wantRight, wantBottom)
		}
	}
	at("over the right pane", 900-gap, 700-gap, 360)
	tt.Resize(1000, 760)
	tt.Frame()
	at("window resized", 1000-gap, 760-gap, 360)
	tt.Resize(900, 700)

	paneW.Set(0) // the chat alone
	tt.Frame()
	tt.Frame()
	at("chat only", 900-gap, 700-160-gap, 360)
	dockH.Set(dockH.Peek() + 80) // four more lines
	tt.Frame()
	tt.Frame()
	at("composer grown", 900-gap, 700-240-gap, 360)
	tt.Resize(900, 520) // 280 above the composer: room for less than 360
	tt.Frame()
	tt.Frame()
	at("short window", 900-gap, 520-240-gap, 520-240-2*gap)
	tt.Resize(900, 700)
	dockH.Set(160)
	tt.Frame()
	tt.Frame()
	at("back", 900-gap, 700-160-gap, 360)
	tt.Advance(2 * time.Second)
	if tt.FrameRequested() {
		t.Fatal("the unplaced float asks for frames while idle")
	}
}

// TestPlacedFloatStaysAsWindowResizes: a float the user moved stays where
// they put it as the window grows.
func TestPlacedFloatStaysAsWindowResizes(t *testing.T) {
	r := newBrowserRig(t, nil)
	dockH, paneW := ui.NewSignal(float32(160)), ui.NewSignal(float32(600))
	tt := r.windowRig(t, dockH, paneW)
	drag(tt, barOf(findFloat(t, tt)), -100, -100)
	placed := findFloat(t, tt)
	tt.Resize(1100, 800)
	tt.Frame()
	if f := findFloat(t, tt); f != placed {
		t.Fatalf("the window grew and the placed float moved from %+v to %+v", placed, f)
	}
}

// TestPlacedFloatStaysAsComposerGrows: once the user moves the float, a
// growing composer doesn't move it.
func TestPlacedFloatStaysAsComposerGrows(t *testing.T) {
	r := newBrowserRig(t, nil)
	dockH := ui.NewSignal(float32(160))
	tt := r.chatViewRig(t, dockH)
	drag(tt, barOf(findFloat(t, tt)), -300, -150)
	tt.Frame()
	placed := findFloat(t, tt)
	dockH.Set(dockH.Peek() + 80)
	tt.Frame()
	tt.Frame()
	if f := findFloat(t, tt); f != placed {
		t.Fatalf("the composer grew and the placed float moved from %+v to %+v", placed, f)
	}
}

// floatZone is a resize zone of the float, by its label, the edges it
// moves, and its cursor.
type floatZone struct {
	label      string
	l, t, r, b bool
	cursor     s.CursorShape
}

var floatZones = []floatZone{
	{"Resize floating browser: left edge", true, false, false, false, s.CursorResizeEW},
	{"Resize floating browser: right edge", false, false, true, false, s.CursorResizeEW},
	{"Resize floating browser: top edge", false, true, false, false, s.CursorResizeNS},
	{"Resize floating browser: bottom edge", false, false, false, true, s.CursorResizeNS},
	{"Resize floating browser: top-left corner", true, true, false, false, s.CursorResizeNWSE},
	{"Resize floating browser", false, false, true, true, s.CursorResizeNWSE},
	{"Resize floating browser: top-right corner", false, true, true, false, s.CursorResizeNESW},
	{"Resize floating browser: bottom-left corner", true, false, false, true, s.CursorResizeNESW},
}

// resized is r with the edges z moves moved by (dx, dy), the others kept.
func (z floatZone) resized(r ui.Rect, dx, dy float32) ui.Rect {
	if z.l {
		r.X, r.W = r.X+dx, r.W-dx
	}
	if z.r {
		r.W += dx
	}
	if z.t {
		r.Y, r.H = r.Y+dy, r.H-dy
	}
	if z.b {
		r.H += dy
	}
	return r
}

// TestFloatResizesFromEveryEdge: each edge and corner of a float takes
// the pointer from the page under it, shows its resize cursor, and moves
// its edges with the pointer, the opposite ones staying put; at rest
// nothing asks for frames.
func TestFloatResizesFromEveryEdge(t *testing.T) {
	for _, z := range floatZones {
		t.Run(z.label, func(t *testing.T) {
			r := newBrowserRig(t, nil)
			tt := r.freeRig(t)
			drag(tt, barOf(findFloat(t, tt)), -300, -100) // room on every side
			before := findFloat(t, tt)
			zone, ok := tt.Find(z.label)
			if !ok {
				t.Fatalf("no zone %q", z.label)
			}
			cx, cy := zone.X+zone.W/2, zone.Y+zone.H/2
			pg := r.page(0)
			tt.ClickAt(ui.Point{X: before.X + before.W/2, Y: before.Y + before.H/2})
			tt.ClickAt(ui.Point{X: cx, Y: cy})
			tt.Frame()
			pg.mu.Lock()
			clicks := pg.clicks
			pg.mu.Unlock()
			if clicks != 1 {
				t.Fatalf("clicks on the page's middle and on the zone %+v: the page took %d, want only the first", zone, clicks)
			}
			tt.MoveTo(ui.Point{X: cx, Y: cy})
			tt.Frame()
			if got := tt.Cursor(); got != z.cursor {
				t.Fatalf("hovering the zone shows cursor %v, want %v", got, z.cursor)
			}
			drag(tt, zone, -30, -20)
			if after, want := findFloat(t, tt), z.resized(before, -30, -20); after != want {
				t.Fatalf("dragged by (-30, -20): %+v -> %+v, want %+v", before, after, want)
			}
			tt.MoveTo(ui.Point{X: 0, Y: 0})
			tt.Advance(2 * time.Second)
			if tt.FrameRequested() {
				t.Fatal("the resized float asks for frames while idle")
			}
		})
	}
}

// TestFloatResizeClamps: no edge resizes the float under 320x200, the
// opposite edge staying put, nor past 12 inside the window.
func TestFloatResizeClamps(t *testing.T) {
	r := newBrowserRig(t, nil)
	tt := r.freeRig(t)
	r.hideChat.Set(true) // no composer to keep clear of
	tt.Frame()
	drag(tt, barOf(findFloat(t, tt)), -300, 100) // mid-window
	resize := func(label string, dx, dy float32) (before, after ui.Rect) {
		t.Helper()
		before = findFloat(t, tt)
		zone, ok := tt.Find(label)
		if !ok {
			t.Fatalf("no zone %q", label)
		}
		drag(tt, zone, dx, dy)
		return before, findFloat(t, tt)
	}
	// Each step leaves the edge it keeps clear of the window's, where a
	// float kept inside the window (clampFloat) would show it moved.
	if b, f := resize("Resize floating browser: left edge", 2000, 0); f.W != 320 || f.X+f.W != b.X+b.W {
		t.Fatalf("the left edge dragged far right: %+v -> %+v; want 320 wide, right edge kept", b, f)
	}
	if b, f := resize("Resize floating browser: top edge", 0, 2000); f.H != 200 || f.Y+f.H != b.Y+b.H {
		t.Fatalf("the top edge dragged far down: %+v -> %+v; want 200 tall, bottom edge kept", b, f)
	}
	if b, f := resize("Resize floating browser: right edge", 3000, 0); f.X+f.W != 1200-12 || f.X != b.X {
		t.Fatalf("the right edge dragged past the window: %+v -> %+v; want it 12 inside, the left edge kept", b, f)
	}
	if b, f := resize("Resize floating browser: bottom edge", 0, 3000); f.Y+f.H != 800-12 || f.Y != b.Y {
		t.Fatalf("the bottom edge dragged past the window: %+v -> %+v; want it 12 inside, the top kept", b, f)
	}
	resize("Resize floating browser: bottom edge", 0, -300)
	resize("Resize floating browser: right edge", -300, 0)
	if b, f := resize("Resize floating browser: top-left corner", -3000, -3000); f.X != 12 || f.Y != 12 || f.X+f.W != b.X+b.W || f.Y+f.H != b.Y+b.H {
		t.Fatalf("the top-left corner dragged past the window: %+v -> %+v; want at (12, 12), bottom-right kept", b, f)
	}
}

// TestResizingUnplacedFloatPlacesIt: the first resize of a float the user
// hasn't moved starts from where it shows, and leaves it placed: it no
// longer follows the composer down as the composer shrinks.
func TestResizingUnplacedFloatPlacesIt(t *testing.T) {
	r := newBrowserRig(t, nil)
	dockH := ui.NewSignal(float32(160))
	tt := r.chatViewRig(t, dockH)
	before := findFloat(t, tt)
	zone, _ := tt.Find("Resize floating browser: left edge")
	drag(tt, zone, -100, 0)
	want := ui.Rect{X: before.X - 100, Y: before.Y, W: before.W + 100, H: before.H}
	if f := findFloat(t, tt); f != want {
		t.Fatalf("the unplaced float's left edge dragged by -100: %+v -> %+v, want %+v", before, f, want)
	}
	dockH.Set(dockH.Peek() - 60)
	tt.Frame()
	tt.Frame()
	if f := findFloat(t, tt); f != want {
		t.Fatalf("resized, the float still follows the composer: %+v, want %+v", f, want)
	}
}

// TestFloatReactiveHygiene: the float, its toggle and the browser host
// read signals only in bindings and write them only from handlers: no
// untracked reads, no writes to what a view owns, no effects that read
// nothing, through a drag, a resize, a growing composer and a close.
func TestFloatReactiveHygiene(t *testing.T) {
	r := newBrowserRig(t, nil)
	dockH := ui.NewSignal(float32(160))
	tt := r.chatViewRig(t, dockH)
	host := ui.NewTester(func() { r.mgr.RenderBrowserHost(r.st) }, 400, 300)
	t.Cleanup(host.Close)
	drag(tt, barOf(findFloat(t, tt)), -200, -100)
	grip, _ := tt.Find("Resize floating browser")
	drag(tt, grip, 40, 40)
	dockH.Set(240)
	tt.Frame()
	if err := tt.Click("Close floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	host.Frame()
	for name, x := range map[string]*ui.Tester{"window": tt, "host": host} {
		if u := x.Untracked(); len(u) > 0 {
			t.Errorf("%s: untracked reads: %v", name, u)
		}
		if w := x.OwnedWrites(); len(w) > 0 {
			t.Errorf("%s: owned writes: %v", name, w)
		}
		if se := x.StaticEffects(); len(se) > 0 {
			t.Errorf("%s: static effects: %v", name, se)
		}
	}
}

// TestUnplacedFloatFollowsChatMovedByPanes: a change of the panes that
// moves the chat without resizing it, as swapping two equal panes does,
// moves the composer the float keeps clear of: off the corner, the float
// goes back down into it.
func TestUnplacedFloatFollowsChatMovedByPanes(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
	left := ui.NewSignal(float32(500)) // the pane left of the chat
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Row().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
				ui.Box().Style(s.Width(func() float32 { return left.Get() }), s.Height(s.Fill), s.NoShrink(true))
				chat := ui.Column().Key("chat").Style(s.Width(400), s.Height(s.Fill), s.NoShrink(true))
				chat.Children(func() {
					timeline := ui.Column().Key("timeline").Style(s.Grow(1), s.Width(s.Fill))
					timeline.Children(func() {
						r.mgr.FloatingBrowserInChat(r.st, threadA, timeline, chat)
					})
					ui.Box().Key("dock").Style(s.Height(160), s.Width(s.Fill), s.NoShrink(true))
				})
			})
			r.mgr.RenderFloatingBrowser(r.st)
		})
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	if f := findFloat(t, tt); f.Y+f.H != 700-160-12 {
		t.Fatalf("over the chat's composer, the float is at %+v; want it 12 above the composer", f)
	}
	// The panes swap: the chat goes left, its size the same.
	left.Set(0)
	r.st.Touch(state.DomainTiles)
	tt.Frame()
	tt.Frame()
	if f := findFloat(t, tt); f.Y+f.H != 700-12 {
		t.Fatalf("with the chat moved off the corner, the float is at %+v; want it in the corner", f)
	}
	tt.Advance(2 * time.Second)
	if tt.FrameRequested() {
		t.Fatal("following the moved chat asks for frames while idle")
	}
}

// paneRig renders thread A's Browser pane tab of tab's id, as its pane
// shows it, the active one.
func (r *browserRig) paneRig(t *testing.T, tab state.PaneTab, leafID string) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		r.mgr.RenderPane(r.st, threadA, tab, leafID, true)
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame() // the page is made after the first frame
	return tt
}

// TestGlobeInPaneForAnyPaneBrowser: a Browser pane no agent leases, one
// the user opened (+ > Browser) or a float the user docked, makes the
// globe say the browser is in a pane, inert, rather than offer to open a
// second page.
func TestGlobeInPaneForAnyPaneBrowser(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "http://pane.example/", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	r.paneRig(t, tab, leafID)
	if mode, toggle := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleInPane || toggle != nil {
		t.Fatalf("with the user's Browser pane showing, the globe is %v (toggle %v), want InPane, inert", mode, toggle != nil)
	}

	r2 := newBrowserRig(t, nil)
	tt, _ := r2.chatRig(t)
	_, open := r2.mgr.BrowserToggle(r2.st, threadA)
	open()
	tt.Frame()
	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if mode, _ := r2.mgr.BrowserToggle(r2.st, threadA); mode != state.BrowserToggleInPane {
		t.Fatalf("a docked float's globe is %v, want InPane", mode)
	}
	if r2.pageCount() != 1 {
		t.Fatalf("%d pages, want the one", r2.pageCount())
	}
}

// TestPopOutKeepsTabItCantFloat: a pane whose page isn't made, which a
// float can't show, or whose tab won't close, stays as it is on Pop out.
func TestPopOutKeepsTabItCantFloat(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mgr.SetBrowserOpener(func(string, browse.Events) (browse.Page, error) { return nil, errors.New("no engine") })
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "http://pane.example/", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	pane := r.paneRig(t, tab, leafID)
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	if _, still, ok := browserPaneTab(r.st, threadA); !ok || still.ID != tab.ID {
		t.Fatal("Pop out of a pane with no page closed its tab, which nothing can show now")
	}
	if mode, _ := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleInPane {
		t.Fatalf("after a Pop out that can't float, the globe is %v, want InPane", mode)
	}

	// The thread's last pane tab, which can't close.
	r2 := newBrowserRig(t, nil)
	only := state.PaneTab{ID: "only-browser", Kind: state.PaneBrowser, Title: "Browser", Icon: "safari", Path: "http://pane.example/"}
	r2.st.LayoutForThread(threadA).Root = &state.TileNode{ID: "only", Tabs: []state.PaneTab{only}, ActiveTabID: only.ID}
	pane2 := r2.paneRig(t, only, "only")
	if err := pane2.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	if _, still, ok := browserPaneTab(r2.st, threadA); !ok || still.ID != only.ID {
		t.Fatal("the last pane tab went")
	}
	if mode, _ := r2.mgr.BrowserToggle(r2.st, threadA); mode != state.BrowserToggleInPane {
		t.Fatalf("a Pop out whose tab didn't close left the globe at %v, want InPane", mode)
	}
	pane2.Frame()
	tt, _ := r2.chatRig(t)
	if _, ok := tt.Find("Floating browser"); ok || !pane2.HasText("FakePage: http://pane.example/") {
		t.Fatalf("a Pop out whose tab didn't close: floats %v, pane shows %q; want the pane's page in the pane", ok, pane2.Texts())
	}
	// A Browser pane the user opens next gets a page of its own, not the
	// one this pane shows.
	second := state.PaneTab{Kind: state.PaneBrowser, Title: "Second", Path: "http://second.example/", Closable: true}
	second.ID = r2.st.OpenPaneTab(threadA, "only", second)
	r2.paneRig(t, second, "only")
	if r2.pageCount() != 2 {
		t.Fatalf("a second Browser pane made %d pages, want 2: it took the first pane's page", r2.pageCount())
	}
}

// TestDockedPopOutHonoursAutoShowOff: with Auto-show off, a page once
// popped out and docked back doesn't float by itself later, as the agent
// leases it and the user closes its pane.
func TestDockedPopOutHonoursAutoShowOff(t *testing.T) {
	r := newBrowserRig(t, nil)
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "http://pane.example/", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	pane := r.paneRig(t, tab, leafID)
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	r.mgr.PruneThread(threadA, r.st.LayoutForThread(threadA))
	tt, _ := r.chatRig(t)
	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("with Auto-show off, the once popped-out page floated by itself")
	}
	if r.pageCount() != 1 {
		t.Fatalf("%d pages, want the one", r.pageCount())
	}
}

// TestHiddenLeasedFloatGoesAsLeaseEnds: a leased tab hidden behind another
// tab of its pane floats while leased, and stops as the lease ends, with
// nothing else happening.
func TestHiddenLeasedFloatGoesAsLeaseEnds(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.ab.SetTimings(0, 2*time.Second, 150*time.Millisecond)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	leafID, _, _ := browserPaneTab(r.st, threadA)
	r.st.OpenPaneTab(threadA, leafID, state.PaneTab{Kind: state.PaneFiles})
	tt, _ := r.chatRig(t)
	findFloat(t, tt)
	r.advance(150 * time.Millisecond) // The lease ends now, however long the above took.
	deadline := time.Now().Add(3 * time.Second)
	for {
		tt.Frame()
		if _, ok := tt.Find("Floating browser"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the hidden tab still floats after its lease ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r.page(0).isClosed() {
		t.Fatal("the lease's end closed a page its pane holds")
	}
}

// TestBrowserPaneReactiveHygiene: the Browser pane, which adopts tabs and
// zooms pages as it is made, reads and writes signals as the float does.
func TestBrowserPaneReactiveHygiene(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA) // detached: the next Browser pane adopts it
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	pane := r.paneRig(t, tab, leafID)
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	pane.Frame()
	if u := pane.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := pane.OwnedWrites(); len(w) > 0 {
		t.Errorf("owned writes: %v", w)
	}
	if se := pane.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

// showThenClose has thread A's globe show its hidden page, then the
// float's own X put it away.
func (r *browserRig) showThenClose(t *testing.T, tt *ui.Tester) {
	t.Helper()
	mode, show := r.mgr.BrowserToggle(r.st, threadA)
	if mode != state.BrowserToggleShow {
		t.Fatalf("the hidden page's globe is %v, want Show", mode)
	}
	show()
	tt.Frame()
	findFloat(t, tt)
	if err := tt.Click("Close floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
}

// TestFloatCloseHonoursAutoShowOff: with Auto-show off, a page the user
// showed and closed with the float's X stays put away as the agent goes on.
func TestFloatCloseHonoursAutoShowOff(t *testing.T) {
	r := newBrowserRig(t, nil)
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	tt, _ := r.chatRig(t)
	r.showThenClose(t, tt)
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3001"})
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("with Auto-show off, the page the user closed floated again on the agent's next call")
	}
}

// TestAdoptedFloatHonoursAutoShowOff: with Auto-show off, a page the user
// showed, then took into a new Browser pane (+ > Browser), doesn't float by
// itself as that pane closes.
func TestAdoptedFloatHonoursAutoShowOff(t *testing.T) {
	r := newBrowserRig(t, nil)
	off := false
	r.st.Preferences.AutoShowFloatingBrowser = &off
	r.mustCall(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	r.closeBrowserPane(t, threadA)
	tt, _ := r.chatRig(t)
	_, show := r.mgr.BrowserToggle(r.st, threadA)
	show()
	tt.Frame()
	findFloat(t, tt)
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	pane := r.paneRig(t, tab, leafID)
	if !pane.HasText("FakePage: http://localhost:3000") || r.pageCount() != 1 {
		t.Fatalf("the new Browser pane shows %q with %d pages; want it to take the page", pane.Texts(), r.pageCount())
	}
	r.closeBrowserPane(t, threadA)
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("with Auto-show off, the page floated by itself as the pane that took it closed")
	}
}

// TestOpenBrowserThatCantStartLeavesNoTab: the globe's Open browser, where
// no page can be made, leaves no tab, however often it's clicked, and the
// agent finds none.
func TestOpenBrowserThatCantStartLeavesNoTab(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mgr.SetBrowserOpener(func(string, browse.Events) (browse.Page, error) { return nil, errors.New("no engine") })
	for range 3 {
		mode, open := r.mgr.BrowserToggle(r.st, threadA)
		if mode != state.BrowserToggleOpen {
			t.Fatalf("the globe is %v, want Open", mode)
		}
		open()
	}
	out := r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "list"})
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "tab ") {
		t.Fatalf("3 Open browser clicks that made no page left tabs: %s", raw)
	}
}

// TestFailedLeasedPaneGlobeInPane: a pane tab the agent leases whose page
// failed to start makes the globe inert, in a pane, not offer a new page.
func TestFailedLeasedPaneGlobeInPane(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mgr.SetBrowserOpener(func(string, browse.Events) (browse.Page, error) { return nil, errors.New("no engine") })
	r.st.OpenPaneTab(threadA, "", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "http://pane.example/", Closable: true})
	leafID, tab, _ := browserPaneTab(r.st, threadA)
	r.paneRig(t, tab, leafID)
	if _, err := r.call(t, threadA, "browser_navigate", map[string]any{"url": "http://localhost:3000"}); err == nil {
		t.Fatal("a navigate with no page to make succeeded")
	}
	if mode, toggle := r.mgr.BrowserToggle(r.st, threadA); mode != state.BrowserToggleInPane || toggle != nil {
		t.Fatalf("a leased pane whose page failed: globe %v, want InPane, inert", mode)
	}
}

// TestPopOutShowsPoppedPageWhileLeasedTabDocked: with the agent's leased
// tab docked in a pane, popping out another tab shows that tab's page in
// the float, rather than taking it out of its pane to show nothing.
func TestPopOutShowsPoppedPageWhileLeasedTabDocked(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "new", "url": "http://agent.example/"})
	leaf, _, _ := browserPaneTab(r.st, threadA)
	user := state.PaneTab{Kind: state.PaneBrowser, Title: "User page", Path: "http://user.example/", Closable: true}
	user.ID = r.st.OpenPaneTab(threadA, leaf, user)
	pane := r.paneRig(t, user, leaf)
	if !pane.HasText("FakePage: http://user.example/") {
		t.Fatal("the user's page never showed in its pane")
	}
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	for _, tab := range r.st.LayoutForThread(threadA).Root.FindNode(leaf).Tabs {
		if tab.ID == user.ID {
			t.Fatal("the popped-out page stayed in its pane")
		}
	}
	tt, _ := r.chatRig(t)
	if !tt.HasText("FakePage: http://user.example/") {
		t.Fatalf("the popped-out page left its pane but the float doesn't show it; rendered %q", tt.Texts())
	}
}

// TestPopOutShowsLastPoppedPage: of two pages popped out, the float shows
// the one popped out last, whichever was made first.
func TestPopOutShowsLastPoppedPage(t *testing.T) {
	r := newBrowserRig(t, nil)
	first := state.PaneTab{Kind: state.PaneBrowser, Title: "First", Path: "http://first.example/", Closable: true}
	second := state.PaneTab{Kind: state.PaneBrowser, Title: "Second", Path: "http://second.example/", Closable: true}
	first.ID = r.st.OpenPaneTab(threadA, "", first)
	leaf, _, _ := browserPaneTab(r.st, threadA)
	firstPane := r.paneRig(t, first, leaf)
	second.ID = r.st.OpenPaneTab(threadA, leaf, second)
	secondPane := r.paneRig(t, second, leaf)
	if err := secondPane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	if err := firstPane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	tt, _ := r.chatRig(t)
	if !tt.HasText("FakePage: http://first.example/") || tt.HasText("FakePage: http://second.example/") {
		t.Fatalf("the float doesn't show the page popped out last; rendered %q", tt.Texts())
	}
}

// TestWarmHostSkipsPageOnScreen: a screenshot's warm-up never places a
// page a pane of the routed thread shows: a second placement would take
// the page from its pane and lay it out at the warm-up's size.
func TestWarmHostSkipsPageOnScreen(t *testing.T) {
	loop := &uiLoop{work: make(chan func(), 64)}
	r := newBrowserRig(t, loop.onView)
	r.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadA})
	ctx := browsermcp.WithThread(context.Background(), threadA)
	call := func(tool string, args map[string]any) func() (browsermcp.Reply, error) {
		raw, _ := json.Marshal(args)
		return func() (browsermcp.Reply, error) { return r.ab.Call(ctx, tool, raw) }
	}
	host := ui.NewTester(func() { r.mgr.RenderBrowserHost(r.st) }, 1000, 700)
	t.Cleanup(host.Close)
	if _, err := loop.run(t, host, call("browser_navigate", map[string]any{"url": "http://localhost:3000"})); err != nil {
		t.Fatal(err)
	}
	leaf, tab, _ := browserPaneTab(r.st, threadA)
	if pane := r.paneRig(t, tab, leaf); !pane.HasText("FakePage: http://localhost:3000") {
		t.Fatalf("the pane doesn't show the page; rendered %q", pane.Texts())
	}
	p := r.page(0)
	p.mu.Lock()
	p.notLaidOut = true
	before := p.shows
	p.mu.Unlock()

	_, _ = loop.run(t, host, call("browser_screenshot", map[string]any{}))
	p.mu.Lock()
	after := p.shows
	p.mu.Unlock()
	if after != before {
		t.Fatalf("the warm host placed a page its pane shows (%d -> %d shows)", before, after)
	}
}

// TestSelectRaisesDetachedTabInFloat: with the agent's leased tab's pane
// closed and a user page popped out after, browser_tabs select on the
// agent's tab brings its page to the float.
func TestSelectRaisesDetachedTabInFloat(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "new", "url": "http://agent.example/"})
	leaf, _, _ := browserPaneTab(r.st, threadA)
	user := state.PaneTab{Kind: state.PaneBrowser, Title: "User page", Path: "http://user.example/", Closable: true}
	user.ID = r.st.OpenPaneTab(threadA, leaf, user)
	pane := r.paneRig(t, user, leaf)
	if !pane.HasText("FakePage: http://user.example/") {
		t.Fatalf("the user's page never showed in its pane; rendered %q", pane.Texts())
	}
	r.closeBrowserPane(t, threadA) // the agent's tab, first in the pane
	if err := pane.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := browserPaneTab(r.st, threadA); ok {
		t.Fatal("a browser tab stayed in a pane")
	}
	if tt, _ := r.chatRig(t); !tt.HasText("FakePage: http://user.example/") {
		t.Fatalf("the float doesn't show the popped-out page; rendered %q", tt.Texts())
	}
	r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "select", "tab": 1})
	if tt, _ := r.chatRig(t); !tt.HasText("FakePage: http://agent.example/") {
		t.Fatalf("select left the agent's tab behind the float; rendered %q", tt.Texts())
	}
}
