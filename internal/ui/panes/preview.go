package panes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// --- PaneBrowser ---

// newBrowserTabURL is the page a new browser tab opens at, given none.
const newBrowserTabURL = "https://example.com"

type browserTab struct {
	id       int
	key      string
	threadID string
	tabID    string

	floatState

	page       browse.Page
	pageFailed bool
	failed     bool
	errMsg     string

	title      string
	url        string
	loading    bool
	history    []string
	historyIdx int

	urlInput     *ui.Signal[string]
	navGen       *ui.Signal[uint64]
	pageGen      *ui.Signal[uint64]
	omniboxInput ui.Element

	annotation
}

func (b *browserTab) bumpNav() {
	if b.navGen != nil {
		b.navGen.Set(b.navGen.Peek() + 1)
	}
}

func (b *browserTab) bumpPage() {
	if b.pageGen != nil {
		b.pageGen.Set(b.pageGen.Peek() + 1)
	}
}

func newBrowserTab(id int, key, threadID, tabID, u string) *browserTab {
	return &browserTab{
		id:         id,
		key:        key,
		threadID:   threadID,
		tabID:      tabID,
		url:        u,
		history:    []string{u},
		historyIdx: 0,
		urlInput:   ui.NewSignal(u),
		navGen:     ui.NewSignal(uint64(0)),
		pageGen:    ui.NewSignal(uint64(0)),
		annotation: newAnnotation(),
	}
}

func (b *browserTab) closePage() {
	b.stopAnnotating(false)
	hadPage := b.page != nil
	if b.page != nil {
		b.page.Close()
		b.page = nil
	}
	b.loading = false
	if hadPage {
		b.bumpPage()
	}
	b.bumpNav()
}

func (b *browserTab) canGoBack() bool {
	if b.page != nil {
		return b.page.CanGoBack()
	}
	return b.historyIdx > 0
}

func (b *browserTab) canGoForward() bool {
	if b.page != nil {
		return b.page.CanGoForward()
	}
	return b.historyIdx >= 0 && b.historyIdx+1 < len(b.history)
}

func (b *browserTab) isLoading() bool {
	if b.page != nil {
		return b.page.IsLoading()
	}
	return b.loading
}

func (b *browserTab) goBack() {
	if b.page != nil {
		b.page.GoBack()
		b.loading = b.page.IsLoading()
		b.bumpNav()
		return
	}
	if b.historyIdx > 0 {
		b.historyIdx--
		b.url = b.history[b.historyIdx]
		b.urlInput.Set(b.url)
		b.bumpNav()
	}
}

func (b *browserTab) goForward() {
	if b.page != nil {
		b.page.GoForward()
		b.loading = b.page.IsLoading()
		b.bumpNav()
		return
	}
	if b.historyIdx+1 < len(b.history) {
		b.historyIdx++
		b.url = b.history[b.historyIdx]
		b.urlInput.Set(b.url)
		b.bumpNav()
	}
}

func (b *browserTab) stop() {
	if b.page != nil {
		b.page.Stop()
		b.loading = b.page.IsLoading()
	} else {
		b.loading = false
	}
	b.bumpNav()
}

func (b *browserTab) recordHistory(u string) {
	if u == "" {
		return
	}
	if b.historyIdx >= 0 && b.historyIdx+1 < len(b.history) {
		b.history = append([]string(nil), b.history[:b.historyIdx+1]...)
	}
	if len(b.history) == 0 || b.history[len(b.history)-1] != u {
		b.history = append(b.history, u)
		b.historyIdx = len(b.history) - 1
	}
}

func browserTabLabel(t *browserTab) string {
	if t == nil {
		return "Browser"
	}
	if s := strings.TrimSpace(t.title); s != "" {
		return s
	}
	if u, err := url.Parse(t.url); err == nil && u.Host != "" {
		return u.Host
	}
	if t.url != "" {
		return t.url
	}
	return "Browser"
}

func (m *Manager) browserTabForPane(threadID, tabID, initialURL string) *browserTab {
	key := paneKey(threadID, tabID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.browsers[key]; ok {
		return s
	}
	// A Browser pane the user opens while the thread's page is detached
	// shows that page, rather than a second one.
	for i := len(m.browserOrder) - 1; i >= 0; i-- {
		if s := m.browserOrder[i]; s.threadID == threadID && s.detached && s.page != nil {
			delete(m.browsers, s.key)
			s.key, s.tabID, s.detached, s.userFloat, s.floatOpened = key, tabID, false, false, false
			m.browsers[key] = s
			return s
		}
	}
	u := normalizeBrowserURL(initialURL)
	if u == "" {
		u = newBrowserTabURL
	}
	m.nextBrowserTabID++
	s := newBrowserTab(m.nextBrowserTabID, key, threadID, tabID, u)
	m.browsers[key] = s
	m.browserOrder = append(m.browserOrder, s)
	if m.activeBrowserID == 0 {
		m.activeBrowserID = s.id
	}
	return s
}

func (m *Manager) setActiveBrowserID(id int) {
	m.mu.Lock()
	m.activeBrowserID = id
	m.mu.Unlock()
}

func (m *Manager) browserTabsSnapshot() (tabs []*browserTab, activeID int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tabs = slices.Clone(m.browserOrder)
	activeID = m.activeBrowserID
	return tabs, activeID
}

func (m *Manager) activeBrowserTab() *browserTab {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.browserOrder) == 0 {
		return nil
	}
	for _, t := range m.browserOrder {
		if t.id == m.activeBrowserID {
			return t
		}
	}
	return m.browserOrder[len(m.browserOrder)-1]
}

