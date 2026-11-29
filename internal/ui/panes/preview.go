package panes

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

// --- PaneBrowser ---

type browserPaneState struct {
	webView       *mygo.WebView
	webViewFailed bool
	webViewErr    string

	urlInput     string
	currentURL   string
	history      []string
	historyIdx   int
	omniboxInput ui.Handle
}

func (m *Manager) browserStateFor(key, initialURL string) *browserPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.browsers[key]; ok {
		return s
	}
	u := normalizeBrowserURL(initialURL)
	if u == "" {
		u = "https://example.com"
	}
	s := &browserPaneState{
		urlInput:   u,
		currentURL: u,
		history:    []string{u},
		historyIdx: 0,
	}
	m.browsers[key] = s
	return s
}

func (b *browserPaneState) ensureWebView(st *state.AppState) {
	if b.webView != nil && !b.webView.IsDestroyed() {
		return
	}
	if b.webViewFailed {
		return
	}
	win := st.Window()
	if win == nil {
		// Running headless (e.g. ui.NewTester): use clean placeholder without failing permanently.
		return
	}
	wv, err := win.NewWebView(mygo.WebViewOptions{URL: b.currentURL})
	if err != nil {
		b.webViewFailed = true
		b.webViewErr = err.Error()
		return
	}
	b.webView = wv
}

func (b *browserPaneState) navigate(raw string) {
	u := normalizeBrowserURL(raw)
	if u == "" {
		return
	}
	b.urlInput = u
	b.currentURL = u
	if b.historyIdx >= 0 && b.historyIdx+1 < len(b.history) {
		b.history = append([]string(nil), b.history[:b.historyIdx+1]...)
	}
	if len(b.history) == 0 || b.history[len(b.history)-1] != u {
		b.history = append(b.history, u)
		b.historyIdx = len(b.history) - 1
	}
	if b.webView != nil && !b.webView.IsDestroyed() {
		_ = b.webView.Page().LoadURL(u)
	}
}

func (m *Manager) renderBrowser(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	br := m.browserStateFor(key, tab.Path)
	br.ensureWebView(st)

	canBack := br.historyIdx > 0
	canFwd := br.historyIdx >= 0 && br.historyIdx+1 < len(br.history)
	if br.webView != nil && !br.webView.IsDestroyed() {
		canBack = br.webView.Page().CanGoBack()
		canFwd = br.webView.Page().CanGoForward()
	}

	root := ui.Column(c.Key("pane-browser-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		// Omnibox toolbar: Back, Forward, Reload, URL input, Open External
		paneToolbar(c, "browser-bar-"+key, func() {
			backBtn := theme.IconButton(c.Key("br-back-"+key), "chevron.left", "Back", false)
			if !canBack {
				backBtn.Disabled(true)
			}
			backBtn.OnClick(func() {
				if br.webView != nil && !br.webView.IsDestroyed() {
					br.webView.Page().GoBack()
					return
				}
				if br.historyIdx > 0 {
					br.historyIdx--
					br.currentURL = br.history[br.historyIdx]
					br.urlInput = br.currentURL
				}
			})

			fwdBtn := theme.IconButton(c.Key("br-fwd-"+key), "chevron.right", "Forward", false)
			if !canFwd {
				fwdBtn.Disabled(true)
			}
			fwdBtn.OnClick(func() {
				if br.webView != nil && !br.webView.IsDestroyed() {
					br.webView.Page().GoForward()
					return
				}
				if br.historyIdx+1 < len(br.history) {
					br.historyIdx++
					br.currentURL = br.history[br.historyIdx]
					br.urlInput = br.currentURL
				}
			})

			theme.IconButton(c.Key("br-reload-"+key), "arrow.clockwise", "Reload", false).
				OnClick(func() {
					if br.webView != nil && !br.webView.IsDestroyed() {
						br.webView.Page().Reload()
					}
				})

			inp := ui.TextInput(c.Key("br-omni-"+key), &br.urlInput).
				Bind(&br.omniboxInput).
				Placeholder("Enter URL (https://...)").
				Grow(1)
			inp.OnSubmit(func() {
				br.navigate(br.urlInput)
			})

			compactButton(c, "br-go-"+key, "arrow.right", "Go", false).OnClick(func() {
				br.navigate(br.urlInput)
			})

			theme.IconButton(c.Key("br-ext-"+key), "arrow.up.right.square", "Open in System Browser", false).
				OnClick(func() {
					if br.currentURL != "" {
						c.OpenURL(br.currentURL)
					}
				})
		})
		hairlineH(c, capyStyle(p))

		if br.webView != nil && !br.webView.IsDestroyed() {
			ui.WebView(c.Key("br-wv-"+key), br.webView).Grow(1).Fill()
		} else {
			subtitle := "Active URL: " + br.currentURL
			if br.webViewErr != "" {
				subtitle = br.webViewErr
			}
			theme.EmptyState(c, "safari", "Embedded Browser", subtitle, func() {
				compactButton(c, "br-empty-ext-"+key, "arrow.up.right.square", "Open External", true).
					OnClick(func() {
						c.OpenURL(br.currentURL)
					})
			})
		}
	})

	return root
}

