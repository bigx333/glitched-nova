package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// e2ePage is a browse.Page that, as a WKWebView, can't be captured until
// it has been shown once.
type e2ePage struct {
	mu     sync.Mutex
	url    string
	shown  bool
	closed bool
	events browse.Events
	// at is the address the shown page reads, as a web view shows the page
	// it loads; made as it first shows.
	at *ui.Signal[string]
}

func (p *e2ePage) LoadURL(u string) error {
	p.mu.Lock()
	p.url = u
	if p.at != nil {
		p.at.Set(u)
	}
	ev := p.events
	p.mu.Unlock()
	if ev.Navigated != nil {
		ev.Navigated(u)
	}
	return nil
}
func (p *e2ePage) LoadHTML(string)    {}
func (p *e2ePage) Reload()            {}
func (p *e2ePage) Stop()              {}
func (p *e2ePage) GoBack()            {}
func (p *e2ePage) GoForward()         {}
func (p *e2ePage) CanGoBack() bool    { return false }
func (p *e2ePage) CanGoForward() bool { return false }
func (p *e2ePage) IsLoading() bool    { return false }
func (p *e2ePage) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}
func (p *e2ePage) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}
func (p *e2ePage) Show() ui.Element {
	p.mu.Lock()
	p.shown = true
	if p.at == nil {
		p.at = ui.NewSignal(p.url)
	}
	at := p.at
	p.mu.Unlock()
	return ui.Column().Children(func() { ui.Text(func() string { return "E2EPage " + at.Get() }) })
}
func (p *e2ePage) CapturePage(context.Context) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.shown {
		return nil, browse.ErrNotLaidOut
	}
	return []byte("\x89PNG\r\n\x1a\ne2e"), nil
}

// EvalContext answers webtarget's snapshot script with an empty page.
func (p *e2ePage) EvalContext(_ context.Context, js string) (any, error) {
	if strings.HasSuffix(js, "return true;") {
		return true, nil
	}
	const prefix = "const args = "
	i := strings.Index(js, prefix)
	if i < 0 {
		return nil, fmt.Errorf("no args")
	}
	rest := js[i+len(prefix):]
	var args map[string]any
	if err := json.Unmarshal([]byte(rest[:strings.Index(rest, ";\n")]), &args); err != nil {
		return nil, err
	}
	if args["op"] != "snapshot" {
		return nil, fmt.Errorf("unexpected op %v", args["op"])
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"epoch": args["epoch"], "url": p.url, "title": "E2E", "refs": 0, "truncated": false, "text": "- main", "elements": []any{}}, nil
}

// archivingBackend is a hub that archives what it is asked to.
type archivingBackend struct{ state.BaseBackend }

func (archivingBackend) ArchiveThread(context.Context, string, bool) error { return nil }

