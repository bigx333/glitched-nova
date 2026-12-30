// Package terminals runs the shells of a hub's machines in a terminal, for the
// desktop's panes and the phone's pages. The shell itself is the daemon's: a
// Session shows one, and closing it leaves the shell running.
package terminals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	readyFallbackDelay = 1500 * time.Millisecond
	outputSettleDelay  = 250 * time.Millisecond
)

// Opener opens or attaches to a daemon-backed PTY connection suitable for
// MyGo's plugins/terminal.Options{Conn: conn}. It returns the stream, the
// resolved daemon session ID, and any error.
type Opener func(ctx context.Context, workspaceRoot, existingSessionID string) (io.ReadWriteCloser, string, error)

// Target is the shell that a Session attaches to, and how it is shown.
type Target struct {
	Open      Opener
	Root      string // the folder a new shell starts in
	HostID    string
	SessionID string // the shell to come back to, or "" for a new one

	Dir         string // Root, if it is a folder of this computer
	FontSize    float32
	OptionAsAlt bool
	OpenLink    func(link string) bool

	Ctx  *ui.Context
	Post func(fn func()) // runs fn on the UI thread; required
}

type readiness uint8

const (
	waiting readiness = iota
	readyPlain
	readyBracket
)

// Session is a shell as one view shows it. Its methods are for the UI thread
// alone: two calls of Attach at once would open two shells.
type Session struct {
	mu sync.Mutex

	termPtr        *terminal.Terminal
	attachGen      uint64
	ready          readiness
	bracketedPaste bool
	pendingCmd     string
	hasPendingCmd  bool
	wantFocus      bool
	readyTimer     *time.Timer
	readyTimerGen  uint64
	root           string
	hostID         string
	attempted      bool

	Term       *ui.Signal[*terminal.Terminal]
	ID         *ui.Signal[string] // the daemon's, of the shell
	Connecting *ui.Signal[bool]
	Exited     *ui.Signal[bool]
	Exit       *ui.Signal[Exit]
	Err        *ui.Signal[string] // why it couldn't be attached
	Search     *ui.Signal[terminal.SearchStatus]
	View       ui.Element // of Term, while it is shown
}

func New() *Session {
	return &Session{
		Term:       ui.NewSignal[*terminal.Terminal](nil),
		ID:         ui.NewSignal(""),
		Connecting: ui.NewSignal(false),
		Exited:     ui.NewSignal(false),
		Exit:       ui.NewSignal(Exit{}),
		Err:        ui.NewSignal(""),
		Search:     ui.NewSignalFunc(terminal.SearchStatus{}, func(a, b terminal.SearchStatus) bool { return a == b }),
	}
}

// Exit is how a shell ended. The zero value is one whose end nobody told
// of: the link broke, and the shell may still run.
type Exit struct {
	Known bool
	Code  int // -1: a signal ended it, or the daemon couldn't tell
}

func (e Exit) Label() string {
	switch {
	case !e.Known:
		return "Disconnected"
	case e.Code < 0:
		return "Exited (signal)"
	}
	return fmt.Sprintf("Exited (%d)", e.Code)
}

func (e Exit) Tone() theme.Tone {
	if e.Known && e.Code != 0 {
		return theme.ToneDanger
	}
	return theme.ToneWarning
}

// Ended says that the shell itself is known to have ended, and not only the
// link to it.
func (s *Session) Ended() bool { return s.Exited.Peek() && s.Exit.Peek().Known }

// HostID is the machine that the shell was last attached on.
func (s *Session) HostID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostID
}

// Unattached says that nothing is shown and nothing on its way, and that it
// wasn't tried yet for this folder and machine.
func (s *Session) Unattached(root, hostID string) bool {
	s.mu.Lock()
	changed := (root != "" && root != s.root) || (hostID != "" && hostID != s.hostID)
	attempted := s.attempted
	s.mu.Unlock()
	return s.Term.Peek() == nil && !s.Connecting.Peek() && (!attempted || changed)
}

// Retry lets Unattached say so again.
func (s *Session) Retry() {
	s.mu.Lock()
	s.attempted = false
	s.mu.Unlock()
}

