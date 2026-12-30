package panes_test

import (
	"errors"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type fakeBrowsePage struct {
	mu           sync.Mutex
	url          string
	title        string
	history      []string
	historyIdx   int
	loading      bool
	closed       bool
	events       browse.Events
	typedText    string
	submitted    bool
	selectedVal  string
	selectedLbl  string
	clickedRef   string
	onClick      func()
	lastScroll   string
	waitChecks   int
	waitReadyAt  int
	pngBytes     []byte
	openPopupURL string
	// notLaidOut makes CapturePage fail as a page never shown does, until
	// Show places it once.
	notLaidOut bool
	shows      int
	captures   int
	// clicks counts pointer clicks the shown page took.
	clicks int
	// shown is the address the shown page reads, as a web view shows the
	// page it loads; made as the page first shows.
	shown *ui.Signal[string]
	// zoom is the last zoom factor set (browse.Zoomer), 0 for none;
	// zooms counts the calls.
	zoom  float64
	zooms int
}

func (f *fakeBrowsePage) SetZoomFactor(z float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.zoom = z
	f.zooms++
}

// zoomed is the page's zoom, 1 when none was set, and the calls made.
func (f *fakeBrowsePage) zoomed() (float64, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.zoom == 0 {
		return 1, f.zooms
	}
	return f.zoom, f.zooms
}

func newFakeBrowsePage(initialURL string, events browse.Events) *fakeBrowsePage {
	return &fakeBrowsePage{
		url:         initialURL,
		title:       "Fake " + initialURL,
		history:     []string{initialURL},
		historyIdx:  0,
		events:      events,
		waitReadyAt: 2,
		pngBytes:    []byte("\x89PNG\r\n\x1a\nfake-png-payload"),
	}
}

func (f *fakeBrowsePage) LoadURL(u string) error {
	f.mu.Lock()
	f.url = u
	f.showURLLocked()
	f.title = "Fake " + u
	if f.historyIdx+1 < len(f.history) {
		f.history = append([]string(nil), f.history[:f.historyIdx+1]...)
	}
	f.history = append(f.history, u)
	f.historyIdx = len(f.history) - 1
	ev := f.events
	title := f.title
	f.mu.Unlock()
	if ev.Navigated != nil {
		ev.Navigated(u)
	}
	if ev.Titled != nil {
		ev.Titled(title)
	}
	return nil
}

func (f *fakeBrowsePage) LoadHTML(string) {}
func (f *fakeBrowsePage) Reload()         {}
func (f *fakeBrowsePage) Stop() {
	f.mu.Lock()
	f.loading = false
	f.mu.Unlock()
}

func (f *fakeBrowsePage) GoBack() {
	f.mu.Lock()
	if f.historyIdx > 0 {
		f.historyIdx--
		f.url = f.history[f.historyIdx]
		f.showURLLocked()
		f.title = "Fake " + f.url
	}
	u, title, ev := f.url, f.title, f.events
	f.mu.Unlock()
	if ev.Navigated != nil {
		ev.Navigated(u)
	}
	if ev.Titled != nil {
		ev.Titled(title)
	}
}

func (f *fakeBrowsePage) GoForward() {
	f.mu.Lock()
	if f.historyIdx+1 < len(f.history) {
		f.historyIdx++
		f.url = f.history[f.historyIdx]
		f.showURLLocked()
		f.title = "Fake " + f.url
	}
	u, title, ev := f.url, f.title, f.events
	f.mu.Unlock()
	if ev.Navigated != nil {
		ev.Navigated(u)
	}
	if ev.Titled != nil {
		ev.Titled(title)
	}
}

func (f *fakeBrowsePage) CanGoBack() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.historyIdx > 0
}

func (f *fakeBrowsePage) CanGoForward() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.historyIdx+1 < len(f.history)
}

func (f *fakeBrowsePage) IsLoading() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loading
}

func (f *fakeBrowsePage) Show() ui.Element {
	f.mu.Lock()
	f.shows++
	f.notLaidOut = false
	if f.shown == nil {
		f.shown = ui.NewSignal(f.url)
	}
	shown := f.shown
	f.mu.Unlock()
	return ui.Column().OnClick(func() {
		f.mu.Lock()
		f.clicks++
		f.mu.Unlock()
	}).Children(func() {
		ui.Text(func() string { return "FakePage: " + shown.Get() })
	})
}