// --- PaneServicePreview (Localhost listening ports strip + embedded WebView) ---

type servicePreviewState struct {
	webView       *mygo.WebView
	webViewFailed bool
	webViewErr    string

	ports       []protocol.ListeningPort
	activePort  int
	activeURL   string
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
	if ps.activePort == 0 && len(ports) > 0 {
		ps.selectPort(ports[0].Port, ports[0].URL)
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
				if ps.activePort == 0 {
					ps.selectPort(res.Ports[0].Port, res.Ports[0].URL)
				}
			}
		})
	}()
}

func (m *Manager) renderServicePreview(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	ps := m.previewStateFor(key)

	if !ps.loaded && !ps.loading {
		if tab.Path != "" {
			if port, err := strconv.Atoi(strings.TrimPrefix(tab.Path, ":")); err == nil && port > 0 {
				ps.selectPort(port, "")
			} else if strings.HasPrefix(tab.Path, "http://") || strings.HasPrefix(tab.Path, "https://") {
				ps.activeURL = tab.Path
			}
		}
		m.loadListeningPorts(st, ps, threadID)
	}
	ps.ensureWebView(st)

	root := ui.Column(c.Key("pane-preview-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		// Toolbar: manual port input + Refresh ports + Reload + Open in Browser
		paneToolbar(c, "prev-bar-"+key, func() {
			theme.Icon(c, "globe", 13, p.Accent)
			urlLabel := ps.activeURL
			if urlLabel == "" {
				urlLabel = "Localhost Preview"
			}
			ui.Text(c, urlLabel).FontSize(12).Bold().TextColor(p.Text).Grow(1).SingleLine()

			inp := ui.TextInput(c.Key("prev-port-in-"+key), &ps.manualPort).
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
			compactButton(c, "prev-port-go-"+key, "play", "Open", false).OnClick(connectManual)

			theme.IconButton(c.Key("prev-refresh-"+key), "arrow.clockwise", "Refresh listening ports", false).
				OnClick(func() {
					m.loadListeningPorts(st, ps, threadID)
					if ps.webView != nil && !ps.webView.IsDestroyed() {
						ps.webView.Page().Reload()
					}
				})

			extBtn := theme.IconButton(c.Key("prev-ext-"+key), "arrow.up.right.square", "Open in Browser", false)
			if ps.activeURL == "" {
				extBtn.Disabled(true)
			}
			extBtn.OnClick(func() {
				if ps.activeURL != "" {
					c.OpenURL(ps.activeURL)
				}
			})
		})
		tk := capyStyle(p)
		hairlineH(c, tk)

		// Discovered listening ports strip
		ui.Row(c.Key("prev-ports-strip-" + key)).
			FillWidth().
			Padding(6, 10).
			AlignItems(ui.Center).
			Gap(6).
			Wrap().
			Background(tk.Section).
			Shrink(0).
			Children(func() {
				ui.Text(c, "Ports").FontSize(12).FontWeight(500).TextColor(tk.Muted2)
				if len(ps.ports) == 0 {
					ui.Text(c, "No listening dev servers detected — enter a port above.").
						FontSize(12).TextColor(tk.Muted2)
				} else {
					for _, lp := range ps.ports {
						item := lp
						label := fmt.Sprintf(":%d", item.Port)
						if item.Command != "" {
							label = fmt.Sprintf(":%d %s", item.Port, item.Command)
						}
						isSel := ps.activePort == item.Port
						compactButton(c, fmt.Sprintf("prev-port-%s-%d", key, item.Port), "circle.inset.filled", label, isSel).
							OnClick(func() {
								ps.selectPort(item.Port, item.URL)
							})
					}
				}
			})
		hairlineH(c, tk)

		if ps.errMsg != "" {
			ui.Row(c).FillWidth().Padding(6, 12).Background(p.DangerSoft).Children(func() {
				ui.Text(c, ps.errMsg).FontSize(12).TextColor(p.Danger)
			})
		}

		if ps.activeURL == "" {
			theme.EmptyState(c, "globe", "Service Preview", "Start a local dev server or enter a localhost port to preview it live.", nil)
			return
		}

		if ps.webView != nil && !ps.webView.IsDestroyed() {
			ui.WebView(c.Key("prev-wv-"+key), ps.webView).Grow(1).Fill()
		} else {
			sub := fmt.Sprintf("Previewing %s (headless placeholder — mounts native WebView in app window)", ps.activeURL)
			if ps.webViewErr != "" {
				sub = ps.webViewErr
			}
			theme.EmptyState(c, "globe", ps.activeURL, sub, func() {
				compactButton(c, "prev-open-browser-"+key, "arrow.up.right.square", "Open in Browser", true).
					OnClick(func() {
						c.OpenURL(ps.activeURL)
					})
			})
		}
	})

	return root
}

func normalizeBrowserURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "about:") {
		return s
	}
	if strings.HasPrefix(s, "localhost") || strings.HasPrefix(s, "127.0.0.1") {
		return "http://" + s
	}
	return "https://" + s
}