// openBrowserTab creates a new PaneBrowser tab in st's layout for threadID and
// registers its browserTab with a fresh monotonic integer ID. Must run on the UI thread.
func (m *Manager) openBrowserTab(st *state.AppState, threadID, rawURL string) *browserTab {
	u := normalizeBrowserURL(rawURL)
	if u == "" {
		u = newBrowserTabURL
	}
	m.mu.Lock()
	m.nextBrowserTabID++
	id := m.nextBrowserTabID
	m.mu.Unlock()

	if strings.TrimSpace(threadID) == "" {
		threadID = "default"
	}
	tabTitle := "Browser"
	if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
		tabTitle = parsed.Host
	}
	tabID := fmt.Sprintf("btab-%d", id)
	if st != nil {
		tabID = st.OpenPaneTab(threadID, "", state.PaneTab{
			Kind:       state.PaneBrowser,
			Title:      tabTitle,
			Icon:       "safari",
			ResourceID: fmt.Sprintf("browser-%d", id),
			Path:       u,
			Closable:   true,
		})
	}
	key := paneKey(threadID, tabID)
	bt := newBrowserTab(id, key, threadID, tabID, u)
	m.mu.Lock()
	m.browsers[key] = bt
	m.browserOrder = append(m.browserOrder, bt)
	m.activeBrowserID = bt.id
	m.mu.Unlock()
	return bt
}

// showBrowserTab makes bt the shown tab and focuses its pane tab, if it has
// one. It never reopens a pane the user closed: the floating browser shows
// such a tab. Must run on the UI thread.
func (m *Manager) showBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil {
		return
	}
	m.setActiveBrowserID(bt.id)
	if st == nil || bt.threadID == "" {
		return
	}
	l := st.LayoutForThread(bt.threadID)
	if leaf := findLeafContainingTab(l.Root, bt.tabID); leaf != nil {
		st.FocusPaneTab(bt.threadID, leaf.ID, bt.tabID)
	}
}

// dockBrowserTab puts bt back in a pane of its thread, the pane tab it had,
// and focuses it. Must run on the UI thread.
func (m *Manager) dockBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil {
		return
	}
	bt.floatClosed, bt.userFloat, bt.floatOpened = false, false, false
	m.setActiveBrowserID(bt.id)
	defer m.bumpFloat()
	if st == nil || bt.threadID == "" {
		return
	}
	l := st.LayoutForThread(bt.threadID)
	if leaf := findLeafContainingTab(l.Root, bt.tabID); leaf != nil {
		st.FocusPaneTab(bt.threadID, leaf.ID, bt.tabID)
		l.ExpandedPaneID = ""
		return
	}
	st.OpenPaneTab(bt.threadID, "", state.PaneTab{
		ID:         bt.tabID,
		Kind:       state.PaneBrowser,
		Title:      browserTabLabel(bt),
		Icon:       "safari",
		ResourceID: fmt.Sprintf("browser-%d", bt.id),
		Path:       bt.url,
		Closable:   true,
	})
	bt.detached = false
}

// popOutBrowserTab moves bt's page out of its pane into its thread's
// floating browser, the same page, unreloaded: Dock to pane in reverse.
// A tab with no page yet, which a float can't show, or whose pane tab
// won't close, stays in its pane. Must run on the UI thread.
func (m *Manager) popOutBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil || bt.page == nil {
		return
	}
	// Floated before its pane tab closes, so the prune that follows keeps
	// its page.
	was := [3]bool{bt.userFloat, bt.floatOpened, bt.floatClosed}
	bt.userFloat, bt.floatOpened, bt.floatClosed = true, true, false
	if st != nil && bt.threadID != "" {
		l := st.LayoutForThread(bt.threadID)
		if leaf := findLeafContainingTab(l.Root, bt.tabID); leaf != nil && !st.ClosePaneTab(bt.threadID, leaf.ID, bt.tabID) {
			bt.userFloat, bt.floatOpened, bt.floatClosed = was[0], was[1], was[2]
			return
		}
	}
	// The float has no annotation popover and scales the page.
	bt.stopAnnotating(true)
	m.dropKey(bt.key, false)
	m.setActiveBrowserID(bt.id)
	m.raiseFloat(bt)
	m.bumpFloat()
}

