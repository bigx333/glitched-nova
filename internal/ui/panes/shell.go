package panes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	shellReadyFallbackDelay = 1500 * time.Millisecond
	shellOutputSettleDelay  = 250 * time.Millisecond
)

type shellStageReadiness uint8

const (
	shellStageWaiting shellStageReadiness = iota
	shellStageReadyPlain
	shellStageReadyBracket
)

type decScannerState uint8

const (
	decScanGround decScannerState = iota
	decScanESC
	decScanCSI
	decScanPrivateParams
)

type decPrivateModeScanner struct {
	state          decScannerState
	curParam       int
	hasDigit       bool
	matched2004    bool
	bracketedPaste bool
}

func (s *decPrivateModeScanner) reset() {
	s.state = decScanGround
	s.curParam = 0
	s.hasDigit = false
	s.matched2004 = false
}

func (s *decPrivateModeScanner) feed(p []byte) {
	for _, b := range p {
		switch s.state {
		case decScanGround:
			if b == 0x1b {
				s.state = decScanESC
			}
		case decScanESC:
			switch b {
			case '[':
				s.state = decScanCSI
			case 0x1b:
				s.state = decScanESC
			default:
				s.state = decScanGround
			}
		case decScanCSI:
			switch b {
			case '?':
				s.state = decScanPrivateParams
				s.curParam = 0
				s.hasDigit = false
				s.matched2004 = false
			case 0x1b:
				s.state = decScanESC
			default:
				s.state = decScanGround
			}
		case decScanPrivateParams:
			switch {
			case b >= '0' && b <= '9':
				s.hasDigit = true
				if s.curParam < 100000 {
					s.curParam = s.curParam*10 + int(b-'0')
				}
			case b == ';':
				if s.hasDigit && s.curParam == 2004 {
					s.matched2004 = true
				}
				s.curParam = 0
				s.hasDigit = false
			case b == 'h' || b == 'l':
				if s.hasDigit && s.curParam == 2004 {
					s.matched2004 = true
				}
				if s.matched2004 {
					s.bracketedPaste = b == 'h'
				}
				s.reset()
			case b == 0x1b:
				s.reset()
				s.state = decScanESC
			case b == 0x18 || b == 0x1a:
				s.reset()
			case b < 0x20:
			default:
				s.reset()
			}
		}
	}
}

type shellReadinessConn struct {
	conn          io.ReadWriteCloser
	scanner       decPrivateModeScanner
	sawOutput     bool
	notifyPending bool
	onApplied     func(sawOutput, bracketedPaste bool)
}

var (
	_ io.ReadWriteCloser                  = (*shellReadinessConn)(nil)
	_ interface{ Resize(int, int) error } = (*shellReadinessConn)(nil)
)

func (w *shellReadinessConn) Read(p []byte) (int, error) {
	if w.notifyPending {
		w.notifyPending = false
		if w.onApplied != nil {
			w.onApplied(w.sawOutput, w.scanner.bracketedPaste)
		}
	}
	n, err := w.conn.Read(p)
	if n > 0 {
		prevSaw := w.sawOutput
		prevBracketed := w.scanner.bracketedPaste
		w.sawOutput = true
		w.scanner.feed(p[:n])
		if !prevSaw || w.scanner.bracketedPaste != prevBracketed {
			w.notifyPending = true
		}
	}
	return n, err
}

func (w *shellReadinessConn) Write(p []byte) (int, error) {
	return w.conn.Write(p)
}

func (w *shellReadinessConn) Close() error {
	return w.conn.Close()
}

func (w *shellReadinessConn) Resize(cols, rows int) error {
	if r, ok := w.conn.(interface{ Resize(cols, rows int) error }); ok {
		return r.Resize(cols, rows)
	}
	return nil
}

