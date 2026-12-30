package terminals

import (
	"io"
	"sync"
	"time"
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
	matched1       bool
	bracketedPaste bool
	appCursor      bool
	savedCursor    bool // appCursor, as a program saved it
}

func (s *decPrivateModeScanner) reset() {
	s.state = decScanGround
	s.curParam = 0
	s.hasDigit = false
	s.matched2004 = false
	s.matched1 = false
}

func (s *decPrivateModeScanner) match() {
	s.matched2004 = s.matched2004 || s.hasDigit && s.curParam == 2004
	s.matched1 = s.matched1 || s.hasDigit && s.curParam == 1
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
			case 'c': // the terminal starts anew
				s.appCursor, s.savedCursor = false, false
				s.state = decScanGround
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
				s.matched1 = false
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
				s.match()
				s.curParam = 0
				s.hasDigit = false
			case b == 'h' || b == 'l':
				s.match()
				if s.matched2004 {
					s.bracketedPaste = b == 'h'
				}
				if s.matched1 {
					s.appCursor = b == 'h'
				}
				s.reset()
			case b == 's' || b == 'r':
				if s.match(); s.matched1 && b == 's' {
					s.savedCursor = s.appCursor
				} else if s.matched1 {
					s.appCursor = s.savedCursor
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
	keys          *shellKeys // nil without Target.ScreenKeys
	replay        *replayFilter

	// Reading waits for the first size, if there is ready: what the shell sent
	// before would be drawn 80 columns wide, and be garbled in a narrower view.
	ready     chan struct{}
	readyOnce sync.Once
	begun     bool // for Read alone
}

// sizeWait is how long that takes at most, as for a view that isn't shown.
const sizeWait = 500 * time.Millisecond

func (w *shellReadinessConn) begin() {
	if w.ready != nil {
		w.readyOnce.Do(func() { close(w.ready) })
	}
}

var (
	_ io.ReadWriteCloser                  = (*shellReadinessConn)(nil)
	_ interface{ Resize(int, int) error } = (*shellReadinessConn)(nil)
)

func (w *shellReadinessConn) Read(p []byte) (int, error) {
	if w.ready != nil && !w.begun {
		select {
		case <-w.ready:
		case <-time.After(sizeWait):
			w.begin()
		}
		w.begun = true
	}
	if w.notifyPending {
		w.notifyPending = false
		if w.onApplied != nil {
			w.onApplied(w.sawOutput, w.scanner.bracketedPaste)
		}
	}
	if w.replay != nil {
		w.replay.reads(false) // the terminal is done with the last output
	}
	n, err := w.conn.Read(p)
	if n > 0 && w.replay != nil {
		if c, ok := w.conn.(interface{ Shown() bool }); ok {
			w.replay.reads(c.Shown())
		}
	}
	if n > 0 {
		prevSaw := w.sawOutput
		prevBracketed := w.scanner.bracketedPaste
		w.sawOutput = true
		w.scanner.feed(p[:n])
		if w.keys != nil {
			w.keys.appCursor.Store(w.scanner.appCursor)
		}
		if !prevSaw || w.scanner.bracketedPaste != prevBracketed {
			w.notifyPending = true
		}
	}
	return n, err
}

func (w *shellReadinessConn) Write(p []byte) (int, error) {
	if w.replay != nil && w.replay.drops(p) {
		return len(p), nil
	}
	if w.keys != nil {
		return w.keys.Write(p)
	}
	return w.conn.Write(p)
}

func (w *shellReadinessConn) Close() error {
	w.begin()
	if w.replay != nil {
		w.replay.use(nil)
	}
	if w.keys != nil {
		w.keys.stop(io.ErrClosedPipe)
	}
	return w.conn.Close()
}

func (w *shellReadinessConn) Resize(cols, rows int) error {
	defer w.begin()
	if r, ok := w.conn.(interface{ Resize(cols, rows int) error }); ok {
		return r.Resize(cols, rows)
	}
	return nil
}