// closeBrowserTab closes bt's PaneTab in st and destroys its underlying browse.Page.
// Must run on the UI thread.
func (m *Manager) closeBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil {
		return
	}
	if st != nil && bt.threadID != "" {
		l := st.LayoutForThread(bt.threadID)
		leaf := findLeafContainingTab(l.Root, bt.tabID)
		if leaf == nil {
			leaf = findLeafContainingTab(l.HiddenSide, bt.tabID)
		}
		if leaf != nil {
			st.ClosePaneTab(bt.threadID, leaf.ID, bt.tabID)
		}
	}
	m.closeKey(bt.key)
}

func (m *Manager) isBrowserTabOpen(bt *browserTab) bool {
	if bt == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.browsers[bt.key] == bt
}

// isBrowserTabVisible reports whether bt's thread layout shows its pane
// tab: in a leaf, as its active tab, and not behind another pane expanded.
func (m *Manager) isBrowserTabVisible(st *state.AppState, bt *browserTab) bool {
	if st == nil || bt == nil || bt.threadID == "" {
		return true
	}
	l := st.LayoutForThread(bt.threadID)
	leaf := findLeafContainingTab(l.Root, bt.tabID)
	if leaf == nil || leaf.ActiveTabID != bt.tabID {
		return false
	}
	return l.ExpandedPaneID == "" || l.ExpandedPaneID == leaf.ID
}

func (m *Manager) browserTabNavigated(st *state.AppState, bt *browserTab, u string) {
	if bt == nil || u == "" {
		return
	}
	bt.url = u
	bt.urlInput.Set(u)
	bt.failed = false
	bt.errMsg = ""
	bt.recordHistory(u)
	m.syncBrowserPaneTabMeta(st, bt)
	bt.bumpNav()
}

func (m *Manager) browserTabTitled(st *state.AppState, bt *browserTab, title string) {
	if bt == nil {
		return
	}
	bt.title = strings.TrimSpace(title)
	m.syncBrowserPaneTabMeta(st, bt)
	bt.bumpNav()
}

func (m *Manager) syncBrowserPaneTabMeta(st *state.AppState, bt *browserTab) {
	if st == nil || bt == nil || bt.threadID == "" {
		return
	}
	l := st.LayoutForThread(bt.threadID)
	leaf := findLeafContainingTab(l.Root, bt.tabID)
	if leaf == nil {
		leaf = findLeafContainingTab(l.HiddenSide, bt.tabID)
	}
	if leaf == nil {
		return
	}
	label := browserTabLabel(bt)
	if len(label) > 28 {
		label = label[:27] + "…"
	}
	for i := range leaf.Tabs {
		if leaf.Tabs[i].ID == bt.tabID {
			leaf.Tabs[i].Title = label
			leaf.Tabs[i].Path = bt.url
			st.Touch(state.DomainTiles)
			break
		}
	}
}

func findLeafContainingTab(n *state.TileNode, tabID string) *state.TileNode {
	if n == nil || tabID == "" {
		return nil
	}
	if n.IsSplit {
		if found := findLeafContainingTab(n.First, tabID); found != nil {
			return found
		}
		return findLeafContainingTab(n.Second, tabID)
	}
	for _, t := range n.Tabs {
		if t.ID == tabID {
			return n
		}
	}
	return nil
}

// ensureBrowserPage lazily creates bt's browse.Page via Manager's configured
// browse.Opener. Returns nil when running headless (no opener set) or on error.
// Must run on the UI thread.
func (m *Manager) ensureBrowserPage(st *state.AppState, bt *browserTab) browse.Page {
	if bt == nil {
		return nil
	}
	if bt.page != nil {
		return bt.page
	}
	if bt.pageFailed || bt.url == "" {
		return nil
	}
	opener := m.getBrowserOpener()
	if opener == nil {
		return nil
	}
	page, err := opener(bt.url, browse.Events{
		Navigated: func(u string) {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			bt.stopAnnotating(true)
			m.browserTabNavigated(st, bt, u)
		},
		Titled: func(title string) {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			m.browserTabTitled(st, bt, title)
		},
		Failed: func(u, why string) {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			bt.failed = true
			bt.errMsg = why
			bt.loading = false
			bt.bumpNav()
		},
		Opened: func(u string) {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			// The page names the address, and WebKit lets it name a file.
			if u = normalizeBrowserURL(u); !isWebURL(u) && !strings.EqualFold(u, "about:blank") {
				return
			}
			opened := m.openBrowserTab(st, bt.threadID, u)
			_ = m.ensureBrowserPage(st, opened)
		},
		Changed: func() {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			if bt.page != nil {
				bt.loading = bt.page.IsLoading()
			}
			bt.bumpNav()
		},
	})
	if err != nil {
		bt.pageFailed = true
		bt.errMsg = err.Error()
		bt.bumpNav()
		return nil
	}
	bt.page = page
	bt.pageFailed = false
	bt.failed = false
	bt.errMsg = ""
	bt.loading = page.IsLoading()
	bt.bumpPage()
	bt.bumpNav()
	m.bumpFloat()
	return page
}

