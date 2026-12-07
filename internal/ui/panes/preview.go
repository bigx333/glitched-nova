package panes

import (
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
)

// --- PaneBrowser ---

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type browserTab struct {
	id       int
	key      string
	threadID string
	tabID    string

	page       browse.Page
	pageFailed bool
	failed     bool
	errMsg     string

	title      string
	url        string
	urlInput   string
	loading    bool
	history    []string
	historyIdx int

	omniboxInput ui.Handle
}

func (b *browserTab) closePage() {
	if b.page != nil {
		b.page.Close()
		b.page = nil
	}
	b.loading = false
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
		return
	}
	if b.historyIdx > 0 {
		b.historyIdx--
		b.url = b.history[b.historyIdx]
		b.urlInput = b.url
	}
}

func (b *browserTab) goForward() {
	if b.page != nil {
		b.page.GoForward()
		b.loading = b.page.IsLoading()
		return
	}
	if b.historyIdx+1 < len(b.history) {
		b.historyIdx++
		b.url = b.history[b.historyIdx]
		b.urlInput = b.url
	}
}

func (b *browserTab) stop() {
	if b.page != nil {
		b.page.Stop()
		b.loading = b.page.IsLoading()
	} else {
		b.loading = false
	}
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
	u := normalizeBrowserURL(initialURL)
	if u == "" {
		u = "https://example.com"
	}
	m.nextBrowserTabID++
	s := &browserTab{
		id:         m.nextBrowserTabID,
		key:        key,
		threadID:   threadID,
		tabID:      tabID,
		url:        u,
		urlInput:   u,
		history:    []string{u},
		historyIdx: 0,
	}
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
		u = "https://example.com"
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
	bt := &browserTab{
		id:         id,
		key:        key,
		threadID:   threadID,
		tabID:      tabID,
		url:        u,
		urlInput:   u,
		history:    []string{u},
		historyIdx: 0,
	}
	m.mu.Lock()
	m.browsers[key] = bt
	m.browserOrder = append(m.browserOrder, bt)
	m.activeBrowserID = bt.id
	m.mu.Unlock()
	return bt
}

// showBrowserTab focuses bt's PaneBrowser tab in st so the user sees it.
// Must run on the UI thread.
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
		return
	}
	// If the user previously closed the side pane, reopen the tab in a side leaf.
	st.OpenPaneTab(bt.threadID, "", state.PaneTab{
		ID:         bt.tabID,
		Kind:       state.PaneBrowser,
		Title:      browserTabLabel(bt),
		Icon:       "safari",
		ResourceID: fmt.Sprintf("browser-%d", bt.id),
		Path:       bt.url,
		Closable:   true,
	})
}

// closeBrowserTab closes bt's PaneTab in st and destroys its underlying browse.Page.
// Must run on the UI thread.
func (m *Manager) closeBrowserTab(st *state.AppState, bt *browserTab) {
	if bt == nil {
		return
	}
	if st != nil && bt.threadID != "" {
		l := st.LayoutForThread(bt.threadID)
		if leaf := findLeafContainingTab(l.Root, bt.tabID); leaf != nil {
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

func (m *Manager) isBrowserTabVisible(st *state.AppState, bt *browserTab) bool {
	if st == nil || bt == nil || bt.threadID == "" {
		return true
	}
	l := st.LayoutForThread(bt.threadID)
	leaf := findLeafContainingTab(l.Root, bt.tabID)
	return leaf != nil && leaf.ActiveTabID == bt.tabID
}

func (m *Manager) browserTabNavigated(st *state.AppState, bt *browserTab, u string) {
	if bt == nil || u == "" {
		return
	}
	bt.url = u
	bt.urlInput = u
	bt.failed = false
	bt.errMsg = ""
	bt.recordHistory(u)
	m.syncBrowserPaneTabMeta(st, bt)
}

func (m *Manager) browserTabTitled(st *state.AppState, bt *browserTab, title string) {
	if bt == nil {
		return
	}
	bt.title = strings.TrimSpace(title)
	m.syncBrowserPaneTabMeta(st, bt)
}

func (m *Manager) syncBrowserPaneTabMeta(st *state.AppState, bt *browserTab) {
	if st == nil || bt == nil || bt.threadID == "" {
		return
	}
	l := st.LayoutForThread(bt.threadID)
	leaf := findLeafContainingTab(l.Root, bt.tabID)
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
		},
		Opened: func(u string) {
			if !m.isBrowserTabOpen(bt) {
				return
			}
			if u = normalizeBrowserURL(u); u == "" {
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
		},
	})
	if err != nil {
		bt.pageFailed = true
		bt.errMsg = err.Error()
		return nil
	}
	bt.page = page
	bt.pageFailed = false
	bt.failed = false
	bt.errMsg = ""
	bt.loading = page.IsLoading()
	return page
}

func (m *Manager) navigateBrowserTab(st *state.AppState, bt *browserTab, raw string) {
	u := normalizeBrowserURL(raw)
	if bt == nil || u == "" {
		return
	}
	bt.url = u
	bt.urlInput = u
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
		return
	}
	bt.pageFailed = false
	_ = m.ensureBrowserPage(st, bt)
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
		return
	}
	bt.pageFailed = false
	_ = m.ensureBrowserPage(st, bt)
}