// TestFloatingBrowserEndToEnd drives CAP-20 through the app's own wiring:
// the window root (renderGUIRoot), the thread route (buildRouteRenderer),
// agent tool calls, and the user's clicks on the pane tab, the floating
// browser, the settings switch, and the sidebar's Archive.
func TestFloatingBrowserEndToEnd(t *testing.T) {
	const (
		alpha = "thread-alpha-e2e"
		beta  = "thread-beta-e2e"
	)
	st, tt, call, page, browserTab := newBrowserE2E(t, []protocol.Thread{{ID: alpha, Title: "Alpha work"}, {ID: beta, Title: "Beta work"}})
	const alphaPage = "E2EPage http://localhost:3000/"

	st.Navigate(state.Route{Kind: state.RouteThread, ID: alpha})
	tt.Frame()
	if _, err := call(alpha, "browser_navigate", map[string]any{"url": "http://localhost:3000/"}); err != nil {
		t.Fatal(err)
	}
	pane, ok := browserTab(alpha)
	if !ok || !tt.HasText(alphaPage) {
		t.Fatalf("the agent's tab isn't in alpha's pane (ok=%v); texts=%q", ok, tt.Texts())
	}

	// 1+2: the user closes the pane; the page lives on, in the floating browser.
	if err := tt.Click("Close " + pane.Title); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, still := browserTab(alpha); still {
		t.Fatal("the pane tab didn't close")
	}
	if page(0).isClosed() {
		t.Fatal("closing the pane destroyed the leased page")
	}
	if !tt.HasText(alphaPage) {
		t.Fatalf("the floating browser didn't show the detached page; texts=%q", tt.Texts())
	}
	// It leaves the composer and every pane's tab bar clear, at the
	// window's full and least heights, in a top/bottom split either way,
	// and over a composer grown to its tallest by a long draft. Where it
	// has no room left it hides (mayHide), but never covers the composer.
	const composerLabel = "Ask anything, / for commands, @ for context"
	clearOf := func(what string, mayHide bool) {
		t.Helper()
		settle(tt)
		pop, okPop := tt.Find("Floating browser")
		input, okInput := tt.Find(composerLabel)
		if !okInput || !okPop && !mayHide {
			t.Fatalf("%s: popover found=%v, composer found=%v", what, okPop, okInput)
		}
		if !okPop {
			return
		}
		if pop.H < 100 {
			t.Fatalf("%s: the floating browser is %.0f tall", what, pop.H)
		}
		over := pop.X < input.X+input.W && pop.X+pop.W > input.X
		if bottom := pop.Y + pop.H; over && bottom > input.Y && pop.Y < input.Y+input.H {
			t.Fatalf("%s: the floating browser (y %.0f-%.0f) reaches over the composer at y=%.0f", what, pop.Y, bottom, input.Y)
		}
	}
	clearOf("1440x900", false)
	tt.Resize(1440, 600)
	clearOf("1440x600", false)
	layout := st.LayoutForThread(alpha)
	saved := layout.Root
	if saved == nil || !saved.IsSplit {
		t.Fatalf("alpha's layout isn't a chat | side split: %+v", saved)
	}
	chatLeaf, sideLeaf := saved.First, saved.Second
	chatOverSide := &state.TileNode{ID: "split-e2e-col", IsSplit: true, Axis: state.AxisCol, Ratio: 0.5, RatioPct: 50, First: chatLeaf, Second: sideLeaf}
	sideOverChat := &state.TileNode{ID: "split-e2e-col", IsSplit: true, Axis: state.AxisCol, Ratio: 0.5, RatioPct: 50, First: sideLeaf, Second: chatLeaf}
	tt.Resize(1440, 900)
	layout.Root = chatOverSide
	st.Touch(state.DomainTiles)
	clearOf("chat over side", false)
	layout.Root = sideOverChat
	st.Touch(state.DomainTiles)
	clearOf("side over chat", false)

	// A long draft grows the composer to its most lines.
	layout.Root = saved
	st.Touch(state.DomainTiles)
	tt.Frame()
	if err := tt.Click(composerLabel); err != nil {
		t.Fatal(err)
	}
	tt.Type(strings.Repeat("a long draft line that wraps ", 60))
	tt.Frame()
	if input, _ := tt.Find(composerLabel); input.H < 200 {
		t.Fatalf("the long draft didn't grow the composer: %+v", input)
	}
	clearOf("1440x900, tall composer", false)
	tt.Resize(1440, 600)
	clearOf("1440x600, tall composer", true)
	layout.Root = chatOverSide
	st.Touch(state.DomainTiles)
	clearOf("1440x600 chat over side, tall composer", true)
	tt.Resize(1440, 900)
	clearOf("chat over side, tall composer", true)
	layout.Root = sideOverChat
	st.Touch(state.DomainTiles)
	clearOf("side over chat, tall composer", true)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	layout.Root = saved
	st.Touch(state.DomainTiles)
	tt.Frame()

	// The title bar drags it out of the chat, over the sidebar, where it
	// takes the pointer above the sidebar's rows; it stays whole inside a
	// shrinking window, and only what it covers stops taking clicks.
	betaRow, ok := tt.Find("Beta work")
	if !ok {
		t.Fatal("the sidebar has no Beta work row")
	}
	docked, _ := tt.Find("Floating browser")
	grab := ui.Point{X: docked.X + 40, Y: docked.Y + 18}
	to := ui.Point{X: betaRow.X + betaRow.W/2, Y: betaRow.Y + betaRow.H/2}
	tt.Press(ui.Point{X: grab.X, Y: grab.Y}, 0)
	for i := float32(1); i <= 4; i++ {
		tt.MoveTo(ui.Point{X: grab.X + (to.X-grab.X)*i/4, Y: grab.Y + (to.Y-grab.Y)*i/4})
	}
	tt.Release(ui.Point{X: to.X, Y: to.Y})
	tt.Frame()
	free, ok := tt.Find("Floating browser")
	if !ok || free.X > betaRow.X+betaRow.W || free.Y > to.Y {
		t.Fatalf("the float didn't follow the drag over the sidebar: %+v (row %+v)", free, betaRow)
	}
	tt.ClickAt(ui.Point{X: to.X, Y: to.Y})
	tt.Frame()
	if r := st.ActiveRoute(); r.ID != alpha {
		t.Fatalf("a click on the float over the sidebar reached the row under it: route %+v", r)
	}
	// Dropped on the composer, it shows above or beside it (as T3's
	// mini player keeps clear of its composer).
	input, _ := tt.Find(composerLabel)
	grab = ui.Point{X: free.X + 40, Y: free.Y + 18}
	to = ui.Point{X: input.X + input.W/2, Y: input.Y + 10}
	tt.Press(ui.Point{X: grab.X, Y: grab.Y}, 0)
	for i := float32(1); i <= 4; i++ {
		tt.MoveTo(ui.Point{X: grab.X + (to.X-grab.X)*i/4, Y: grab.Y + (to.Y-grab.Y)*i/4})
	}
	tt.Release(ui.Point{X: to.X, Y: to.Y})
	tt.Frame()
	if f, ok := tt.Find("Floating browser"); !ok || f.X < input.X+input.W && f.X+f.W > input.X && f.Y+f.H > input.Y {
		t.Fatalf("dropped on the composer %+v, the float covers it: %+v (found %v)", input, f, ok)
	}
	tt.Resize(900, 600)
	settle(tt)
	if f, ok := tt.Find("Floating browser"); !ok || f.X < 0 || f.Y < 0 || f.X+f.W > 900.5 || f.Y+f.H > 600.5 {
		t.Fatalf("the window shrank to 900x600 and the float left it: %+v (found %v)", f, ok)
	}
	tt.Resize(1440, 900)
	settle(tt)

	// Close hides it until the agent navigates again, or the header's
	// browser toggle shows it, where it was; Dock brings the pane back.
	beforeClose, _ := tt.Find("Floating browser")
	if _, ok := tt.Find("Hide browser"); !ok {
		t.Fatal("the header has no active browser toggle while the float shows")
	}
	if err := tt.Click("Close floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(alphaPage) || page(0).isClosed() {
		t.Fatal("Close must hide the floating browser and keep the page")
	}
	if err := tt.Click("Show browser"); err != nil {
		t.Fatalf("the header offers no way back to the closed float: %v", err)
	}
	tt.Frame()
	if f, ok := tt.Find("Floating browser"); !ok || f != beforeClose || !tt.HasText(alphaPage) {
		t.Fatalf("Show browser brought the float back at %+v (found %v), want %+v with its page", f, ok, beforeClose)
	}
	if err := tt.Click("Hide browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(alphaPage) {
		t.Fatal("Hide browser left the float showing")
	}
	if _, err := call(alpha, "browser_navigate", map[string]any{"url": "http://localhost:3000/"}); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText(alphaPage) {
		t.Fatal("the agent's navigation didn't bring the floating browser back")
	}
	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if docked, ok := browserTab(alpha); !ok || docked.ID != pane.ID || !tt.HasText(alphaPage) {
		t.Fatalf("Dock didn't restore pane tab %q (got %+v, ok=%v)", pane.ID, docked, ok)
	}

	// 5: the setting turns the floating browser off.
	if err := tt.Click("Close " + pane.Title); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if err := tt.Click("Toggle Auto-show floating browser"); err != nil {
		t.Fatal(err)
	}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: alpha})
	tt.Frame()
	if tt.HasText(alphaPage) {
		t.Fatal("the floating browser showed with the setting off")
	}

	// 3: a thread with no tab of its own can't reach alpha's.
	if _, err := call(beta, "browser_snapshot", map[string]any{}); err == nil {
		t.Fatal("beta's call naming no tab reached alpha's tab")
	}

	// 4: beta's tab, never on screen, is still captured: the root host warms it.
	if _, err := call(beta, "browser_navigate", map[string]any{"url": "http://beta.example/"}); err != nil {
		t.Fatal(err)
	}
	if rep, err := call(beta, "browser_screenshot", map[string]any{}); err != nil || len(rep.Image) == 0 {
		t.Fatalf("screenshot of beta's never-shown tab: %v", err)
	}

	// Cleanup: archiving beta from the sidebar closes its detached page.
	st.Navigate(state.Route{Kind: state.RouteThread, ID: beta})
	tt.Frame()
	betaPane, ok := browserTab(beta)
	if !ok {
		t.Fatal("beta has no browser pane")
	}
	if err := tt.Click("Close " + betaPane.Title); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if page(1).isClosed() {
		t.Fatal("closing beta's pane destroyed its leased page")
	}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: alpha})
	tt.Frame()
	st.Backend = archivingBackend{} // a hub that agrees
	if err := tt.RightClick("Beta work"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Archive"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if !page(1).isClosed() || page(0).isClosed() {
		t.Fatalf("archiving beta: beta closed=%v alpha closed=%v; want only beta's", page(1).isClosed(), page(0).isClosed())
	}

	// The hub deleting alpha closes its detached page.
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: alpha})
	if !page(0).isClosed() {
		t.Fatal("deleting alpha kept its page")
	}

	// A hub switch closes every page.
	if _, err := call("thread-gamma-e2e", "browser_tabs", map[string]any{"action": "new", "url": "http://gamma.example/"}); err != nil {
		t.Fatal(err)
	}
	st.ResetForHubSwitch()
	if !page(2).isClosed() {
		t.Fatal("a hub switch kept a page")
	}
}