func (m *Manager) navigateBrowserTab(st *state.AppState, bt *browserTab, raw string) {
	u := normalizeBrowserURL(raw)
	if bt == nil || u == "" {
		return
	}
	bt.url = u
	bt.urlInput.Set(u)
	bt.failed = false
	bt.errMsg = ""
	bt.recordHistory(u)
	m.syncBrowserPaneTabMeta(st, bt)
	if bt.page != nil {
		if err := bt.page.LoadURL(u); err != nil {
			bt.failed = true
			bt.errMsg = err.Error()
		} else {
			bt.loading = bt.page.IsLoading()
		}
		bt.bumpNav()
		return
	}
	bt.pageFailed = false
	_ = m.ensureBrowserPage(st, bt)
	bt.bumpNav()
}

func (m *Manager) reloadBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil {
		return
	}
	bt.failed = false
	bt.errMsg = ""
	if bt.page != nil {
		bt.page.Reload()
		bt.loading = bt.page.IsLoading()
		bt.bumpNav()
		return
	}
	bt.pageFailed = false
	_ = m.ensureBrowserPage(st, bt)
	bt.bumpNav()
}

func (m *Manager) renderBrowser(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	br := m.browserTabForPane(threadID, tab.ID, tab.Path)
	ui.Watch(activePaneMemo(st, threadID, leafID, active).Get, func(on, _ bool) {
		if on {
			m.setActiveBrowserID(br.id)
		}
	})
	// ensureBrowserPage writes signals, which a view body may not do.
	c.Post(func() { m.ensureBrowserPage(st, br) })

	root := ui.Column().Key("pane-browser-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		// Omnibox toolbar: Back, Forward, Reload/Stop, URL input, Go, Open External
		paneToolbar("browser-bar-"+key, func() {
			paneIconButton("br-back-"+key, "chevron.left", "Back", false).
				Disabled(func() bool {
					_ = br.navGen.Get()
					return !br.canGoBack()
				}).
				OnClick(func() {
					br.goBack()
				})

			paneIconButton("br-fwd-"+key, "chevron.right", "Forward", false).
				Disabled(func() bool {
					_ = br.navGen.Get()
					return !br.canGoForward()
				}).
				OnClick(func() {
					br.goForward()
				})

			ui.Show(func() bool {
				_ = br.navGen.Get()
				return br.isLoading()
			}, func() {
				paneIconButton("br-stop-"+key, "xmark", "Stop", false).
					OnClick(func() {
						br.stop()
					})
			}, func() {
				paneIconButton("br-reload-"+key, "arrow.clockwise", "Reload", false).
					OnClick(func() {
						m.reloadBrowserTab(st, br)
					})
			})

			inp := theme.Field(br.urlInput, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Enter URL (https://...)").
				OnSubmit(func() {
					m.navigateBrowserTab(st, br, br.urlInput.Peek())
				})
			inp.Key("br-omni-"+key).
				Ref(&br.omniboxInput).
				Style(style.Grow(1))

			paneIconButton("br-go-"+key, "arrow.right", "Go", false).OnClick(func() {
				m.navigateBrowserTab(st, br, br.urlInput.Peek())
			})

			m.annotateButton(st, br, key)

			paneIconButton("br-ext-"+key, "arrow.up.right.square", "Open in System Browser", false).
				OnClick(func() {
					if br.url != "" {
						c.OpenURL(br.url)
					}
				})

			paneIconButton("br-popout-"+key, "pip.exit", "Pop out to floating browser", false).
				OnClick(func() {
					m.popOutBrowserTab(st, br)
				})
		})
		theme.Divider()

		// Persistent web page container: only remounts when br.page is created or closed.
		ui.DynamicOn(func() uint64 { return br.pageGen.Get() }, func(_ uint64) {
			if br.page != nil {
				ui.Column().Key("br-page-"+key).Ref(&br.pageBox).
					Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
					Children(func() {
						m.zoomPage(br, 1)
						br.page.Show().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
						m.annotatePopover(st, br, key)
					})
				return
			}
			ui.Dynamic(func() {
				_ = br.navGen.Get()
				subtitle := "Active URL: " + br.url
				if br.errMsg != "" {
					subtitle = br.errMsg
				}
				theme.EmptyState("safari", "Embedded Browser", subtitle, func() {
					paneButton("br-empty-ext-"+key, theme.ButtonSecondary, "arrow.up.right.square", "Open External", false).
						OnClick(func() {
							c.OpenURL(br.url)
						})
				})
			})
		})
	})

	return root
}

// --- PaneServicePreview (Localhost listening ports strip + embedded WebView) ---

type servicePreviewState struct {
	webView       *mygo.WebView
	webViewFailed bool
	webViewReady  *ui.Signal[bool]
	webViewErr    *ui.Signal[string]
	visualToken   string
	visualRT      *visuals.Runtime
	openedURL     string // What webView was last sent to.
	openedOn      string // Whose servers webView was made for, see machine.

	ports       *ui.Signal[[]protocol.ListeningPort]
	activePort  *ui.Signal[int]
	activeURL   *ui.Signal[string]
	portURL     string // The address activePort was chosen by, or "".
	// elsewhere names the machine that the thread's servers run on, if it
	// isn't this one. Their address means this machine here, so their ports
	// are carried over first.
	elsewhere *ui.Signal[string]
	hostID    string          // of that machine
	machine   string          // It, apart from all others whatever they are named, or "" for this one.
	carried   map[int]carried // by the port there
	carryErr  *ui.Signal[string]
	post      func(*state.AppState, func()) // on the UI thread
	closed    bool
	lastTabPath string
	manualPort  *ui.Signal[string]
	portInput   ui.Element
	loading     bool
	loaded      bool
	errMsg      *ui.Signal[string]
}

func (m *Manager) previewStateFor(key string) *servicePreviewState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.previews[key]; ok {
		return s
	}
	s := &servicePreviewState{
		webViewReady: ui.NewSignal(false),
		webViewErr:   ui.NewSignal(""),
		ports:        ui.NewSignalFunc[[]protocol.ListeningPort](nil, nil),
		activePort:   ui.NewSignal(0),
		activeURL:    ui.NewSignal(""),
		elsewhere:    ui.NewSignal(""),
		carryErr:     ui.NewSignal(""),
		post:         func(st *state.AppState, fn func()) { m.postUICtx(nil, st, fn) },
		manualPort:   ui.NewSignal(""),
		errMsg:       ui.NewSignal(""),
	}
	m.previews[key] = s
	return s
}

