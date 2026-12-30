package client

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	// maxTerminalWriteChunk matches the daemon PTY MAX_INPUT_BYTES (64 KiB).
	maxTerminalWriteChunk = 64 * 1024
	// defaultTerminalAckBatch acknowledges every chunk. The daemon stops at 8
	// chunks or 64 KiB without an acknowledgement, and in a flood four chunks
	// are more than that: both would wait for each other for good.
	defaultTerminalAckBatch = 1
	// defaultTerminalWriteTimeout bounds individual write/resize RPC calls.
	defaultTerminalWriteTimeout = 10 * time.Second
)

// TerminalConnOptions configures a TerminalConn attached to a daemon PTY session.
type TerminalConnOptions struct {
	// TerminalID is the daemon PTY session ID to attach to (required).
	TerminalID string
	// ClientID uniquely identifies this viewer for input deduplication and multi-viewer sizing.
	// When empty, a random UUID is generated.
	ClientID string
	// AfterSeq resumes replay from the daemon's 1 MiB ring buffer after this sequence number.
	AfterSeq int64
	// Cols and Rows optionally announce the initial viewport size on attach.
	Cols int
	Rows int
	// AckBatch controls how many output chunks trigger a credit ACK (default 1).
	AckBatch int
	// WriteTimeout bounds each terminal.write and terminal.resize RPC (default 10s).
	WriteTimeout time.Duration
}

// TerminalConn adapts a daemon-managed PTY session over NDJSON RPC into an
// io.ReadWriteCloser with Resize(cols, rows int) error so it can be passed
// directly into MyGo v0.10.0 plugins/terminal.New(terminal.Options{Conn: conn}).
//
// Closing TerminalConn detaches the viewer by canceling its terminal.attach
// stream without killing the daemon PTY session (detach != close).
type TerminalConn struct {
	client       *Client
	terminalID   string
	clientID     string
	stream       *Stream
	ackBatch     int
	writeTimeout time.Duration

	readMu     sync.Mutex
	pendingBuf []byte
	unacked    int
	shown      bool // see Shown

	writeMu  sync.Mutex
	inputSeq uint64

	lastSeq  atomic.Int64
	exitMu   sync.Mutex
	hasExit  bool
	missing  bool
	exitCode int

	closed    atomic.Bool
	closeOnce sync.Once
}

// Compile-time check that TerminalConn satisfies io.ReadWriteCloser and MyGo's
// plugins/terminal Resizer convention.
var (
	_ io.ReadWriteCloser = (*TerminalConn)(nil)
	_ interface {
		Resize(cols, rows int) error
	} = (*TerminalConn)(nil)
)

// OpenTerminalConn opens a TerminalConn backed by this Client.
func (c *Client) OpenTerminalConn(ctx context.Context, opts TerminalConnOptions) (*TerminalConn, error) {
	return NewTerminalConn(ctx, c, opts)
}

// NewTerminalConn attaches to a daemon PTY session via terminal.attach and
// returns a TerminalConn ready for MyGo plugins/terminal.
func NewTerminalConn(ctx context.Context, c *Client, opts TerminalConnOptions) (*TerminalConn, error) {
	if c == nil {
		return nil, errors.New("client is required")
	}
	if strings.TrimSpace(opts.TerminalID) == "" {
		return nil, errors.New("terminalID is required")
	}
	if opts.ClientID == "" {
		opts.ClientID = uuid.NewString()
	}
	if opts.AckBatch <= 0 {
		opts.AckBatch = defaultTerminalAckBatch
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = defaultTerminalWriteTimeout
	}

	stream, err := c.TerminalAttach(ctx, protocol.TerminalAttachParams{
		TerminalID: opts.TerminalID,
		AfterSeq:   opts.AfterSeq,
		Cols:       opts.Cols,
		Rows:       opts.Rows,
		ClientID:   opts.ClientID,
	})
	if err != nil {
		return nil, fmt.Errorf("attach terminal %s: %w", opts.TerminalID, err)
	}

	tc := &TerminalConn{
		client:       c,
		terminalID:   opts.TerminalID,
		clientID:     opts.ClientID,
		stream:       stream,
		ackBatch:     opts.AckBatch,
		writeTimeout: opts.WriteTimeout,
	}
	tc.lastSeq.Store(opts.AfterSeq)
	return tc, nil
}

// TerminalID returns the attached daemon PTY session ID.
func (t *TerminalConn) TerminalID() string {
	return t.terminalID
}

// ClientID returns the viewer client ID used for input deduplication and sizing.
func (t *TerminalConn) ClientID() string {
	return t.clientID
}

// LastSeq returns the highest TerminalEvent sequence number observed so far.
func (t *TerminalConn) LastSeq() int64 {
	return t.lastSeq.Load()
}

