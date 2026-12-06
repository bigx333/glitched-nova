package panes

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type shellPaneState struct {
	mu sync.Mutex

	term       *terminal.Terminal
	sessionID  string
	cwd        string
	hostID     string
	connecting bool
	attempted  bool
	exited     bool
	exitCode   int
	attachErr  string

	// Built-in ShellFindBar state (Cmd+F)
	findOpen       bool
	findQuery      string
	lastFindQuery  string
	findStatus     terminal.SearchStatus
	findInput      ui.Handle
	terminalHandle ui.Handle
}

func (s *shellPaneState) closeTerminal() {
	s.mu.Lock()
	t := s.term
	s.term = nil
	s.mu.Unlock()
	if t != nil {
		_ = t.Close()
	}
}

func (m *Manager) shellStateFor(key string) *shellPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.shells[key]; ok {
		return s
	}
	s := &shellPaneState{}
	m.shells[key] = s
	return s
}

// ToggleShellFind toggles the built-in ShellFindBar on a PaneShell tab.
func (m *Manager) ToggleShellFind(threadID, tabID string) bool {
	sh := m.shellStateFor(paneKey(threadID, tabID))
	sh.findOpen = !sh.findOpen
	if !sh.findOpen {
		sh.findQuery = ""
		sh.lastFindQuery = ""
		sh.mu.Lock()
		t := sh.term
		sh.mu.Unlock()
		if t != nil {
			t.EndSearch()
		}
	}
	return sh.findOpen
}

// ShellFindOpen reports whether the ShellFindBar is visible for the given shell tab.
func (m *Manager) ShellFindOpen(threadID, tabID string) bool {
	return m.shellStateFor(paneKey(threadID, tabID)).findOpen
}

func (m *Manager) attachShell(st *state.AppState, sh *shellPaneState, threadID, leafID, workspaceRoot, existingSessionID string) {
	hostID := resolveThreadHostID(st, threadID)
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())

	sh.mu.Lock()
	if sh.connecting {
		sh.mu.Unlock()
		return
	}
	sh.connecting = true
	sh.attempted = true
	sh.exited = false
	sh.attachErr = ""
	sh.cwd = workspaceRoot
	sh.hostID = hostID
	sh.mu.Unlock()

	opener := m.TerminalOpener
	optionAsMeta := st.Preferences.OptionAsMeta
	fontSize := st.Preferences.CodeFontSize
	if fontSize <= 0 {
		fontSize = 13
	}

	if opener == nil {
		sh.mu.Lock()
		sh.connecting = false
		sh.attachErr = "Daemon terminal bridge not connected"
		sh.mu.Unlock()
		return
	}

	termDir := workspaceRoot
	if isRemote {
		termDir = ""
	}

	go func() {
		conn, sessionID, err := opener(context.Background(), workspaceRoot, existingSessionID)
		if err != nil {
			m.postUI(st, func() {
				sh.mu.Lock()
				sh.connecting = false
				sh.attachErr = err.Error()
				sh.mu.Unlock()
			})
			return
		}

		term, err := terminal.New(terminal.Options{
			Conn:             conn,
			Dir:              termDir,
			ShellIntegration: true,
			OptionAsAlt:      optionAsMeta,
			Font:             terminal.Font{Size: fontSize},
			OnExit: func(code int) {
				m.postUI(st, func() {
					sh.mu.Lock()
					sh.exited = true
					sh.exitCode = code
					sh.mu.Unlock()
				})
			},
			OnSearch: func(status terminal.SearchStatus) {
				sh.mu.Lock()
				sh.findStatus = status
				sh.mu.Unlock()
			},
			OpenLink: func(link string) bool {
				path, line, ok := parseFileLineLink(link, workspaceRoot)
				if !ok {
					return false
				}
				m.openFileTab(st, threadID, leafID, path, line)
				return true
			},
		})
		if err != nil {
			_ = conn.Close()
			m.postUI(st, func() {
				sh.mu.Lock()
				sh.connecting = false
				sh.attachErr = err.Error()
				sh.mu.Unlock()
			})
			return
		}

		m.postUI(st, func() {
			sh.mu.Lock()
			old := sh.term
			sh.term = term
			sh.sessionID = sessionID
			sh.connecting = false
			sh.attachErr = ""
			sh.mu.Unlock()
			if old != nil {
				_ = old.Close()
			}
		})
	}()
}