type shellPaneState struct {
	mu sync.Mutex

	termPtr        *terminal.Terminal
	attachGen      uint64
	ready          shellStageReadiness
	bracketedPaste bool
	pendingCmd     string
	hasPendingCmd  bool
	wantFocus      bool
	readyTimer     *time.Timer
	readyTimerGen  uint64
	term           *ui.Signal[*terminal.Terminal]
	sessionID      *ui.Signal[string]
	cwd            string
	hostID         string
	connecting     *ui.Signal[bool]
	attempted      bool
	exited         *ui.Signal[bool]
	exit           *ui.Signal[shellExit]
	attachErr      *ui.Signal[string]

	// Built-in ShellFindBar state (Cmd+F)
	findOpen   *ui.Signal[bool]
	findQuery  *ui.Signal[string]
	findStatus *ui.Signal[terminal.SearchStatus]
	findInput  ui.Element
	terminalEl ui.Element
}

// shellExit is how a shell ended. The zero value is one whose end nobody told
// of: the link broke, and the shell may still run.
type shellExit struct {
	known bool
	code  int // -1: a signal ended it, or the daemon couldn't tell
}

func (e shellExit) label() string {
	switch {
	case !e.known:
		return "Disconnected"
	case e.code < 0:
		return "Exited (signal)"
	}
	return fmt.Sprintf("Exited (%d)", e.code)
}

func (e shellExit) tone() theme.Tone {
	if e.known && e.code != 0 {
		return theme.ToneDanger
	}
	return theme.ToneWarning
}

func (s *shellPaneState) stopReadyTimerLocked() {
	s.readyTimerGen++
	if s.readyTimer != nil {
		s.readyTimer.Stop()
		s.readyTimer = nil
	}
}

func (s *shellPaneState) closeTerminal() {
	s.closeTerminalInternal(true)
}

func (s *shellPaneState) closeTerminalKeepPending() {
	s.closeTerminalInternal(false)
}

func (s *shellPaneState) closeTerminalInternal(clearPending bool) {
	s.mu.Lock()
	s.attachGen++
	s.stopReadyTimerLocked()
	s.ready = shellStageWaiting
	s.bracketedPaste = false
	if clearPending {
		s.pendingCmd = ""
		s.hasPendingCmd = false
		s.wantFocus = false
	}
	t := s.termPtr
	s.termPtr = nil
	s.mu.Unlock()
	s.term.Set(nil)
	s.connecting.Set(false)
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
	s := &shellPaneState{
		term:       ui.NewSignal[*terminal.Terminal](nil),
		sessionID:  ui.NewSignal(""),
		connecting: ui.NewSignal(false),
		exited:     ui.NewSignal(false),
		exit:       ui.NewSignal(shellExit{}),
		attachErr:  ui.NewSignal(""),
		findOpen:   ui.NewSignal(false),
		findQuery:  ui.NewSignal(""),
		findStatus: ui.NewSignalFunc(terminal.SearchStatus{}, func(a, b terminal.SearchStatus) bool { return a == b }),
	}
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
		if t := sh.term.Peek(); t != nil {
			t.EndSearch()
		}
	}
	return open
}

// ShellFindOpen reports whether the ShellFindBar is visible for the given shell tab.
func (m *Manager) ShellFindOpen(threadID, tabID string) bool {
	return m.shellStateFor(paneKey(threadID, tabID)).findOpen.Peek()
}

func (m *Manager) armShellReadyTimerLocked(c *ui.Context, st *state.AppState, sh *shellPaneState, gen uint64, delay time.Duration) {
	sh.stopReadyTimerLocked()
	sh.readyTimerGen++
	timerGen := sh.readyTimerGen
	sh.readyTimer = time.AfterFunc(delay, func() {
		m.postUICtx(c, st, func() {
			sh.mu.Lock()
			if sh.attachGen != gen || sh.readyTimerGen != timerGen {
				sh.mu.Unlock()
				return
			}
			sh.readyTimer = nil
			if sh.ready == shellStageWaiting {
				sh.ready = shellStageReadyPlain
			}
			sh.mu.Unlock()
			m.flushStagedShellCommand(c, sh)
		})
	})
}