func (m *Manager) renderBrowser(st *state.AppState, threadID string, tab state.PaneTab, _ string, active bool) ui.Element {
	c := ui.Current()
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	br := m.browserTabForPane(threadID, tab.ID, tab.Path)
	if active {
		m.setActiveBrowserID(br.id)
	}
	m.ensureBrowserPage(st, br)

	canBack := br.canGoBack()
	canFwd := br.canGoForward()
	loading := br.isLoading()

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-browser-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))

	root.Children(func() {
		// Omnibox toolbar: Back, Forward, Reload/Stop, URL input, Go, Open External
		paneToolbar("browser-bar-"+key, func() {
			backBtn := paneIconButton("br-back-"+key, "chevron.left", "Back", false)
			if !canBack {
				backBtn.Disabled(true)
			}
			backBtn.OnClick(func() {
				br.goBack()
			})

			fwdBtn := paneIconButton("br-fwd-"+key, "chevron.right", "Forward", false)
			if !canFwd {
				fwdBtn.Disabled(true)
			}
			fwdBtn.OnClick(func() {
				br.goForward()
			})

			if loading {
				paneIconButton("br-stop-"+key, "xmark", "Stop", false).
					OnClick(func() {
						br.stop()
					})
			} else {
				paneIconButton("br-reload-"+key, "arrow.clockwise", "Reload", false).
					OnClick(func() {
						m.reloadBrowserTab(st, br)
					})
			}

			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			inp := theme.Field(c.Key("br-omni-"+key), &br.urlInput, theme.FieldSpec{Size: theme.SizeCompact}).
				Bind(&br.omniboxInput).
				Placeholder("Enter URL (https://...)").
				Grow(1)
			inp.OnSubmit(func() {
				m.navigateBrowserTab(st, br, br.urlInput)
			})

			paneIconButton("br-go-"+key, "arrow.right", "Go", false).OnClick(func() {
				m.navigateBrowserTab(st, br, br.urlInput)
			})

			paneIconButton("br-ext-"+key, "arrow.up.right.square", "Open in System Browser", false).
				OnClick(func() {
					if br.url != "" {
						c.OpenURL(br.url)
					}
				})
		})
		theme.Divider()

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if br.page != nil {
			ui.Column().Key("br-page-"+key).
				Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
				Children(func() {
					br.page.Show().Grow(1).Fill()
				})
		} else {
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
		}
	})

	return root
}

// --- PaneServicePreview (Localhost listening ports strip + embedded WebView) ---

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type servicePreviewState struct {
	webView       *mygo.WebView
	webViewFailed bool
	webViewErr    string

	ports       []protocol.ListeningPort
	activePort  int
	activeURL   string
	lastTabPath string
	manualPort  string
	portInput   ui.Handle
	loading     bool
	loaded      bool
	errMsg      string
}

func (m *Manager) previewStateFor(key string) *servicePreviewState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.previews[key]; ok {
		return s
	}
	s := &servicePreviewState{}
	m.previews[key] = s
	return s
}