func (m *Manager) renderShell(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	sh := m.shellStateFor(key)
	workspaceRoot := workspaceRootForThread(st, threadID)
	hostID := resolveThreadHostID(st, threadID)

	sh.mu.Lock()
	term := sh.term
	connecting := sh.connecting
	attempted := sh.attempted
	prevCwd := sh.cwd
	prevHostID := sh.hostID
	exited := sh.exited
	exitCode := sh.exitCode
	attachErr := sh.attachErr
	sessionID := sh.sessionID
	if sessionID == "" {
		sessionID = tab.ResourceID
	}
	sh.mu.Unlock()

	targetChanged := (workspaceRoot != "" && workspaceRoot != prevCwd) || (hostID != "" && hostID != prevHostID)
	if term == nil && !connecting && (!attempted || targetChanged) && m.TerminalOpener != nil {
		m.attachShell(st, sh, threadID, leafID, workspaceRoot, sessionID)
	}

	root := ui.Column(c.Key("pane-shell-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	// Scoped Cmd+F toggles ShellFindBar; Esc closes it.
	if active {
		if c.Shortcut(ui.Cmd, ui.KeyF) {
			sh.findOpen = !sh.findOpen
			if sh.findOpen {
				sh.findInput.Focus(c)
			} else if term != nil {
				term.EndSearch()
			}
		}
		if sh.findOpen && c.Shortcut(0, ui.KeyEscape) {
			sh.findOpen = false
			if term != nil {
				term.EndSearch()
			}
		}
	}

	root.Children(func() {
		// Shell toolbar: cwd/session indicator, Find toggle, Reconnect/Restart, Clear
		paneToolbar(c, "shell-bar-"+key, func() {
			theme.Icon(c, "terminal", theme.IconControl, p.TextMuted)
			title := "Shell"
			if term != nil && term.Title() != "" {
				title = term.Title()
			} else if workspaceRoot != "" {
				title = filepath.Base(workspaceRoot)
			}
			theme.Label(c, theme.BodyStrong, title, p.Text).Shrink(1).SingleLine()

			if sessionID != "" {
				theme.Label(c, theme.Mono, sessionID, p.TextMuted).Shrink(1).SingleLine()
			}
			switch {
			case connecting:
				theme.Spinner(c, 12, p.Accent)
				theme.Label(c, theme.Small, "Connecting...", p.TextMuted).SingleLine()
			case exited:
				theme.TonalChip(c, theme.ToneWarning, fmt.Sprintf("Exited (%d)", exitCode))
			case term != nil:
				theme.Chip(c, theme.ChipSpec{Kind: theme.ChipDot, Tone: theme.ToneSuccess, Label: "Connected"})
			default:
				theme.Chip(c, theme.ChipSpec{Kind: theme.ChipDot, Label: "Offline"})
			}

			ui.Spacer(c)

			paneIconButton(c, "shell-find-btn-"+key, "magnifyingglass", "Find", sh.findOpen).
				OnClick(func() {
					sh.findOpen = !sh.findOpen
					if sh.findOpen {
						sh.findInput.Focus(c)
					} else if term != nil {
						term.EndSearch()
					}
				})

			if term != nil {
				paneIconButton(c, "shell-clear-"+key, "eraser", "Clear", false).OnClick(func() {
					term.ClearScreen()
				})
			}

			reconnectLabel := "Reconnect"
			if term != nil && !exited {
				reconnectLabel = "Restart"
			}
			paneIconButton(c, "shell-restart-"+key, "arrow.clockwise", reconnectLabel, false).
				OnClick(func() {
					sh.closeTerminal()
					sh.mu.Lock()
					sh.sessionID = ""
					sh.attempted = false
					sh.mu.Unlock()
					m.attachShell(st, sh, threadID, leafID, workspaceRoot, "")
				})
		})
		theme.Divider(c)

		// Built-in ShellFindBar (MyGo v0.10.0 Search / SearchNext / SearchPrevious / EndSearch / SearchStatus)
		if sh.findOpen {
			renderShellFindBar(c, sh, term, key)
			theme.Divider(c)
		}

		// Terminal viewport or headless-safe fallback
		if term != nil {
			terminal.View(c.Key("ghostty-term-"+key), term).
				Bind(&sh.terminalHandle).
				Grow(1).
				Fill()
		} else {
			subtitle := "Attach a daemon PTY session via TerminalOpener to launch the Ghostty VT terminal."
			if attachErr != "" {
				subtitle = attachErr
			} else if workspaceRoot != "" {
				subtitle = "Workspace: " + workspaceRoot
			}
			theme.EmptyState(c, "terminal", "Interactive Shell", subtitle, func() {
				paneButton(c, "shell-connect-"+key, theme.ButtonPrimary, "arrow.clockwise", "Connect Shell", false).
					OnClick(func() {
						sh.mu.Lock()
						sh.attempted = false
						sh.mu.Unlock()
						m.attachShell(st, sh, threadID, leafID, workspaceRoot, sessionID)
					})
			})
		}
	})

	return root
}

func renderShellFindBar(c *ui.Context, sh *shellPaneState, term *terminal.Terminal, key string) {
	p := theme.Current(c)
	ui.Row(c.Key("shell-find-bar-"+key)).
		FillWidth().
		Height(40).
		Padding(theme.Space6, theme.Space8).
		AlignItems(ui.Center).
		Gap(theme.Space4).
		Shrink(0).
		Children(func() {
			inp := theme.Field(c.Key("shell-find-in-"+key), &sh.findQuery, theme.FieldSpec{Size: theme.SizeCompact}).
				Bind(&sh.findInput).
				Placeholder("Find in terminal scrollback...").
				Grow(1)

			if term != nil && sh.findQuery != sh.lastFindQuery {
				sh.lastFindQuery = sh.findQuery
				term.Search(sh.findQuery)
			}
			inp.OnSubmit(func() {
				if term != nil {
					term.SearchNext()
				}
			})

			status := sh.findStatus
			if term != nil {
				status = term.SearchStatus()
			}
			statusText := "0/0"
			if status.Total > 0 {
				statusText = fmt.Sprintf("%d of %d", status.Selected, status.Total)
			} else if status.Searching {
				statusText = "Searching..."
			} else if sh.findQuery != "" {
				statusText = "No matches"
			}
			theme.Tabular(theme.Label(c, theme.Small, statusText, p.TextMuted)).SingleLine().Padding(0, theme.Space4)

			paneIconButton(c, "shell-find-prev-"+key, "chevron.left", "Previous match", false).
				OnClick(func() {
					if term != nil {
						term.SearchPrevious()
					}
				})
			paneIconButton(c, "shell-find-next-"+key, "chevron.right", "Next match", false).
				OnClick(func() {
					if term != nil {
						term.SearchNext()
					}
				})
			paneIconButton(c, "shell-find-close-"+key, "xmark", "Close find bar", false).
				OnClick(func() {
					sh.findOpen = false
					sh.findQuery = ""
					sh.lastFindQuery = ""
					if term != nil {
						term.EndSearch()
					}
				})
		})
}

// parseFileLineLink extracts a workspace-relative path and optional 1-based line
// number from terminal output links such as "internal/ui/panes/shell.go:42:5".
func parseFileLineLink(link, workspaceRoot string) (relPath string, line int, ok bool) {
	trimmed := strings.TrimSpace(link)
	if trimmed == "" {
		return "", 0, false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") {
		return "", 0, false
	}
	trimmed = strings.TrimPrefix(trimmed, "file://")

	// Strip optional :line or :line:col suffix.
	pathPart := trimmed
	parts := strings.Split(trimmed, ":")
	if len(parts) >= 2 {
		if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil && n > 0 {
			if len(parts) >= 3 {
				if ln, err2 := strconv.Atoi(parts[len(parts)-2]); err2 == nil && ln > 0 {
					line = ln
					pathPart = strings.Join(parts[:len(parts)-2], ":")
				} else {
					line = n
					pathPart = strings.Join(parts[:len(parts)-1], ":")
				}
			} else {
				line = n
				pathPart = strings.Join(parts[:len(parts)-1], ":")
			}
		}
	}

	if workspaceRoot != "" && filepath.IsAbs(pathPart) {
		if rel, err := filepath.Rel(workspaceRoot, pathPart); err == nil && !strings.HasPrefix(rel, "..") {
			pathPart = rel
		}
	}
	pathPart = strings.TrimPrefix(filepath.ToSlash(pathPart), "./")
	if pathPart == "" {
		return "", 0, false
	}
	return pathPart, line, true
}