func (m *Manager) consumeStagedShellCommand(
	c *ui.Context,
	st *state.AppState,
	sh *shellPaneState,
	threadID, tabID, leafID, workspaceRoot string,
) {
	exited := sh.exited.Peek()
	connecting := sh.connecting.Peek()
	cmd, ok := st.TakeShellCommand(threadID, tabID)
	if ok {
		sh.mu.Lock()
		sh.pendingCmd = cmd
		sh.hasPendingCmd = true
		sh.wantFocus = true
		needReconnect := exited || (sh.termPtr == nil && !connecting && sh.attempted)
		canFlush := !needReconnect && sh.termPtr != nil && sh.ready != shellStageWaiting
		sh.mu.Unlock()

		if needReconnect {
			if m.TerminalOpener != nil {
				sh.closeTerminalKeepPending()
				sh.mu.Lock()
				sh.attempted = false
				sh.mu.Unlock()
				sessionID := "" // a new shell, unless only the link to it ended
				if !exited || !sh.exit.Peek().known {
					sessionID = sh.sessionID.Peek()
				}
				sh.sessionID.Set(sessionID)
				postAttach := func() {
					m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sessionID)
				}
				if c != nil {
					c.Post(postAttach)
				} else {
					postAttach()
				}
			}
			return
		}
		if canFlush {
			m.flushStagedShellCommand(c, sh)
		}
		return
	}

	sh.mu.Lock()
	canFlush := sh.hasPendingCmd && sh.termPtr != nil && !exited && sh.ready != shellStageWaiting
	sh.mu.Unlock()
	if canFlush {
		m.flushStagedShellCommand(c, sh)
	}
}

func (m *Manager) flushStagedShellCommand(c *ui.Context, sh *shellPaneState) {
	sh.mu.Lock()
	if !sh.hasPendingCmd || sh.ready == shellStageWaiting || sh.termPtr == nil {
		sh.mu.Unlock()
		return
	}
	cmd := sh.pendingCmd
	bracketed := sh.bracketedPaste
	wantFocus := sh.wantFocus
	t := sh.termPtr
	sh.pendingCmd = ""
	sh.hasPendingCmd = false
	sh.wantFocus = false
	sh.mu.Unlock()

	if sh.exited.Peek() {
		return
	}

	payload := cmd
	if !bracketed && strings.ContainsAny(payload, "\r\n") {
		payload = state.FormatForPlainTerminal(payload)
	}
	payload = strings.TrimRight(payload, "\r\n")
	if payload != "" {
		t.Paste(payload)
	}
	if wantFocus {
		focusFn := func() {
			ui.Flush()
			if sh.terminalEl.Valid() {
				sh.terminalEl.Focus()
			}
		}
		if c != nil {
			c.Post(focusFn)
		} else {
			focusFn()
		}
	}
}

