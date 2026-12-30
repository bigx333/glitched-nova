package panes

import (
	"context"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
)

type shellPaneState struct {
	*terminals.Session

	// Built-in ShellFindBar state (Cmd+F)
	findOpen  *ui.Signal[bool]
	findQuery *ui.Signal[string]
	findInput ui.Element
}

func (m *Manager) shellStateFor(key string) *shellPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.shells[key]; ok {
		return s
	}
	s := &shellPaneState{Session: terminals.New(), findOpen: ui.NewSignal(false), findQuery: ui.NewSignal("")}
	m.shells[key] = s
	return s
}

// ToggleShellFind toggles the built-in ShellFindBar on a PaneShell tab.
func (m *Manager) ToggleShellFind(threadID, tabID string) bool {
	sh := m.shellStateFor(paneKey(threadID, tabID))
	open := !sh.findOpen.Peek()
	sh.findOpen.Set(open)
	if !open {
		sh.findQuery.Set("")
		if t := sh.Term.Peek(); t != nil {
			t.EndSearch()
		}
	}
	return open
}

// ShellFindOpen reports whether the ShellFindBar is visible for the given shell tab.
func (m *Manager) ShellFindOpen(threadID, tabID string) bool {
	return m.shellStateFor(paneKey(threadID, tabID)).findOpen.Peek()
}

func (m *Manager) consumeStagedShellCommand(
	c *ui.Context,
	st *state.AppState,
	sh *shellPaneState,
	threadID, tabID, leafID, workspaceRoot string,
) {
	cmd, ok := st.TakeShellCommand(threadID, tabID)
	if !ok {
		sh.Flush(c)
		return
	}
	if sh.Stage(c, cmd) || m.TerminalOpener == nil {
		return
	}
	sessionID := sh.Reattach()
	c.Post(func() { m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sessionID) })
}

func (m *Manager) attachShell(c *ui.Context, st *state.AppState, sh *shellPaneState, threadID, leafID, workspaceRoot, sessionID string) {
	hostID := resolveThreadHostID(st, threadID)
	dir := workspaceRoot
	if st.IsRemoteHost(hostID) || st.IsRemoteHub() {
		dir = ""
	}
	place := terminals.Place{ThreadID: threadID, Root: workspaceRoot} // for no HostID the hub takes the thread's
	if st.IsRemoteHost(hostID) {
		place.HostID = hostID
	}
	var open terminals.Opener
	if opener := m.TerminalOpener; opener != nil {
		open = func(ctx context.Context, _, id string) (io.ReadWriteCloser, string, error) {
			return opener(ctx, id, place)
		}
	}
	fontSize := st.Preferences.CodeFontSize
	if fontSize <= 0 {
		fontSize = 13
	}
	sh.Attach(terminals.Target{
		Open: open, Root: workspaceRoot, HostID: hostID, SessionID: sessionID,
		Dir: dir, FontSize: fontSize, OptionAsAlt: st.Preferences.OptionAsMeta,
		OpenLink: func(link string) bool {
			path, line, ok := parseFileLineLink(link, workspaceRoot)
			if ok {
				m.openFileTab(st, threadID, leafID, path, line)
			}
			return ok
		},
		Ctx: c, Post: func(fn func()) { m.postUICtx(c, st, fn) },
	})
}