// ExitCode returns the PTY exit code if a TerminalEventExit was received.
func (t *TerminalConn) ExitCode() (int, bool) {
	t.exitMu.Lock()
	defer t.exitMu.Unlock()
	return t.exitCode, t.hasExit
}

// Shown says that a viewer was sent the output of the last Read before: it is a
// replay. Only the reader may ask.
func (t *TerminalConn) Shown() bool { return t.shown }

// Missing says that the daemon answered that it knows no such session. It
// answers that on the stream, after the attach.
func (t *TerminalConn) Missing() bool {
	t.exitMu.Lock()
	defer t.exitMu.Unlock()
	return t.missing
}

// Read reads decoded PTY output bytes from the attached terminal stream.
// It returns io.EOF cleanly when the PTY exits or TerminalConn is closed.
func (t *TerminalConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	t.readMu.Lock()
	defer t.readMu.Unlock()

	if len(t.pendingBuf) > 0 {
		n := copy(p, t.pendingBuf)
		if n == len(t.pendingBuf) {
			t.pendingBuf = t.pendingBuf[:0]
		} else {
			t.pendingBuf = t.pendingBuf[n:]
		}
		return n, nil
	}

	if t.closed.Load() {
		return 0, io.EOF
	}

	for {
		var ev protocol.TerminalEvent
		ok, err := t.stream.Next(&ev)
		if err != nil {
			if t.closed.Load() {
				return 0, io.EOF
			}
			var rpcErr *protocol.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
				t.exitMu.Lock()
				t.missing = true
				t.exitMu.Unlock()
			}
			return 0, err
		}
		if !ok {
			return 0, io.EOF
		}

		if ev.Seq > t.lastSeq.Load() {
			t.lastSeq.Store(ev.Seq)
		}

		t.unacked++
		if t.unacked >= t.ackBatch {
			credits := t.unacked
			t.unacked = 0
			_ = t.stream.Ack(credits)
		}

		switch ev.Kind {
		case protocol.TerminalEventExit:
			t.exitMu.Lock()
			t.hasExit = true
			if ev.ExitCode != nil {
				t.exitCode = *ev.ExitCode
			}
			t.exitMu.Unlock()
			_ = t.Close()
			return 0, io.EOF

		case protocol.TerminalEventData, protocol.TerminalEventResync, "":
			if ev.DataBase64 == "" {
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(ev.DataBase64)
			if err != nil {
				return 0, fmt.Errorf("decode terminal data (seq=%d): %w", ev.Seq, err)
			}
			if len(decoded) == 0 {
				continue
			}
			t.shown = ev.Shown
			n := copy(p, decoded)
			if n < len(decoded) {
				t.pendingBuf = append(t.pendingBuf[:0], decoded[n:]...)
			}
			return n, nil
		}
	}
}

// Write sends keystrokes or pasted bytes to the daemon PTY in strict FIFO order,
// chunking payloads above 64 KiB and tagging each chunk with a monotonic InputSeq.
func (t *TerminalConn) Write(p []byte) (int, error) {
	if t.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}

	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	if t.closed.Load() {
		return 0, io.ErrClosedPipe
	}

	written := 0
	for written < len(p) {
		end := min(written+maxTerminalWriteChunk, len(p))
		chunk := p[written:end]
		t.inputSeq++
		seq := t.inputSeq

		ctx, cancel := context.WithTimeout(context.Background(), t.writeTimeout)
		_, err := t.client.TerminalWrite(ctx, protocol.TerminalWriteParams{
			TerminalID: t.terminalID,
			DataBase64: base64.StdEncoding.EncodeToString(chunk),
			ClientID:   t.clientID,
			InputSeq:   seq,
		})
		cancel()
		if err != nil {
			return written, err
		}
		written = end
	}
	return written, nil
}

// Resize reports the terminal viewport dimensions (cols x rows) to the daemon.
// It satisfies MyGo plugins/terminal's optional Resizer interface on Options.Conn.
func (t *TerminalConn) Resize(cols, rows int) error {
	if t.closed.Load() {
		return io.ErrClosedPipe
	}
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}

	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	if t.closed.Load() {
		return io.ErrClosedPipe
	}

	ctx, cancel := context.WithTimeout(context.Background(), t.writeTimeout)
	defer cancel()

	_, err := t.client.TerminalResize(ctx, protocol.TerminalResizeParams{
		TerminalID: t.terminalID,
		Cols:       cols,
		Rows:       rows,
		ClientID:   t.clientID,
	})
	return err
}

// Close detaches this viewer by canceling the terminal.attach stream without
// closing or killing the underlying daemon PTY session.
func (t *TerminalConn) Close() error {
	var err error
	t.closeOnce.Do(func() {
		t.closed.Store(true)
		err = t.stream.Cancel()
	})
	return err
}