// SetServicePorts seeds discovered localhost listening ports for a
// PaneServicePreview tab (useful for tests and instant updates).
func (m *Manager) SetServicePorts(threadID, tabID string, ports []protocol.ListeningPort) {
	ps := m.previewStateFor(paneKey(threadID, tabID))
	ps.ports = ports
	ps.loaded = true
	ps.loading = false
	ps.errMsg = ""
	if ps.activePort == 0 && ps.activeURL == "" && len(ports) > 0 {
		ps.selectPort(ports[0].Port, ports[0].URL)
	}
}

func (ps *servicePreviewState) setDirectURL(u string) {
	u = strings.TrimSpace(u)
	if u == "" || u == ps.activeURL {
		return
	}
	ps.activePort = 0
	ps.activeURL = u
	if ps.webView != nil && !ps.webView.IsDestroyed() {
		_ = ps.webView.Page().LoadURL(ps.activeURL)
	}
}

func (ps *servicePreviewState) selectPort(port int, customURL string) {
	if port <= 0 {
		return
	}
	ps.activePort = port
	if strings.TrimSpace(customURL) != "" {
		ps.activeURL = customURL
	} else {
		ps.activeURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	if ps.webView != nil && !ps.webView.IsDestroyed() {
		_ = ps.webView.Page().LoadURL(ps.activeURL)
	}
}

func (ps *servicePreviewState) ensureWebView(st *state.AppState) {
	if ps.activeURL == "" {
		return
	}
	if ps.webView != nil && !ps.webView.IsDestroyed() {
		return
	}
	if ps.webViewFailed {
		return
	}
	win := st.Window()
	if win == nil {
		return
	}
	wv, err := win.NewWebView(mygo.WebViewOptions{URL: ps.activeURL})
	if err != nil {
		ps.webViewFailed = true
		ps.webViewErr = err.Error()
		return
	}
	ps.webView = wv
}

func (m *Manager) loadListeningPorts(st *state.AppState, ps *servicePreviewState, threadID string) {
	if ps.loading {
		return
	}
	ps.loading = true
	ps.errMsg = ""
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
		m.postUI(st, func() {
			ps.loading = false
			ps.loaded = true
			if loadErr != nil {
				ps.errMsg = loadErr.Error()
				return
			}
			if len(res.Ports) > 0 {
				ps.ports = res.Ports
				if ps.activePort == 0 && ps.activeURL == "" {
					ps.selectPort(res.Ports[0].Port, res.Ports[0].URL)
				}
			}
		})
	}()
}