func (m *Manager) renderShell(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	sh := m.shellStateFor(key)
	workspaceRoot := workspaceRootForThread(st, threadID)
	hostID := resolveThreadHostID(st, threadID)

	sessionID := sh.ID.Peek()
	if sessionID == "" {
		sessionID = tab.ResourceID
	}

	if m.TerminalOpener != nil && sh.Unattached(workspaceRoot, hostID) {
		c.Post(func() { m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sessionID) })
	}

	root := ui.Column().Key("pane-shell-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	// Scoped Cmd+F toggles ShellFindBar; Esc closes it while open.
	ui.Show(activePaneMemo(st, threadID, leafID, active), func() {
		ui.Shortcut(ui.Cmd, ui.KeyF, func() {
			open := !sh.findOpen.Peek()
			sh.findOpen.Set(open)
			if open {
				ui.Flush()
				sh.findInput.Focus()
			} else if t := sh.Term.Peek(); t != nil {
				t.EndSearch()
			}
		})
		ui.Show(sh.findOpen, func() {
			ui.Shortcut(0, ui.KeyEscape, func() {
				sh.findOpen.Set(false)
				if t := sh.Term.Peek(); t != nil {
					t.EndSearch()
				}
			})
		})
	})

	// The keyboard goes to the terminal once it is there, unless something
	// that opened since has it.
	giveKeyboard := func() {
		if !sh.View.Valid() {
			return
		}
		if !st.TakeShellFocus(threadID, tab.ID) {
			return
		}
		if !st.CommandPalette.Open && st.Modal == nil && !st.AddProjectModal.Open {
			ui.Flush()
			sh.View.Focus()
		}
	}

	root.Children(func() {
		// Shell toolbar: cwd/session indicator, Find toggle, Reconnect/Restart, Clear
		paneToolbar("shell-bar-"+key, func() {
			theme.Icon("terminal", theme.IconControl, style.Palette.TextMuted)
			dynLabel(theme.BodyStrong, func() string {
				if t := sh.Term.Get(); t != nil && t.Title() != "" {
					return t.Title()
				}
				if workspaceRoot != "" {
					return filepath.Base(workspaceRoot)
				}
				return "Shell"
			}, func(p theme.Palette) style.Color { return p.Text }).Style(style.Shrink(1), style.SingleLine(true))

			ui.Show(func() bool {
				sid := sh.ID.Get()
				if sid == "" {
					sid = tab.ResourceID
				}
				return sid != ""
			}, func() {
				dynLabel(theme.Mono, func() string {
					if sid := sh.ID.Get(); sid != "" {
						return sid
					}
					return tab.ResourceID
				}, func(p theme.Palette) style.Color { return p.TextMuted }).Style(style.Shrink(1), style.SingleLine(true))
			})

			ui.DynamicOn(func() string {
				switch {
				case sh.Connecting.Get():
					return "connecting"
				case sh.Exited.Get():
					return sh.Exit.Get().Label()
				case sh.Term.Get() != nil:
					return "connected"
				default:
					return "offline"
				}
			}, func(status string) {
				switch {
				case status == "connecting":
					theme.Spinner(12, style.Palette.Accent)
					theme.Label(theme.Small, "Connecting...", style.Color{}).Style(style.SingleLine(true))
				case status == "connected":
					theme.Chip(theme.ChipSpec{Kind: theme.ChipDot, Tone: theme.ToneSuccess, Label: "Connected"})
				case status == "offline":
					theme.Chip(theme.ChipSpec{Kind: theme.ChipDot, Label: "Offline"})
				default:
					theme.TonalChip(sh.Exit.Peek().Tone(), status)
				}
			})

			ui.Spacer()

			ui.DynamicOn(sh.findOpen.Get, func(open bool) {
				paneIconButton("shell-find-btn-"+key, "magnifyingglass", "Find", open).
					OnClick(func() {
						next := !sh.findOpen.Peek()
						sh.findOpen.Set(next)
						if next {
							ui.Flush()
							sh.findInput.Focus()
						} else if t := sh.Term.Peek(); t != nil {
							t.EndSearch()
						}
					})
			})

			ui.Show(func() bool { return sh.Term.Get() != nil }, func() {
				paneIconButton("shell-clear-"+key, "eraser", "Clear", false).OnClick(func() {
					if t := sh.Term.Peek(); t != nil {
						t.ClearScreen()
					}
				})
			})

			ui.DynamicOn(func() bool { return sh.Term.Get() != nil && !sh.Exited.Get() }, func(running bool) {
				reconnectLabel := "Reconnect"
				if running {
					reconnectLabel = "Restart"
				}
				paneIconButton("shell-restart-"+key, "arrow.clockwise", reconnectLabel, false).
					OnClick(func() {
						again := func(sessionID string) {
							sh.Detach()
							sh.Retry()
							sh.ID.Set(sessionID)
							m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sessionID)
						}
						if !running && !sh.Ended() {
							// Only the link ended: the shell is still there.
							again(sh.ID.Peek())
							return
						}
						m.EndShell(st, threadID, tab.ID, func() { again("") })
					})
			})
		})
		theme.Divider()

		// Built-in ShellFindBar (Search / SearchNext / SearchPrevious / EndSearch / SearchStatus)
		ui.Show(sh.findOpen, func() {
			renderShellFindBar(sh, key)
			theme.Divider()
		})

		// Persistent terminal viewport or headless-safe fallback (never recreates PTY on unrelated state changes)
		ui.DynamicOn(func() *terminal.Terminal { return sh.Term.Get() }, func(t *terminal.Terminal) {
			if t != nil {
				c.Post(giveKeyboard)
				terminal.View(t).
					Key("ghostty-term-"+key).
					Ref(&sh.View).
					Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
				ui.OnCleanup(func() {
					sh.View = ui.Element{}
				})
				return
			}
			ui.DynamicOn(sh.Err.Get, func(errMsg string) {
				subtitle := "Attach a daemon PTY session via TerminalOpener to launch the Ghostty VT terminal."
				if errMsg != "" {
					subtitle = errMsg
				} else if workspaceRoot != "" {
					subtitle = "Workspace: " + workspaceRoot
				}
				theme.EmptyState("terminal", "Interactive Shell", subtitle, func() {
					paneButton("shell-connect-"+key, theme.ButtonPrimary, "arrow.clockwise", "Connect Shell", false).
						OnClick(func() {
							sh.Retry()
							sid := sh.ID.Peek()
							if sid == "" {
								sid = tab.ResourceID
							}
							m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sid)
						})
				})
			})
		})
	})

	ui.Watch(func() uint64 {
		return st.Track(state.DomainTiles)
	}, func(_, _ uint64) {
		m.consumeStagedShellCommand(c, st, sh, threadID, tab.ID, leafID, workspaceRoot)
		giveKeyboard()
	})

	return root
}