func (s *Session) stopReadyTimerLocked() {
	s.readyTimerGen++
	if s.readyTimer != nil {
		s.readyTimer.Stop()
		s.readyTimer = nil
	}
}

// Detach ends the link and the view's terminal. The shell runs on.
func (s *Session) Detach() {
	s.detach(true)
}

func (s *Session) detachKeepPending() {
	s.detach(false)
}

func (s *Session) detach(clearPending bool) {
	s.mu.Lock()
	s.attachGen++
	s.stopReadyTimerLocked()
	s.ready = waiting
	s.bracketedPaste = false
	if clearPending {
		s.pendingCmd = ""
		s.hasPendingCmd = false
		s.wantFocus = false
	}
	t := s.termPtr
	s.termPtr = nil
	s.mu.Unlock()
	s.Term.Set(nil)
	s.Connecting.Set(false)
	if t != nil {
		_ = t.Close()
	}
}

// Stage types cmd into the shell, now or once it is ready for it, and gives it
// the keyboard. It returns false if there is no shell to type into: attach one.
func (s *Session) Stage(c *ui.Context, cmd string) bool {
	exited, connecting := s.Exited.Peek(), s.Connecting.Peek()
	s.mu.Lock()
	s.pendingCmd = cmd
	s.hasPendingCmd = true
	s.wantFocus = true
	needReconnect := exited || (s.termPtr == nil && !connecting && s.attempted)
	s.mu.Unlock()
	if needReconnect {
		return false
	}
	s.flush(c)
	return true
}

// Flush types what is staged, if the shell is ready for it.
func (s *Session) Flush(c *ui.Context) {
	if !s.Exited.Peek() {
		s.flush(c)
	}
}

// Reattach makes way for another Attach that types what is staged. It returns
// the shell to attach to: the one it had, or "" for a new one if that is known
// to have ended.
func (s *Session) Reattach() string {
	id := ""
	if !s.Ended() {
		id = s.ID.Peek()
	}
	s.detachKeepPending()
	s.Retry()
	s.ID.Set(id)
	return id
}

func (s *Session) armReadyTimerLocked(t Target, gen uint64, delay time.Duration) {
	s.stopReadyTimerLocked()
	s.readyTimerGen++
	timerGen := s.readyTimerGen
	s.readyTimer = time.AfterFunc(delay, func() {
		t.Post(func() {
			s.mu.Lock()
			if s.attachGen != gen || s.readyTimerGen != timerGen {
				s.mu.Unlock()
				return
			}
			s.readyTimer = nil
			if s.ready == waiting {
				s.ready = readyPlain
			}
			s.mu.Unlock()
			s.flush(t.Ctx)
		})
	})
}

func (s *Session) flush(c *ui.Context) {
	s.mu.Lock()
	if !s.hasPendingCmd || s.ready == waiting || s.termPtr == nil {
		s.mu.Unlock()
		return
	}
	cmd := s.pendingCmd
	bracketed := s.bracketedPaste
	wantFocus := s.wantFocus
	t := s.termPtr
	s.pendingCmd = ""
	s.hasPendingCmd = false
	s.wantFocus = false
	s.mu.Unlock()

	if s.Exited.Peek() {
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
			if s.View.Valid() {
				s.View.Focus()
			}
		}
		if c != nil {
			c.Post(focusFn)
		} else {
			focusFn()
		}
	}
}