// showURLLocked has the shown page read the address it is at. Under f.mu.
func (f *fakeBrowsePage) showURLLocked() {
	if f.shown != nil {
		f.shown.Set(f.url)
	}
}

func (f *fakeBrowsePage) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func (f *fakeBrowsePage) CapturePage(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captures++
	if f.notLaidOut {
		return nil, browse.ErrNotLaidOut
	}
	return append([]byte(nil), f.pngBytes...), nil
}

func parseWebtargetArgs(js string) (map[string]any, error) {
	const prefix = "const args = "
	idx := strings.Index(js, prefix)
	if idx < 0 {
		return nil, fmt.Errorf("missing args prefix")
	}
	rest := js[idx+len(prefix):]
	end := strings.Index(rest, ";\n")
	if end < 0 {
		return nil, fmt.Errorf("missing args terminator")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(rest[:end]), &args); err != nil {
		return nil, err
	}
	return args, nil
}

func (f *fakeBrowsePage) EvalContext(_ context.Context, js string) (any, error) {
	f.mu.Lock()
	at := f.url
	f.mu.Unlock()
	if strings.Contains(js, "location.protocol") && !strings.HasPrefix(at, "http") {
		return nil, errors.New("The page isn't at an http or https address, so tools can't use it.")
	}
	if strings.HasSuffix(js, "return true;") {
		return true, nil
	}
	args, err := parseWebtargetArgs(js)
	if err != nil {
		return nil, err
	}
	op, _ := args["op"].(string)

	f.mu.Lock()
	defer f.mu.Unlock()

	switch op {
	case "snapshot":
		epochF, _ := args["epoch"].(float64)
		epoch := uint64(epochF)
		r1 := fmt.Sprintf("s%de1", epoch)
		r2 := fmt.Sprintf("s%de2", epoch)
		r3 := fmt.Sprintf("s%de3", epoch)
		text := fmt.Sprintf(
			"- button \"Submit\" [ref=%s]\n- textbox \"Email\" [ref=%s]\n- combobox \"Plan\" [ref=%s]",
			r1, r2, r3,
		)
		if f.typedText != "" {
			text += fmt.Sprintf("\n- status \"typed=%s submit=%v\"", f.typedText, f.submitted)
		}
		if f.selectedVal != "" || f.selectedLbl != "" {
			text += fmt.Sprintf("\n- status \"selected=%s/%s\"", f.selectedVal, f.selectedLbl)
		}
		if f.lastScroll != "" {
			text += fmt.Sprintf("\n- status \"scroll=%s\"", f.lastScroll)
		}
		return map[string]any{
			"epoch":     epoch,
			"url":       f.url,
			"title":     f.title,
			"refs":      3,
			"truncated": false,
			"text":      text,
			"elements": []map[string]any{
				{"ref": r1, "role": "button", "name": "Submit"},
				{"ref": r2, "role": "textbox", "name": "Email"},
				{"ref": r3, "role": "combobox", "name": "Plan"},
			},
		}, nil

	case "act":
		action, _ := args["action"].(string)
		ref, _ := args["ref"].(string)
		switch action {
		case "click":
			f.clickedRef = ref
			if hook := f.onClick; hook != nil {
				f.onClick = nil
				f.mu.Unlock()
				hook()
				f.mu.Lock()
			}
			if popup := f.openPopupURL; popup != "" {
				f.openPopupURL = ""
				ev := f.events
				f.mu.Unlock()
				if ev.Opened != nil {
					ev.Opened(popup)
				}
				f.mu.Lock()
			}
		case "type":
			f.typedText, _ = args["text"].(string)
			f.submitted, _ = args["submit"].(bool)
		case "select":
			if v, ok := args["value"].(string); ok {
				f.selectedVal = v
			}
			if l, ok := args["label"].(string); ok {
				f.selectedLbl = l
			}
		default:
			return nil, fmt.Errorf("unknown action %q", action)
		}
		return map[string]any{"done": true}, nil

	case "scroll":
		dir, _ := args["direction"].(string)
		amt, _ := args["amount"].(float64)
		f.lastScroll = fmt.Sprintf("%s:%d", dir, int(amt))
		return map[string]any{"done": true}, nil

	case "wait_check":
		f.waitChecks++
		matched := f.waitChecks >= f.waitReadyAt
		return map[string]any{"matched": matched}, nil
	}

	return nil, fmt.Errorf("unexpected webtarget op %q", op)
}