func renderShellFindBar(sh *shellPaneState, key string) {
	ui.Watch(sh.findQuery.Get, func(q, _ string) {
		if t := sh.Term.Peek(); t != nil {
			t.Search(q)
		}
	})

	ui.Row().Key("shell-find-bar-"+key).
		Style(style.Width(style.Fill), style.Height(40), style.Padding(theme.Space6, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).
		Children(func() {
			inp := theme.Field(sh.findQuery, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Find in terminal scrollback...").
				OnSubmit(func() {
					if t := sh.Term.Peek(); t != nil {
						t.SearchNext()
					}
				})
			inp.Key("shell-find-in-" + key).
				Ref(&sh.findInput).
				Style(style.Grow(1))

			theme.Tabular(dynLabel(theme.Small, func() string {
				return sh.SearchLabel(sh.findQuery.Get())
			}, func(p theme.Palette) style.Color { return p.TextMuted })).Style(style.SingleLine(true), style.Padding(0, theme.Space4))

			paneIconButton("shell-find-prev-"+key, "chevron.left", "Previous match", false).
				OnClick(func() {
					if t := sh.Term.Peek(); t != nil {
						t.SearchPrevious()
					}
				})
			paneIconButton("shell-find-next-"+key, "chevron.right", "Next match", false).
				OnClick(func() {
					if t := sh.Term.Peek(); t != nil {
						t.SearchNext()
					}
				})
			paneIconButton("shell-find-close-"+key, "xmark", "Close find bar", false).
				OnClick(func() {
					sh.findOpen.Set(false)
					sh.findQuery.Set("")
					if t := sh.Term.Peek(); t != nil {
						t.EndSearch()
					}
				})
		})
}

var linkScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

// EndShell ends the shell of a tab, and what runs in it, and then calls after.
// If a program runs in it the user is asked first. Closing only the connection
// would leave the shell running, out of reach and holding its ports.
func (m *Manager) EndShell(st *state.AppState, threadID, tabID string, after func()) {
	m.mu.Lock()
	sh := m.shells[paneKey(threadID, tabID)]
	m.mu.Unlock()
	if sh == nil || sh.ID.Peek() == "" || st.Backend == nil || sh.Ended() {
		after()
		return
	}
	terminals.AskAndEnd(st, sh.ID.Peek(), sh.HostID(), false, func(fn func()) { m.postUI(st, fn) }, after, nil)
}

// EndThreadShells ends the shells of a thread that is deleted.
func (m *Manager) EndThreadShells(st *state.AppState, threadID string) {
	if threadID == "" {
		return // another hub: its threads and shells stay
	}
	m.mu.Lock()
	var ids []string
	for key, sh := range m.shells {
		if id := sh.ID.Peek(); strings.HasPrefix(key, threadID+":") && id != "" && !sh.Exited.Peek() {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		terminals.End(st, id, func(fn func()) { m.postUI(st, fn) }, nil)
	}
}

// parseFileLineLink extracts a workspace-relative path and optional 1-based line
// number from terminal output links such as "internal/ui/panes/shell.go:42:5".
func parseFileLineLink(link, workspaceRoot string) (relPath string, line int, ok bool) {
	trimmed := strings.TrimSpace(link)
	if trimmed == "" {
		return "", 0, false
	}
	if scheme, rest, found := strings.Cut(trimmed, "://"); found && linkScheme.MatchString(scheme) || strings.HasPrefix(strings.ToLower(trimmed), "mailto:") {
		if !strings.EqualFold(scheme, "file") {
			return "", 0, false // the system's
		}
		// "file://mac.local/my%20notes.txt": the machine's name isn't part of
		// the path, whose special letters are written as numbers.
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			rest = rest[slash:]
		}
		if plain, err := url.PathUnescape(rest); err == nil {
			rest = plain
		}
		trimmed = rest
	}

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