// Attach connects to the shell of t in the background.
func (s *Session) Attach(t Target) {
	s.mu.Lock()
	if s.Connecting.Peek() {
		s.mu.Unlock()
		return
	}
	s.attempted = true
	s.root = t.Root
	s.hostID = t.HostID
	s.attachGen++
	gen := s.attachGen
	s.stopReadyTimerLocked()
	s.ready = waiting
	s.bracketedPaste = false
	s.mu.Unlock()

	s.Connecting.Set(true)
	s.Exited.Set(false)
	s.Err.Set("")

	if t.Open == nil {
		s.Connecting.Set(false)
		s.Err.Set("Daemon terminal bridge not connected")
		return
	}

	go func() {
		conn, sessionID, err := t.Open(context.Background(), t.Root, t.SessionID)
		if err != nil {
			t.Post(func() {
				s.mu.Lock()
				stale := s.attachGen != gen
				s.mu.Unlock()
				if stale {
					return
				}
				s.Connecting.Set(false)
				s.Err.Set(err.Error())
			})
			return
		}
		s.mu.Lock()
		stale := s.attachGen != gen
		s.mu.Unlock()
		if stale {
			_ = conn.Close()
			return
		}

		wrappedConn := &shellReadinessConn{
			conn: conn,
			onApplied: func(sawOut, bracketed bool) {
				t.Post(func() {
					s.mu.Lock()
					if s.attachGen != gen {
						s.mu.Unlock()
						return
					}
					s.bracketedPaste = bracketed
					if bracketed {
						s.ready = readyBracket
						s.stopReadyTimerLocked()
						s.mu.Unlock()
						s.flush(t.Ctx)
						return
					}
					if s.ready == readyBracket {
						s.ready = readyPlain
						s.mu.Unlock()
						return
					}
					if sawOut && s.ready == waiting {
						s.armReadyTimerLocked(t, gen, outputSettleDelay)
					}
					s.mu.Unlock()
				})
			},
		}

		term, err := terminal.New(terminal.Options{
			Conn:             wrappedConn,
			Dir:              t.Dir,
			ShellIntegration: true,
			OptionAsAlt:      t.OptionAsAlt,
			Font:             terminal.Font{Size: t.FontSize},
			OnExit: func(int) {
				// The terminal has no program of its own, so the connection
				// knows how it ended.
				var end Exit
				if told, ok := conn.(interface{ ExitCode() (int, bool) }); ok {
					end.Code, end.Known = told.ExitCode()
				}
				t.Post(func() {
					s.mu.Lock()
					if s.attachGen != gen {
						s.mu.Unlock()
						return
					}
					s.stopReadyTimerLocked()
					s.mu.Unlock()
					s.Exited.Set(true)
					s.Exit.Set(end)
				})
			},
			OnSearch: func(status terminal.SearchStatus) {
				t.Post(func() {
					s.mu.Lock()
					stale := s.attachGen != gen
					s.mu.Unlock()
					if stale {
						return
					}
					s.Search.Set(status)
				})
			},
			OpenLink: t.OpenLink,
		})
		if err != nil {
			_ = wrappedConn.Close()
			t.Post(func() {
				s.mu.Lock()
				stale := s.attachGen != gen
				if !stale {
					s.stopReadyTimerLocked()
				}
				s.mu.Unlock()
				if stale {
					return
				}
				s.Connecting.Set(false)
				s.Err.Set(err.Error())
			})
			return
		}

		t.Post(func() {
			s.mu.Lock()
			if s.attachGen != gen {
				s.mu.Unlock()
				_ = term.Close()
				return
			}
			old := s.termPtr
			s.termPtr = term
			readyNow := s.ready != waiting
			if !readyNow && s.readyTimer == nil {
				s.armReadyTimerLocked(t, gen, readyFallbackDelay)
			}
			s.mu.Unlock()
			s.Term.Set(term)
			s.ID.Set(sessionID)
			s.Connecting.Set(false)
			s.Err.Set("")
			if old != nil {
				_ = old.Close()
			}
			if readyNow {
				s.flush(t.Ctx)
			}
		})
	}()
}

// AskAndEnd ends the shell with that ID on a machine, and calls ending just
// before. The user is asked first if the machine names a program that runs in
// it, but not if the machine doesn't answer.
func AskAndEnd(st *state.AppState, id, hostID string, post func(fn func()), ending func()) {
	end := func() {
		ending()
		End(st, id, post)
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
		post(func() {
			if running == "" {
				end()
				return
			}
			st.Confirm(fmt.Sprintf("End %s?", running), "It runs in this shell and ends with it.", "End Shell", end)
		})
	}()
}

// End ends the shell with that ID and what runs in it. Detaching would leave it
// running, out of reach and holding its ports.
func End(st *state.AppState, id string, post func(fn func())) {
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
		post(func() { st.PushToast(state.ToastError, "The shell couldn't be ended", err.Error()) })
	}()
}