func extractRef(t *testing.T, snapshotText, roleName string) string {
	t.Helper()
	re := regexp.MustCompile(regexp.QuoteMeta(roleName) + ` \[ref=(s\d+e\d+)\]`)
	m := re.FindStringSubmatch(snapshotText)
	if m == nil {
		t.Fatalf("could not find ref for %q in snapshot:\n%s", roleName, snapshotText)
	}
	return m[1]
}

func callBrowserTool(t *testing.T, ab *panes.AgentBrowser, ctx context.Context, tool string, args map[string]any) (browsermcp.Reply, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal %s args: %v", tool, err)
	}
	return ab.Call(ctx, tool, raw)
}

func TestAgentBrowser_AllToolsAndTabLeasing(t *testing.T) {
	st := state.NewAppState(nil)
	mgr := panes.NewManager()
	defer mgr.Close()

	var (
		pagesMu sync.Mutex
		pages   []*fakeBrowsePage
	)
	mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
		p := newFakeBrowsePage(u, events)
		pagesMu.Lock()
		pages = append(pages, p)
		pagesMu.Unlock()
		return p, nil
	})

	ab := mgr.AgentBrowser(st)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ab.SetClock(func() time.Time { return now })
	ab.SetTimings(0, 2*time.Second, 5*time.Minute)

	ctxA := browsermcp.WithThread(context.Background(), "thread-alpha-1111")
	ctxB := browsermcp.WithThread(context.Background(), "thread-beta-2222")

	// 1. browser_tabs list on empty browser.
	rep, err := callBrowserTool(t, ab, ctxA, "browser_tabs", map[string]any{"action": "list"})
	if err != nil || !strings.Contains(rep.Text, "No tabs are open.") {
		t.Fatalf("browser_tabs list (empty) = (%q, %v)", rep.Text, err)
	}

	// 2. browser_navigate opens tab 1, leases it to thread A, and returns snapshot.
	rep, err = callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	if err != nil {
		t.Fatalf("browser_navigate: %v", err)
	}
	if !strings.Contains(rep.Text, "Tab 1:") || !strings.Contains(rep.Text, "http://localhost:3000") {
		t.Fatalf("unexpected navigate snapshot:\n%s", rep.Text)
	}

	// Navigate again in tab 1 -> history grows so back/forward work.
	rep, err = callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"url": "http://localhost:3000/dashboard"})
	if err != nil || !strings.Contains(rep.Text, "http://localhost:3000/dashboard") {
		t.Fatalf("browser_navigate #2 = (%q, %v)", rep.Text, err)
	}
	rep, err = callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"action": "back"})
	if err != nil || !strings.Contains(rep.Text, "http://localhost:3000\n") {
		t.Fatalf("browser_navigate back = (%q, %v)", rep.Text, err)
	}
	rep, err = callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"action": "forward"})
	if err != nil || !strings.Contains(rep.Text, "http://localhost:3000/dashboard") {
		t.Fatalf("browser_navigate forward = (%q, %v)", rep.Text, err)
	}
	rep, err = callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"action": "reload"})
	if err != nil || !strings.Contains(rep.Text, "http://localhost:3000/dashboard") {
		t.Fatalf("browser_navigate reload = (%q, %v)", rep.Text, err)
	}

	// 3. browser_snapshot
	snapRep, err := callBrowserTool(t, ab, ctxA, "browser_snapshot", map[string]any{"full": true})
	if err != nil {
		t.Fatalf("browser_snapshot: %v", err)
	}
	submitRef := extractRef(t, snapRep.Text, `button "Submit"`)

	// 4. browser_click (including window.open popup notification!)
	pagesMu.Lock()
	pages[0].mu.Lock()
	pages[0].openPopupURL = "https://docs.example.com/popup"
	pages[0].mu.Unlock()
	pagesMu.Unlock()

	clickRep, err := callBrowserTool(t, ab, ctxA, "browser_click", map[string]any{"ref": submitRef})
	if err != nil {
		t.Fatalf("browser_click: %v", err)
	}
	if !strings.Contains(clickRep.Text, "The page opened tab 2 at https://docs.example.com/popup.") {
		t.Fatalf("expected popup tab notice in click reply, got:\n%s", clickRep.Text)
	}

	// 5. browser_type (uses fresh ref from clickRep!)
	emailRef := extractRef(t, clickRep.Text, `textbox "Email"`)
	typeRep, err := callBrowserTool(t, ab, ctxA, "browser_type", map[string]any{
		"ref":    emailRef,
		"text":   "alice@nova.local",
		"submit": true,
	})
	if err != nil || !strings.Contains(typeRep.Text, "typed=alice@nova.local submit=true") {
		t.Fatalf("browser_type = (%q, %v)", typeRep.Text, err)
	}

	// 6. browser_select
	planRef := extractRef(t, typeRep.Text, `combobox "Plan"`)
	selRep, err := callBrowserTool(t, ab, ctxA, "browser_select", map[string]any{
		"ref":   planRef,
		"value": "pro",
	})
	if err != nil || !strings.Contains(selRep.Text, "selected=pro/") {
		t.Fatalf("browser_select = (%q, %v)", selRep.Text, err)
	}

	// 7. browser_scroll
	scrollRep, err := callBrowserTool(t, ab, ctxA, "browser_scroll", map[string]any{
		"direction": "down",
		"amount":    500,
	})
	if err != nil || !strings.Contains(scrollRep.Text, "scroll=down:500") {
		t.Fatalf("browser_scroll = (%q, %v)", scrollRep.Text, err)
	}

	// 8. browser_wait_for (passes on 2nd poll)
	waitRep, err := callBrowserTool(t, ab, ctxA, "browser_wait_for", map[string]any{
		"text":       "Submit",
		"timeout_ms": 2000,
	})
	if err != nil || !strings.Contains(waitRep.Text, "Tab 1:") {
		t.Fatalf("browser_wait_for = (%q, %v)", waitRep.Text, err)
	}

	// 9. browser_screenshot
	shotRep, err := callBrowserTool(t, ab, ctxA, "browser_screenshot", map[string]any{})
	if err != nil {
		t.Fatalf("browser_screenshot: %v", err)
	}
	if shotRep.MimeType != "image/png" || len(shotRep.Image) == 0 || !strings.Contains(shotRep.Text, "Screenshot of tab 1") {
		t.Fatalf("unexpected screenshot reply: text=%q mime=%q len=%d", shotRep.Text, shotRep.MimeType, len(shotRep.Image))
	}

	// 10. Per-thread tab scoping: thread B can't reach thread A's tab 1 by id.
	tab1 := 1
	if _, err := callBrowserTool(t, ab, ctxB, "browser_snapshot", map[string]any{"tab": tab1}); err == nil || !strings.Contains(err.Error(), "belongs to another thread") {
		t.Fatalf("expected thread B refused tab 1, got err=%v", err)
	}
	if _, err := callBrowserTool(t, ab, ctxB, "browser_tabs", map[string]any{"action": "close", "tab": tab1}); err == nil || !strings.Contains(err.Error(), "belongs to another thread") {
		t.Fatalf("expected thread B refused closing tab 1, got err=%v", err)
	}
	// Thread B calling browser_tabs new opens tab 3 leased to thread B.
	newBRep, err := callBrowserTool(t, ab, ctxB, "browser_tabs", map[string]any{"action": "new", "url": "https://example.org"})
	if err != nil || !strings.Contains(newBRep.Text, "Tab 3:") {
		t.Fatalf("thread B browser_tabs new = (%q, %v)", newBRep.Text, err)
	}
	// Thread A calling browser_snapshot with no tab still gets its own tab 1 even though tab 3 is now active!
	snapA2, err := callBrowserTool(t, ab, ctxA, "browser_snapshot", map[string]any{})
	if err != nil || !strings.Contains(snapA2.Text, "Tab 1:") {
		t.Fatalf("expected thread A to keep its own tab 1 when tab 3 is leased by B, got (%q, %v)", snapA2.Text, err)
	}

	// List from Thread A shows its own leased tab 1, and not thread B's tab 3.
	listA, err := callBrowserTool(t, ab, ctxA, "browser_tabs", map[string]any{"action": "list"})
	if err != nil || !strings.Contains(listA.Text, "tab 1:") || !strings.Contains(listA.Text, "[leased]") || strings.Contains(listA.Text, "tab 3:") {
		t.Fatalf("unexpected browser_tabs list from A:\n%s (err=%v)", listA.Text, err)
	}

	// Released, tab 1 is still thread A's: B stays refused, and A closes it.
	if _, err := callBrowserTool(t, ab, ctxA, "browser_tabs", map[string]any{"action": "release", "tab": tab1}); err != nil {
		t.Fatalf("browser_tabs release: %v", err)
	}
	if _, err := callBrowserTool(t, ab, ctxB, "browser_tabs", map[string]any{"action": "select", "tab": tab1}); err == nil {
		t.Fatal("thread B selected thread A's released tab 1")
	}
	if _, err := callBrowserTool(t, ab, ctxA, "browser_tabs", map[string]any{"action": "close", "tab": tab1}); err != nil {
		t.Fatalf("thread A close tab 1: %v", err)
	}
	pagesMu.Lock()
	closed1 := pages[0].closed
	pagesMu.Unlock()
	if !closed1 {
		t.Fatal("expected fakeBrowsePage.Close() called when tab 1 closed")
	}

	// Render PaneBrowser with browse.Opener wired to confirm Show(c) renders cleanly in MyGo Tester.
	layoutB := st.LayoutForThread("thread-beta-2222")
	var bTab state.PaneTab
	if leaf := layoutB.Root.LastLeaf(); leaf != nil {
		for _, pt := range leaf.Tabs {
			if pt.Kind == state.PaneBrowser {
				bTab = pt
				break
			}
		}
	}
	if bTab.ID == "" {
		t.Fatal("expected PaneBrowser tab in thread-beta-2222 layout")
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		mgr.RenderPane(st, "thread-beta-2222", bTab, "side", true)
	}, 1024, 720)
	t.Cleanup(tt.Close)
	tt.Frame()
	if !tt.HasText("FakePage: https://example.org") {
		t.Fatalf("expected PaneBrowser to render browse.Page.Show(c), texts=%q", tt.Texts())
	}
}