// SetServicePorts seeds discovered localhost listening ports for a
// PaneServicePreview tab (useful for tests and instant updates).
func (m *Manager) SetServicePorts(threadID, tabID string, ports []protocol.ListeningPort) {
	ps := m.previewStateFor(paneKey(threadID, tabID))
	ps.ports.Set(ports)
	ps.loaded = true
	ps.loading = false
	ps.errMsg.Set("")
	if ps.activePort.Peek() == 0 && ps.activeURL.Peek() == "" && len(ports) > 0 {
		ps.selectPort(nil, ports[0].Port, ports[0].URL)
	}
}

func (ps *servicePreviewState) releaseVisual() {
	if ps == nil {
		return
	}
	if ps.visualToken != "" && ps.visualRT != nil {
		ps.visualRT.ReleaseExternalWebView(ps.visualToken)
	}
	ps.visualToken = ""
	ps.visualRT = nil
}

func (ps *servicePreviewState) bindVisualIfNeeded(st *state.AppState, rawURL string) {
	if ps == nil || ps.webView == nil || ps.webView.IsDestroyed() || st == nil || st.VisualRuntime == nil {
		return
	}
	tok := visuals.ExtractVisualToken(rawURL)
	if tok == "" {
		ps.releaseVisual()
		return
	}
	if ps.visualToken == tok && ps.visualRT == st.VisualRuntime {
		return
	}
	ps.releaseVisual()
	ps.visualToken = tok
	ps.visualRT = st.VisualRuntime
	st.VisualRuntime.BindExternalWebView(tok, visuals.WrapMyGoWebView(ps.webView))
}

func (ps *servicePreviewState) setDirectURL(st *state.AppState, u string) {
	u = strings.TrimSpace(u)
	if u == "" || u == ps.activeURL.Peek() {
		return
	}
	if port := loopbackPort(u); port > 0 && ps.elsewhere.Peek() != "" {
		ps.selectPort(st, port, u)
		return
	}
	ps.activePort.Set(0)
	ps.activeURL.Set(u)
	ps.load(st, u)
}

func (ps *servicePreviewState) dropView() {
	if ps.webView == nil {
		return
	}
	ps.releaseVisual()
	ps.webViewReady.Set(false)
	ps.webView.Destroy()
	ps.webView = nil
}

// load sends the open web view to u. What a page may do and which cookies it
// has are settled as its view is made, so a file or visual never shares one
// with a server, nor one machine with another, whose servers all have the
// address 127.0.0.1 here: ensureWebView then makes another.
func (ps *servicePreviewState) load(st *state.AppState, u string) {
	if ps.webView == nil || ps.webView.IsDestroyed() {
		return
	}
	moved := ps.openedOn != ps.machine
	if u == ps.openedURL && !moved {
		return
	}
	if moved || isVisualSchemeURL(u) || isVisualSchemeURL(ps.openedURL) {
		ps.dropView()
		return
	}
	ps.openedURL = u
	ps.bindVisualIfNeeded(st, u)
	_ = ps.webView.Page().LoadURL(u)
}