func (m *Manager) attachShell(c *ui.Context, st *state.AppState, sh *shellPaneState, threadID, leafID, workspaceRoot, existingSessionID string) {
	hostID := resolveThreadHostID(st, threadID)
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())

	sh.mu.Lock()
	if sh.connecting.Peek() {
		sh.mu.Unlock()
		return
	}
	sh.attempted = true
	sh.cwd = workspaceRoot
	sh.hostID = hostID
	sh.attachGen++
	gen := sh.attachGen
	sh.stopReadyTimerLocked()
	sh.ready = shellStageWaiting
	sh.bracketedPaste = false
	sh.mu.Unlock()

	sh.connecting.Set(true)
	sh.exited.Set(false)
	sh.attachErr.Set("")

	opener := m.TerminalOpener
	optionAsMeta := st.Preferences.OptionAsMeta
	fontSize := st.Preferences.CodeFontSize
	if fontSize <= 0 {
		fontSize = 13
	}

	if opener == nil {
		sh.connecting.Set(false)
		sh.attachErr.Set("Daemon terminal bridge not connected")
		return
	}

	termDir := workspaceRoot
	if isRemote {
		termDir = ""
	}

	go func() {
		conn, sessionID, err := opener(context.Background(), workspaceRoot, existingSessionID)
		if err != nil {
			m.postUICtx(c, st, func() {
				sh.mu.Lock()
				stale := sh.attachGen != gen
				sh.mu.Unlock()
				if stale {
					return
				}
				sh.connecting.Set(false)
				sh.attachErr.Set(err.Error())
			})
			return
		}
		sh.mu.Lock()
		stale := sh.attachGen != gen
		sh.mu.Unlock()
		if stale {
			_ = conn.Close()
			return
		}

		wrappedConn := &shellReadinessConn{
			conn: conn,
			onApplied: func(sawOut, bracketed bool) {
				m.postUICtx(c, st, func() {
					sh.mu.Lock()
					if sh.attachGen != gen {
						sh.mu.Unlock()
						return
					}
					sh.bracketedPaste = bracketed
					if bracketed {
						sh.ready = shellStageReadyBracket
						sh.stopReadyTimerLocked()
						sh.mu.Unlock()
						m.flushStagedShellCommand(c, sh)
						return
					}
					if sh.ready == shellStageReadyBracket {
						sh.ready = shellStageReadyPlain
						sh.mu.Unlock()
						return
					}
					if sawOut && sh.ready == shellStageWaiting {
						m.armShellReadyTimerLocked(c, st, sh, gen, shellOutputSettleDelay)
					}
					sh.mu.Unlock()
				})
			},
		}

		term, err := terminal.New(terminal.Options{
			Conn:             wrappedConn,
			Dir:              termDir,
			ShellIntegration: true,
			OptionAsAlt:      optionAsMeta,
			Font:             terminal.Font{Size: fontSize},
			OnExit: func(int) {
				// The terminal has no program of its own, so the connection
				// knows how it ended.
				var end shellExit
				if told, ok := conn.(interface{ ExitCode() (int, bool) }); ok {
					end.code, end.known = told.ExitCode()
				}
				m.postUICtx(c, st, func() {
					sh.mu.Lock()
					if sh.attachGen != gen {
						sh.mu.Unlock()
						return
					}
					sh.stopReadyTimerLocked()
					sh.mu.Unlock()
					sh.exited.Set(true)
					sh.exit.Set(end)
				})
			},
			OnSearch: func(status terminal.SearchStatus) {
				m.postUICtx(c, st, func() {
					sh.mu.Lock()
					stale := sh.attachGen != gen
					sh.mu.Unlock()
					if stale {
						return
					}
					sh.findStatus.Set(status)
				})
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
			_ = wrappedConn.Close()
			m.postUICtx(c, st, func() {
				sh.mu.Lock()
				stale := sh.attachGen != gen
				if !stale {
					sh.stopReadyTimerLocked()
				}
				sh.mu.Unlock()
				if stale {
					return
				}
				sh.connecting.Set(false)
				sh.attachErr.Set(err.Error())
			})
			return
		}

		m.postUICtx(c, st, func() {
			sh.mu.Lock()
			if sh.attachGen != gen {
				sh.mu.Unlock()
				_ = term.Close()
				return
			}
			old := sh.termPtr
			sh.termPtr = term
			readyNow := sh.ready != shellStageWaiting
			if !readyNow && sh.readyTimer == nil {
				m.armShellReadyTimerLocked(c, st, sh, gen, shellReadyFallbackDelay)
			}
			sh.mu.Unlock()
			sh.term.Set(term)
			sh.sessionID.Set(sessionID)
			sh.connecting.Set(false)
			sh.attachErr.Set("")
			if old != nil {
				_ = old.Close()
			}
			if readyNow {
				m.flushStagedShellCommand(c, sh)
			}
		})
	}()
}

func (m *Manager) renderShell(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	sh := m.shellStateFor(key)
	workspaceRoot := workspaceRootForThread(st, threadID)
	hostID := resolveThreadHostID(st, threadID)

	sh.mu.Lock()
	prevCwd := sh.cwd
	prevHostID := sh.hostID
	attempted := sh.attempted
	sh.mu.Unlock()

	sessionID := sh.sessionID.Peek()
	if sessionID == "" {
		sessionID = tab.ResourceID
	}

	targetChanged := (workspaceRoot != "" && workspaceRoot != prevCwd) || (hostID != "" && hostID != prevHostID)
	if sh.term.Peek() == nil && !sh.connecting.Peek() && (!attempted || targetChanged) && m.TerminalOpener != nil {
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
			} else if t := sh.term.Peek(); t != nil {
				t.EndSearch()
			}
		})
		ui.Show(sh.findOpen, func() {
			ui.Shortcut(0, ui.KeyEscape, func() {
				sh.findOpen.Set(false)
				if t := sh.term.Peek(); t != nil {
					t.EndSearch()
				}
			})
		})
	})

	// The keyboard goes to the terminal once it is there, unless something
	// that opened since has it.
	giveKeyboard := func() {
		if !sh.terminalEl.Valid() {
			return
		}
		if !st.TakeShellFocus(threadID, tab.ID) {
			return
		}
		if !st.CommandPalette.Open && st.Modal == nil && !st.AddProjectModal.Open {
			ui.Flush()
			sh.terminalEl.Focus()
		}
	}

	root.Children(func() {
		// Shell toolbar: cwd/session indicator, Find toggle, Reconnect/Restart, Clear
		paneToolbar("shell-bar-"+key, func() {
			theme.Icon("terminal", theme.IconControl, style.Palette.TextMuted)
			dynLabel(theme.BodyStrong, func() string {
				if t := sh.term.Get(); t != nil && t.Title() != "" {
					return t.Title()
				}
				if workspaceRoot != "" {
					return filepath.Base(workspaceRoot)
				}
				return "Shell"
			}, func(p theme.Palette) style.Color { return p.Text }).Style(style.Shrink(1), style.SingleLine(true))

			ui.Show(func() bool {
				sid := sh.sessionID.Get()
				if sid == "" {
					sid = tab.ResourceID
				}
				return sid != ""
			}, func() {
				dynLabel(theme.Mono, func() string {
					if sid := sh.sessionID.Get(); sid != "" {
						return sid
					}
					return tab.ResourceID
				}, func(p theme.Palette) style.Color { return p.TextMuted }).Style(style.Shrink(1), style.SingleLine(true))
			})

			ui.DynamicOn(func() string {
				switch {
				case sh.connecting.Get():
					return "connecting"
				case sh.exited.Get():
					return sh.exit.Get().label()
				case sh.term.Get() != nil:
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
					theme.TonalChip(sh.exit.Peek().tone(), status)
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
						} else if t := sh.term.Peek(); t != nil {
							t.EndSearch()
						}
					})
			})

			ui.Show(func() bool { return sh.term.Get() != nil }, func() {
				paneIconButton("shell-clear-"+key, "eraser", "Clear", false).OnClick(func() {
					if t := sh.term.Peek(); t != nil {
						t.ClearScreen()
					}
				})
			})

			ui.DynamicOn(func() bool { return sh.term.Get() != nil && !sh.exited.Get() }, func(running bool) {
				reconnectLabel := "Reconnect"
				if running {
					reconnectLabel = "Restart"
				}
				paneIconButton("shell-restart-"+key, "arrow.clockwise", reconnectLabel, false).
					OnClick(func() {
						again := func(sessionID string) {
							sh.closeTerminal()
							sh.mu.Lock()
							sh.attempted = false
							sh.mu.Unlock()
							sh.sessionID.Set(sessionID)
							m.attachShell(c, st, sh, threadID, leafID, workspaceRoot, sessionID)
						}
						if !running && !(sh.exited.Peek() && sh.exit.Peek().known) {
							// Only the link ended: the shell is still there.
							again(sh.sessionID.Peek())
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
		ui.DynamicOn(func() *terminal.Terminal { return sh.term.Get() }, func(t *terminal.Terminal) {
			if t != nil {
				c.Post(giveKeyboard)
				terminal.View(t).
					Key("ghostty-term-"+key).
					Ref(&sh.terminalEl).
					Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
				ui.OnCleanup(func() {
					sh.terminalEl = ui.Element{}
				})
				return
			}
			ui.DynamicOn(sh.attachErr.Get, func(errMsg string) {
				subtitle := "Attach a daemon PTY session via TerminalOpener to launch the Ghostty VT terminal."
				if errMsg != "" {
					subtitle = errMsg
				} else if workspaceRoot != "" {
					subtitle = "Workspace: " + workspaceRoot
				}
				theme.EmptyState("terminal", "Interactive Shell", subtitle, func() {
					paneButton("shell-connect-"+key, theme.ButtonPrimary, "arrow.clockwise", "Connect Shell", false).
						OnClick(func() {
							sh.mu.Lock()
							sh.attempted = false
							sh.mu.Unlock()
							sid := sh.sessionID.Peek()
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
		if t := sh.term.Peek(); t != nil {
			t.Search(q)
		}
	})

	ui.Row().Key("shell-find-bar-"+key).
		Style(style.Width(style.Fill), style.Height(40), style.Padding(theme.Space6, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).
		Children(func() {
			inp := theme.Field(sh.findQuery, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Find in terminal scrollback...").
				OnSubmit(func() {
					if t := sh.term.Peek(); t != nil {
						t.SearchNext()
					}
				})
			inp.Key("shell-find-in-" + key).
				Ref(&sh.findInput).
				Style(style.Grow(1))

			theme.Tabular(dynLabel(theme.Small, func() string {
				status := sh.findStatus.Get()
				if t := sh.term.Get(); t != nil {
					status = t.SearchStatus()
				}
				switch {
				case status.Total > 0:
					return fmt.Sprintf("%d of %d", status.Selected, status.Total)
				case status.Searching:
					return "Searching..."
				case sh.findQuery.Get() != "":
					return "No matches"
				default:
					return "0/0"
				}
			}, func(p theme.Palette) style.Color { return p.TextMuted })).Style(style.SingleLine(true), style.Padding(0, theme.Space4))

			paneIconButton("shell-find-prev-"+key, "chevron.left", "Previous match", false).
				OnClick(func() {
					if t := sh.term.Peek(); t != nil {
						t.SearchPrevious()
					}
				})
			paneIconButton("shell-find-next-"+key, "chevron.right", "Next match", false).
				OnClick(func() {
					if t := sh.term.Peek(); t != nil {
						t.SearchNext()
					}
				})
			paneIconButton("shell-find-close-"+key, "xmark", "Close find bar", false).
				OnClick(func() {
					sh.findOpen.Set(false)
					sh.findQuery.Set("")
					if t := sh.term.Peek(); t != nil {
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
	if sh == nil || sh.sessionID.Peek() == "" || st.Backend == nil || (sh.exited.Peek() && sh.exit.Peek().known) {
		after()
		return
	}
	id, hostID := sh.sessionID.Peek(), sh.hostID
	end := func() {
		after()
		m.endSession(st, id)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var res protocol.TerminalListResult
		err := st.Backend.Call(ctx, protocol.MethodTerminalList, protocol.TerminalListParams{HostID: hostID}, &res)
		running := ""
		if err == nil {
			for _, s := range res.Sessions {
				if s.ID == id {
					running = s.Foreground
				}
			}
		}
		m.postUI(st, func() {
			if running == "" {
				end()
				return
			}
			st.Confirm(fmt.Sprintf("End %s?", running), "It runs in this shell and ends with it.", "End Shell", end)
		})
	}()
}

// EndThreadShells ends the shells of a thread that is deleted.
func (m *Manager) EndThreadShells(st *state.AppState, threadID string) {
	if threadID == "" {
		return // another hub: its threads and shells stay
	}
	m.mu.Lock()
	var ids []string
	for key, sh := range m.shells {
		if id := sh.sessionID.Peek(); strings.HasPrefix(key, threadID+":") && id != "" && !sh.exited.Peek() {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.endSession(st, id)
	}
}

func (m *Manager) endSession(st *state.AppState, id string) {
	if st.Backend == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := st.Backend.Call(ctx, protocol.MethodTerminalClose, protocol.IDParams{ID: id}, nil)
		var rpcErr *protocol.RPCError
		if err == nil || errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
			return
		}
		m.postUI(st, func() { st.PushToast(state.ToastError, "The shell couldn't be ended", err.Error()) })
	}()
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
