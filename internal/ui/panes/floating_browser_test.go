package panes_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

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
}

func newBrowserRig(t *testing.T, onView func(func())) *browserRig {
	t.Helper()
	r := &browserRig{st: state.NewAppState(nil), mgr: panes.NewManager(), now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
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

func (r *browserRig) floating(t *testing.T, thread string) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, true, ui.Color{})
		ui.Column(c).Fill().Children(func() {
			r.mgr.FloatingBrowser(c, r.st, thread)
		})
	}, 1200, 800)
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
	deadline := time.Now().Add(3 * time.Second)
	for !r.page(0).isClosed() {
		if time.Now().After(deadline) {
			t.Fatal("a detached page outlived its lease with nothing else happening")
		}
		time.Sleep(10 * time.Millisecond)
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
	list := r.mustCall(t, threadA, "browser_tabs", map[string]any{"action": "list"}).Text
	if !strings.Contains(list, "tab 1: ") || !strings.Contains(list, "http://a.example/") || !strings.Contains(list, "tab 2: ") || !strings.Contains(list, "http://b.example/") {
		t.Fatalf("thread B's navigate naming no tab must open its own tab, leaving tab 1 alone:\n%s", list)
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

	host := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, true, ui.Color{})
		r.mgr.RenderBrowserHost(c, r.st)
	}, 800, 600)
	host.Frame()
	if r.page(0).isClosed() {
		t.Fatal("the host closed a live thread's page")
	}
	r.st.Threads[0].Archived = true
	host.Frame()
	if !r.page(0).isClosed() || r.page(1).isClosed() {
		t.Fatal("archiving thread A must close only thread A's pages")
	}
}

// uiLoop runs view work and frames on the test goroutine, as the window
// does, while a tool call runs on another.
type uiLoop struct {
	work chan func()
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
	hostMounted := true
	tt := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, true, ui.Color{})
		if hostMounted {
			r.mgr.RenderBrowserHost(c, r.st)
		}
	}, 800, 600)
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
	hostMounted = false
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
