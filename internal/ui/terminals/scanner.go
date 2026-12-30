package terminals

import "io"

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