func TestAgentBrowser_PagesAndToolsStayOnTheWeb(t *testing.T) {
	st := state.NewAppState(nil)
	mgr := panes.NewManager()
	defer mgr.Close()
	var pages []*fakeBrowsePage
	mgr.SetBrowserOpener(func(u string, events browse.Events) (browse.Page, error) {
		p := newFakeBrowsePage(u, events)
		pages = append(pages, p)
		return p, nil
	})
	ab := mgr.AgentBrowser(st)
	ab.SetTimings(0, 2*time.Second, 5*time.Minute)
	ctxA := browsermcp.WithThread(context.Background(), "thread-a")
	ctxB := browsermcp.WithThread(context.Background(), "thread-b")

	rep, err := callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"url": "http://localhost:3000"})
	if err != nil {
		t.Fatal(err)
	}
	// A page asks for a window on a file, while another thread's agent opens a tab.
	pages[0].openPopupURL = "file:///etc/hosts"
	pages[0].onClick = func() {
		if _, err := callBrowserTool(t, ab, ctxB, "browser_navigate", map[string]any{"url": "https://example.com/?token=B"}); err != nil {
			t.Error(err)
		}
	}
	rep, err = callBrowserTool(t, ab, ctxA, "browser_click", map[string]any{"ref": extractRef(t, rep.Text, `button "Submit"`)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rep.Text, "The page opened") || strings.Contains(rep.Text, "token=B") {
		t.Errorf("the click tells of tabs that aren't its page's:\n%s", rep.Text)
	}
	if len(pages) != 2 {
		t.Errorf("the page opened a file: %d pages", len(pages))
	}

	// The page leaves the web by itself, which its tab isn't told of.
	pages[0].mu.Lock()
	pages[0].url = "file:///etc/hosts"
	pages[0].mu.Unlock()
	for tool, args := range map[string]map[string]any{
		"browser_snapshot": {}, "browser_screenshot": {}, "browser_scroll": {"direction": "down"}, "browser_wait_for": {"text": "x"},
	} {
		if rep, err := callBrowserTool(t, ab, ctxA, tool, args); err == nil || !strings.Contains(err.Error(), "http or https") {
			t.Errorf("%s of a file: %q, %v", tool, rep.Text, err)
		}
	}
	if _, err := callBrowserTool(t, ab, ctxA, "browser_navigate", map[string]any{"url": "http://localhost:3000/next"}); err != nil {
		t.Errorf("back to the web: %v", err)
	}
}