// selectPort shows the server at port. customURL is the hub's word, so only a
// server's address counts.
func (ps *servicePreviewState) selectPort(st *state.AppState, port int, customURL string) {
	if port <= 0 {
		return
	}
	ps.activePort.Set(port)
	ps.portURL = customURL
	if ps.elsewhere.Peek() != "" {
		ps.carryOver(st, port, customURL)
		return
	}
	var u string
	if isWebURL(customURL) {
		u = strings.TrimSpace(customURL)
	} else {
		u = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	ps.activeURL.Set(u)
	ps.load(st, u)
}

func (ps *servicePreviewState) ensureWebView(st *state.AppState, untrusted bool) {
	u := ps.activeURL.Peek()
	if u == "" {
		return
	}
	if ps.webView != nil && !ps.webView.IsDestroyed() {
		ps.bindVisualIfNeeded(st, u)
		ps.webViewReady.Set(true)
		return
	}
	if ps.webViewFailed {
		return
	}
	win := st.Window()
	if win == nil {
		return
	}
	opts := mygo.WebViewOptions{URL: u}
	if untrusted || isVisualSchemeURL(u) {
		opts.Page = mygo.PageOptions{Untrusted: true}
	} else if on := ps.machine; on != "" {
		opts.Page.Session = mygo.NewSession(on)
	}
	wv, err := win.NewWebView(opts)
	if err != nil {
		ps.webViewFailed = true
		ps.webViewErr.Set(err.Error())
		return
	}
	ps.webView = wv
	ps.openedURL = u
	ps.openedOn = ps.machine
	ps.bindVisualIfNeeded(st, u)
	ps.webViewReady.Set(true)
}

func (m *Manager) loadListeningPorts(c *ui.Context, st *state.AppState, ps *servicePreviewState, threadID string) {
	if ps.loading {
		return
	}
	ps.loading = true
	ps.errMsg.Set("")
	backend := st.Backend
	worktree := workspaceRootForThread(st, threadID)

	go func() {
		var res protocol.PortsListResult
		var loadErr error
		if backend != nil {
			err := backend.Call(context.Background(), protocol.MethodPortsList, protocol.PortsListParams{
				WorktreePath: worktree,
				ThreadID:     threadID,
			}, &res)
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
			}
		}
		m.postUICtx(c, st, func() {
			ps.loading = false
			ps.loaded = true
			if loadErr != nil {
				ps.errMsg.Set(loadErr.Error())
				return
			}
			ps.ports.Set(res.Ports) // also when the last server has stopped
			if len(res.Ports) > 0 {
				if ps.activePort.Peek() == 0 && ps.activeURL.Peek() == "" {
					ps.selectPort(st, res.Ports[0].Port, res.Ports[0].URL)
				}
			}
		})
	}()
}