func (m *Manager) renderServicePreview(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	c := ui.Current()
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	ps := m.previewStateFor(key)

	tabPath := strings.TrimSpace(tab.Path)
	if tabPath == "" && st != nil && st.PreviewURLs != nil && !ps.loaded {
		tabPath = strings.TrimSpace(st.PreviewURLs[threadID])
	}
	if tabPath != "" && tabPath != ps.lastTabPath {
		ps.lastTabPath = tabPath
		if port, err := strconv.Atoi(strings.TrimPrefix(tabPath, ":")); err == nil && port > 0 {
			ps.selectPort(port, "")
		} else if isSupportedPreviewURL(tabPath) {
			ps.setDirectURL(tabPath)
		} else if normalized := state.NormalizeVisualURL(tabPath); isSupportedPreviewURL(normalized) {
			ps.setDirectURL(normalized)
		}
	}

	isFilePreview := strings.HasPrefix(strings.ToLower(ps.activeURL), "file://") || tab.ResourceID == "visual"
	if !ps.loaded && !ps.loading {
		if isFilePreview {
			ps.loaded = true
		} else {
			m.loadListeningPorts(st, ps, threadID)
		}
	}
	ps.ensureWebView(st)

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-preview-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))

	root.Children(func() {
		// Toolbar: visual artifact header OR localhost port input + Refresh/Reload + Open in Browser
		paneToolbar("prev-bar-"+key, func() {
			if isFilePreview {
				theme.Icon("sparkles", theme.IconControl, p.TextMuted)
				titleLabel := strings.TrimSpace(tab.Title)
				if titleLabel == "" || titleLabel == "Preview" {
					titleLabel = ps.activeURL
				}
				if titleLabel == "" {
					titleLabel = "Interactive Visual"
				}
				theme.Label(theme.BodyStrong, titleLabel, p.Text).Grow(1).Shrink(1).SingleLine()

				paneIconButton("prev-refresh-"+key, "arrow.clockwise", "Reload visual", false).
					OnClick(func() {
						if ps.webView != nil && !ps.webView.IsDestroyed() {
							ps.webView.Page().Reload()
						}
					})
			} else {
				theme.Icon("globe", theme.IconControl, p.TextMuted)
				urlLabel := ps.activeURL
				if urlLabel == "" {
					urlLabel = "Localhost Preview"
				}
				theme.Label(theme.Mono, urlLabel, p.Text).Grow(1).Shrink(1).SingleLine()

				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				inp := theme.Field(c.Key("prev-port-in-"+key), &ps.manualPort, theme.FieldSpec{Size: theme.SizeCompact, Mono: true}).
					Bind(&ps.portInput).
					Placeholder("Port (e.g. 3000)").
					Width(120)
				connectManual := func() {
					raw := strings.TrimSpace(strings.TrimPrefix(ps.manualPort, ":"))
					if port, err := strconv.Atoi(raw); err == nil && port > 0 && port <= 65535 {
						ps.selectPort(port, "")
						ps.manualPort = ""
					}
				}
				inp.OnSubmit(connectManual)
				paneIconButton("prev-port-go-"+key, "play", "Open", false).OnClick(connectManual)

				paneIconButton("prev-refresh-"+key, "arrow.clockwise", "Refresh listening ports", false).
					OnClick(func() {
						m.loadListeningPorts(st, ps, threadID)
						if ps.webView != nil && !ps.webView.IsDestroyed() {
							ps.webView.Page().Reload()
						}
					})
			}

			extBtn := paneIconButton("prev-ext-"+key, "arrow.up.right.square", "Open in Browser", false)
			if ps.activeURL == "" {
				extBtn.Disabled(true)
			}
			extBtn.OnClick(func() {
				if ps.activeURL != "" {
					c.OpenURL(ps.activeURL)
				}
			})
		})
		theme.Divider()

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if !isFilePreview {
			// Discovered listening ports strip
			ui.Row().Key("prev-ports-strip-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.Wrap(true), style.NoShrink(true)).
				Children(func() {
					theme.Label(theme.Caption, "Ports", p.TextMuted).Padding(0, theme.Space4)
					if len(ps.ports) == 0 {
						theme.Label(theme.Small, "No listening dev servers detected — enter a port above.", p.TextMuted)
					} else {
						for _, lp := range ps.ports {
							item := lp
							label := fmt.Sprintf(":%d", item.Port)
							if item.Command != "" {
								label = fmt.Sprintf(":%d %s", item.Port, item.Command)
							}
							isSel := ps.activePort == item.Port
							compactButton(fmt.Sprintf("prev-port-%s-%d", key, item.Port), "", label, isSel).
								OnClick(func() {
									ps.selectPort(item.Port, item.URL)
								})
						}
					}
				})
			theme.Divider()
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ps.errMsg != "" {
			// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Background(p.DangerSoft)).Children(func() {
				theme.Label(theme.Small, ps.errMsg, p.DangerInk)
			})
		}

		if ps.activeURL == "" {
			theme.EmptyState("globe", "Service Preview", "Start a local dev server or enter a localhost port to preview it live.", nil)
			return
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ps.webView != nil && !ps.webView.IsDestroyed() {
			ui.WebView(ps.webView).Key("prev-wv-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
		} else {
			sub := fmt.Sprintf("Previewing %s (headless placeholder — mounts native WebView in app window)", ps.activeURL)
			if ps.webViewErr != "" {
				sub = ps.webViewErr
			}
			theme.EmptyState("globe", ps.activeURL, sub, func() {
				paneButton("prev-open-browser-"+key, theme.ButtonSecondary, "arrow.up.right.square", "Open in Browser", false).
					OnClick(func() {
						c.OpenURL(ps.activeURL)
					})
			})
		}
	})

	return root
}

func isSupportedPreviewURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "file://")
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