// settle runs frames while the window asks for them, as it does after a
// layout that moved the chat: the float follows its composer a frame later.
func settle(tt *ui.Tester) {
	tt.Frame()
	for i := 0; i < 8 && tt.FrameRequested(); i++ {
		tt.Frame()
	}
}

// newBrowserE2E is the app's window root and thread routes over threads,
// with fake pages and an agent browser: its calls run the view's work
// between frames, as on the window's thread.
func newBrowserE2E(t *testing.T, threads []protocol.Thread) (
	st *state.AppState,
	tt *ui.Tester,
	call func(thread, tool string, args map[string]any) (browsermcp.Reply, error),
	page func(i int) *e2ePage, // nil past the last opened
	browserTab func(thread string) (state.PaneTab, bool),
) {
	st = state.NewAppState(nil)
	st.Threads = threads
	paneMgr := panes.NewManager()
	t.Cleanup(paneMgr.Close)
	var pagesMu sync.Mutex
	var opened []*e2ePage
	paneMgr.SetBrowserOpener(func(u string, ev browse.Events) (browse.Page, error) {
		p := &e2ePage{url: u, events: ev}
		pagesMu.Lock()
		opened = append(opened, p)
		pagesMu.Unlock()
		return p, nil
	})
	page = func(i int) *e2ePage {
		pagesMu.Lock()
		defer pagesMu.Unlock()
		if i >= len(opened) {
			return nil
		}
		return opened[i]
	}
	bindBrowserLifetimes(st, paneMgr)

	// View work runs here, between frames, as on the window's thread.
	work := make(chan func(), 64)
	ab := panes.NewAgentBrowser(paneMgr, st, func(fn func()) { work <- fn })
	routes := buildRouteRenderer(paneMgr, pages.NewPages())
	var win *ui.Context
	tt = ui.NewTester(func() {
		win = ui.Current()
		renderGUIRoot(st, routes, paneMgr)
	}, 1440, 900)
	call = func(thread, tool string, args map[string]any) (browsermcp.Reply, error) {
		t.Helper()
		raw, _ := json.Marshal(args)
		type result struct {
			rep browsermcp.Reply
			err error
		}
		done := make(chan result, 1)
		go func() {
			rep, err := ab.Call(browsermcp.WithThread(context.Background(), thread), tool, raw)
			done <- result{rep, err}
		}()
		timeout := time.After(15 * time.Second)
		for {
			select {
			case fn := <-work:
				// As win.Update runs it: as a handler, its writes batched.
				win.Post(fn)
				tt.Frame()
			case r := <-done:
				tt.Frame()
				return r.rep, r.err
			case <-timeout:
				t.Fatalf("%s %s never finished", thread, tool)
			}
		}
	}
	browserTab = func(thread string) (state.PaneTab, bool) {
		var walk func(n *state.TileNode) (state.PaneTab, bool)
		walk = func(n *state.TileNode) (state.PaneTab, bool) {
			if n == nil {
				return state.PaneTab{}, false
			}
			if n.IsSplit {
				if pt, ok := walk(n.First); ok {
					return pt, ok
				}
				return walk(n.Second)
			}
			for _, pt := range n.Tabs {
				if pt.Kind == state.PaneBrowser {
					return pt, true
				}
			}
			return state.PaneTab{}, false
		}
		return walk(st.LayoutForThread(thread).Root)
	}
	return st, tt, call, page, browserTab
}