func (m *Manager) renderServicePreview(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	ps := m.previewStateFor(key)

	applyTabPath := func(tabPath string) {
		tabPath = strings.TrimSpace(tabPath)
		if tabPath == "" && st != nil && st.PreviewURLs != nil && !ps.loaded {
			tabPath = strings.TrimSpace(st.PreviewURLs[threadID])
		}
		if tabPath != "" && tabPath != ps.lastTabPath {
			ps.lastTabPath = tabPath
			if port, err := strconv.Atoi(strings.TrimPrefix(tabPath, ":")); err == nil && port > 0 {
				ps.selectPort(st, port, "")
			} else if isSupportedPreviewURL(tabPath) {
				ps.setDirectURL(st, tabPath)
			} else if normalized := state.NormalizeVisualURL(tabPath); isSupportedPreviewURL(normalized) {
				ps.setDirectURL(st, normalized)
			}
		}
	}

	isFilePreview := ui.NewMemo(func() bool {
		lower := strings.ToLower(ps.activeURL.Get())
		return strings.HasPrefix(lower, "file://") ||
			strings.HasPrefix(lower, visuals.Scheme+"://") ||
			tab.ResourceID == "visual"
	})

	externalURLFn := func() string {
		u := strings.TrimSpace(ps.activeURL.Get())
		lower := strings.ToLower(u)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "file://") {
			return u
		}
		if st != nil {
			if ext := strings.TrimSpace(st.VisualSidePaneExternalURL(tab.ID)); ext != "" {
				return ext
			}
		}
		return ""
	}

	// Both write signals, which a view body may not do.
	machine := func() string {
		hostID := resolveThreadHostID(st, threadID)
		if st == nil || !(st.IsRemoteHost(hostID) || st.IsRemoteHub()) {
			return ""
		}
		return cmp.Or(st.HostDisplayName(hostID), st.ActiveHubLabel(), "another machine")
	}
	setMachine := func(name string) {
		ps.hostID = resolveThreadHostID(st, threadID)
		ps.elsewhere.Set(name)
		on := ""
		if name != "" {
			on = "preview " + st.ActiveHub.ID + " " + ps.hostID
		}
		if on == ps.machine {
			return
		}
		ps.machine = on
		port := ps.activePort.Peek()
		if port > 0 {
			// The page shown is the other machine's. It goes first: its port
			// here may be taken again at once.
			ps.dropView()
		}
		ps.dropCarried()
		if port > 0 {
			ps.selectPort(st, port, ps.portURL)
		}
	}
	ui.Watch(func() string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return st.ActiveHub.ID + " " + resolveThreadHostID(st, threadID) + " " + machine()
	}, func(_, _ string) { setMachine(machine()) })
	c.Post(func() {
		setMachine(machine())
		applyTabPath(tab.Path)
		if !ps.loaded && !ps.loading {
			if isFilePreview.Peek() {
				ps.loaded = true
			} else {
				m.loadListeningPorts(c, st, ps, threadID)
			}
		}
	})
	ui.Watch(ps.activeURL.Get, func(_, _ string) {
		ps.ensureWebView(st, isFilePreview.Peek())
	})

	root := ui.Column().Key("pane-preview-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		// Toolbar: visual artifact header OR localhost port input + Refresh/Reload + Open in Browser
		paneToolbar("prev-bar-"+key, func() {
			ui.Show(isFilePreview, func() {
				theme.Icon("sparkles", theme.IconControl, style.Palette.TextMuted)
				dynLabel(theme.BodyStrong, func() string {
					titleLabel := strings.TrimSpace(tab.Title)
					if titleLabel == "" || titleLabel == "Preview" {
						titleLabel = ps.activeURL.Get()
					}
					if titleLabel == "" {
						titleLabel = "Interactive Visual"
					}
					return titleLabel
				}, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))

				paneIconButton("prev-copy-"+key, "doc.on.doc", "Copy URL or source", false).
					OnClick(func() {
						if st != nil && st.VisualRuntime != nil {
							if visID := st.VisualSidePaneID(tab.ID); visID != "" {
								ver := 1
								if meta, ok := st.LatestVisualMeta(visID); ok && meta.Version > 0 {
									ver = meta.Version
								}
								if raw, _, errText, ready := st.VisualRuntime.LookupContent(visID, ver, ""); ready && errText == "" && len(raw) > 0 {
									c.WriteClipboard(string(raw))
									st.PushToast(state.ToastInfo, "Copied", "Visual source copied to clipboard")
									return
								}
							}
						}
						target := externalURLFn()
						if target == "" {
							target = ps.activeURL.Peek()
						}
						if target != "" {
							c.WriteClipboard(target)
							if st != nil {
								st.PushToast(state.ToastInfo, "Copied", "Visual URL copied to clipboard")
							}
						}
					})

				paneIconButton("prev-refresh-"+key, "arrow.clockwise", "Reload visual", false).
					OnClick(func() {
						if ps.webView != nil && !ps.webView.IsDestroyed() {
							ps.webView.Page().Reload()
						}
					})
			}, func() {
				theme.Icon("globe", theme.IconControl, style.Palette.TextMuted)
				dynLabel(theme.Mono, func() string {
					urlLabel := ps.activeURL.Get()
					if name := ps.elsewhere.Get(); name != "" && ps.activePort.Get() > 0 {
						return fmt.Sprintf(":%d on %s", ps.activePort.Get(), name)
					}
					if urlLabel == "" {
						return "Localhost Preview"
					}
					return urlLabel
				}, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))

				connectManual := func() {
					raw := strings.TrimSpace(strings.TrimPrefix(ps.manualPort.Peek(), ":"))
					if port, err := strconv.Atoi(raw); err == nil && port > 0 && port <= 65535 {
						ps.selectPort(st, port, "")
						ps.manualPort.Set("")
					}
				}
				inp := theme.Field(ps.manualPort, theme.FieldSpec{Size: theme.SizeCompact, Mono: true}).
					Placeholder("Port (e.g. 3000)").
					OnSubmit(connectManual)
				inp.Key("prev-port-in-"+key).
					Ref(&ps.portInput).
					Style(style.Width(120))
				paneIconButton("prev-port-go-"+key, "play", "Open", false).OnClick(connectManual)

				paneIconButton("prev-refresh-"+key, "arrow.clockwise", "Refresh listening ports", false).
					OnClick(func() {
						m.loadListeningPorts(c, st, ps, threadID)
						if ps.webView != nil && !ps.webView.IsDestroyed() {
							ps.webView.Page().Reload()
						}
					})
			})

			paneIconButton("prev-ext-"+key, "arrow.up.right.square", "Open in Browser", false).
				Disabled(func() bool { return externalURLFn() == "" }).
				OnClick(func() {
					if u := externalURLFn(); u != "" {
						c.OpenURL(u)
					}
				})
		})
		theme.Divider()

		ui.Show(func() bool { return !isFilePreview.Get() }, func() {
			// Discovered listening ports strip
			ui.Row().Key("prev-ports-strip-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.Wrap(true), style.NoShrink(true)).
				Children(func() {
					theme.Label(theme.Caption, "Ports", style.Color{}).Style(style.Padding(0, theme.Space4))
					ui.Dynamic(func() {
						ports := ps.ports.Get()
						activePort := ps.activePort.Get()
						if len(ports) == 0 {
							theme.Label(theme.Small, "No listening dev servers detected — enter a port above.", style.Color{})
							return
						}
						for _, lp := range ports {
							item := lp
							label := fmt.Sprintf(":%d", item.Port)
							if item.Command != "" {
								label = fmt.Sprintf(":%d %s", item.Port, item.Command)
							}
							isSel := activePort == item.Port
							compactButton(fmt.Sprintf("prev-port-%s-%d", key, item.Port), "", label, isSel).
								OnClick(func() {
									ps.selectPort(st, item.Port, item.URL)
								})
						}
					})
				})
			theme.Divider()
		})

		ui.Show(func() bool { return ps.errMsg.Get() != "" }, func() {
			paneErrorBanner(ps.errMsg)
		})

		ui.DynamicOn(ps.activeURL.Get, func(rawURL string) {
			if st == nil || st.VisualRuntime == nil {
				return
			}
			tok := visuals.ExtractTokenFromURL(rawURL)
			if tok == "" {
				return
			}
			visuals.RenderActionConfirmBar("prev-vis-confirm-"+key, st.VisualRuntime.PendingActionFor(tok), func(act *visuals.PendingBridgeAction) {
				st.VisualRuntime.ConfirmPendingAction(tok, act)
			}, func() {
				st.VisualRuntime.DismissPendingAction(tok)
			})
		})

		// Persistent WebView or headless/empty placeholder
		ui.DynamicOn(func() string {
			u := ps.activeURL.Get()
			if name := ps.elsewhere.Get(); name != "" && ps.activePort.Get() > 0 && u == "" {
				return fmt.Sprintf("elsewhere:%d:%s:%s", ps.activePort.Get(), url.QueryEscape(name), ps.carryErr.Get())
			}
			if u == "" {
				return "empty"
			}
			if ps.webViewReady.Get() && ps.webView != nil && !ps.webView.IsDestroyed() {
				return "wv"
			}
			return "placeholder:" + u + "|" + ps.webViewErr.Get()
		}, func(mode string) {
			if mode == "empty" {
				theme.EmptyState("globe", "Service Preview", "Start a local dev server or enter a localhost port to preview it live.", nil)
				return
			}
			if rest, ok := strings.CutPrefix(mode, "elsewhere:"); ok {
				parts := strings.SplitN(rest, ":", 3)
				port, why := parts[0], parts[2]
				name, _ := url.QueryUnescape(parts[1])
				if why == "" {
					theme.EmptyState("globe", "Port "+port+" is on "+name, "Connecting to it…", nil)
					return
				}
				theme.EmptyState("globe", "Can't show port "+port+" on "+name, why, func() {
					paneButton("prev-carry-again-"+key, theme.ButtonSecondary, "arrow.clockwise", "Try Again", false).
						OnClick(func() { ps.selectPort(st, ps.activePort.Peek(), ps.portURL) })
				})
				return
			}
			if mode == "wv" {
				ui.WebView(ps.webView).Key("prev-wv-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
				return
			}
			activeURL := ps.activeURL.Peek()
			sub := fmt.Sprintf("Previewing %s (headless placeholder — mounts native WebView in app window)", activeURL)
			if errStr := ps.webViewErr.Peek(); errStr != "" {
				sub = errStr
			}
			theme.EmptyState("globe", activeURL, sub, func() {
				if ext := externalURLFn(); ext != "" {
					paneButton("prev-open-browser-"+key, theme.ButtonSecondary, "arrow.up.right.square", "Open in Browser", false).
						OnClick(func() {
							c.OpenURL(ext)
						})
				}
			})
		})
	})

	return root
}

func isVisualSchemeURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, visuals.Scheme+"://") || strings.HasPrefix(lower, "file://")
}

func isSupportedPreviewURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "file://") ||
		strings.HasPrefix(lower, visuals.Scheme+"://")
}

func isWebURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func normalizeBrowserURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "file://") ||
		strings.HasPrefix(lower, "about:") {
		return s
	}
	if strings.HasPrefix(s, "localhost") || strings.HasPrefix(s, "127.0.0.1") {
		return "http://" + s
	}
	return "https://" + s
}