// TestBrowserGlobeAndPopOutEndToEnd drives the user's own ways into the
// floating browser through the app's wiring: the header's "Open browser"
// opens a page for a thread with none in the float, the agent's next call
// uses it, Dock puts it in a pane, and the pane's pop-out puts the same
// page back in the float.
func TestBrowserGlobeAndPopOutEndToEnd(t *testing.T) {
	const delta = "thread-delta-e2e"
	st, tt, call, page, browserTab := newBrowserE2E(t, []protocol.Thread{{ID: delta, Title: "Delta work"}})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: delta})
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("a float shows for a thread with no page")
	}
	if err := tt.Click("Open browser"); err != nil {
		t.Fatalf("the header offers no way to open a browser: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); !ok || !tt.HasText("E2EPage https://example.com") {
		t.Fatalf("Open browser showed no float with the start page; texts=%q", tt.Texts())
	}
	if _, ok := browserTab(delta); ok {
		t.Fatal("Open browser put the page in a pane")
	}
	// It opens in the window's bottom-right corner, over the pane right
	// of the chat; with the chat the only pane, just above its composer.
	f, _ := tt.Find("Floating browser")
	if f.X+f.W != 1440-12 || f.Y+f.H != 900-12 {
		t.Fatalf("the opened float %+v isn't in the 1440x900 window's bottom-right corner", f)
	}
	layout := st.LayoutForThread(delta)
	split := layout.Root
	if split == nil || !split.IsSplit {
		t.Fatalf("delta's layout isn't a chat | side split: %+v", split)
	}
	layout.Root = split.First
	st.Touch(state.DomainTiles)
	settle(tt)
	f, _ = tt.Find("Floating browser")
	input, _ := tt.Find("Ask anything, / for commands, @ for context")
	if above := input.Y - (f.Y + f.H); f.X+f.W != 1440-12 || above < 12 || above > 80 {
		t.Fatalf("with the chat alone the float %+v isn't in the corner just above the composer %+v", f, input)
	}
	layout.Root = split
	st.Touch(state.DomainTiles)
	settle(tt)
	f, _ = tt.Find("Floating browser")
	if _, ok := tt.Find("Hide browser"); !ok {
		t.Fatal("the header's toggle isn't Hide while the opened float shows")
	}
	// Its top edge resizes it, the bottom edge staying put.
	top, ok := tt.Find("Resize floating browser: top edge")
	if !ok {
		t.Fatal("the float has no top resize edge")
	}
	x, y := top.X+top.W/2, top.Y+top.H/2
	tt.Press(ui.Point{X: x, Y: y}, 0)
	for i := float32(1); i <= 4; i++ {
		tt.MoveTo(ui.Point{X: x, Y: y - 30*i})
	}
	tt.Release(ui.Point{X: x, Y: y - 120})
	tt.Frame()
	if g, _ := tt.Find("Floating browser"); g.Y != f.Y-120 || g.H != f.H+120 || g.X != f.X || g.W != f.W {
		t.Fatalf("the top edge dragged by -120 took the float %+v -> %+v", f, g)
	}

	const deltaPage = "E2EPage http://localhost:3000/"
	if _, err := call(delta, "browser_navigate", map[string]any{"url": "http://localhost:3000/"}); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText(deltaPage) || page(0).isClosed() {
		t.Fatalf("the agent's call didn't load the opened float's page; texts=%q", tt.Texts())
	}
	if _, ok := browserTab(delta); ok {
		t.Fatal("the agent's call put the user's float in a pane")
	}

	if err := tt.Click("Dock to pane"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	pane, ok := browserTab(delta)
	if !ok || !tt.HasText(deltaPage) {
		t.Fatalf("Dock put no pane up with the page (ok=%v); texts=%q", ok, tt.Texts())
	}
	if _, ok := tt.Find("Floating browser"); ok {
		t.Fatal("the docked page still floats")
	}
	if _, ok := tt.Find("Browser is in a pane"); !ok {
		t.Fatal("the header's toggle doesn't say a pane shows the page")
	}

	if err := tt.Click("Pop out to floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, still := browserTab(delta); still {
		t.Fatalf("the pane tab %q stayed after pop-out", pane.ID)
	}
	if _, ok := tt.Find("Floating browser"); !ok || !tt.HasText(deltaPage) || page(0).isClosed() {
		t.Fatalf("pop-out didn't float the pane's page; texts=%q", tt.Texts())
	}
	if _, err := call(delta, "browser_snapshot", map[string]any{}); err != nil {
		t.Fatalf("the agent lost the popped-out page: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Floating browser"); !ok {
		t.Fatal("the agent's call hid the popped-out float")
	}
	if page(1) != nil {
		t.Fatal("the user's float made a second page")
	}
}
