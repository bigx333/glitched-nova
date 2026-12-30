package client

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// testLine is the network below a client. Its writes wait while it is blocked,
// as when the other side has stopped reading, and take perWrite each.
type testLine struct {
	perWrite time.Duration

	mu      sync.Mutex
	blocked chan struct{} // closed to go on; nil when open
	waiting chan struct{} // gets a value when a write starts to wait
}

func (l *testLine) block() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.blocked = make(chan struct{})
}

func (l *testLine) open() {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.blocked)
	l.blocked = nil
}

type lineConn struct {
	net.Conn
	line      *testLine
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *lineConn) Write(b []byte) (int, error) {
	c.line.mu.Lock()
	blocked := c.line.blocked
	c.line.mu.Unlock()
	if blocked != nil {
		select {
		case c.line.waiting <- struct{}{}:
		default:
		}
		select {
		case <-blocked:
		case <-c.closed:
			return 0, net.ErrClosed
		}
	}
	time.Sleep(c.line.perWrite)
	return c.Conn.Write(b)
}

func (c *lineConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func connectOver(t *testing.T, srv *mockDaemon, line *testLine, stall time.Duration) *Client {
	t.Helper()
	line.waiting = make(chan struct{}, 1)
	cfg := srv.bootstrap()
	c, err := New(Options{
		StaticConfig: &cfg,
		HTTPClient: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &lineConn{Conn: conn, line: line, closed: make(chan struct{})}, nil
		}}},
		InitialBackoff:    10 * time.Millisecond,
		WriteStallTimeout: stall,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// within fails the test when f still runs long after it should have returned.
func within(t *testing.T, what string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: still waiting", what)
		return nil
	}
}

func TestCallersLeaveAStuckWriteWithoutCuttingIt(t *testing.T) {
	t.Parallel()
	srv := newMockDaemon(t, "t")
	line := &testLine{}
	c := connectOver(t, srv, line, time.Minute)
	stream, err := c.Subscribe(t.Context(), protocol.MethodSubscribeThread, nil)
	if err != nil {
		t.Fatal(err)
	}

	line.block()
	ctx, cancel := context.WithCancel(t.Context())
	stuck := make(chan error, 1)
	// Large, so that a cut would leave part of it on the connection.
	go func() { stuck <- c.Call(ctx, "test.slow", strings.Repeat("x", 3*writeChunk), nil) }()
	<-line.waiting
	for what, f := range map[string]func(context.Context) error{
		"a call behind it": func(ctx context.Context) error { return c.Call(ctx, "test.slow", nil, nil) },
		"a subscription behind it": func(ctx context.Context) error {
			_, err := c.Subscribe(ctx, protocol.MethodSubscribeThread, nil)
			return err
		},
	} {
		err := within(t, what, func() error {
			short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			return f(short)
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s returned %v", what, err)
		}
		if !errors.Is(err, ErrNotSent) {
			t.Errorf("%s doesn't say that it never went out", what)
		}
	}
	_ = within(t, "ending a stream", stream.Cancel)
	cancel()
	if err := within(t, "the stuck call", func() error { return <-stuck }); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotSent) {
		t.Errorf("the stuck call returned %v", err)
	}

	line.open()
	if _, err := c.DaemonInfo(t.Context()); err != nil {
		t.Errorf("the next call: %v", err)
	}
	if n := srv.dialCount.Load(); n != 1 {
		t.Errorf("connected %d times, want the first connection to go on", n)
	}
	// The calls that never went out need no cancel.
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.cancels) != 2 || srv.cancels[0] != stream.ID() || srv.cancels[1] != stream.ID()+1 {
		t.Errorf("canceled %v, want the stream and the stuck call", srv.cancels)
	}
}

func TestConnectionWithStuckWritesIsReplaced(t *testing.T) {
	t.Parallel()
	srv := newMockDaemon(t, "t")
	line := &testLine{}
	c := connectOver(t, srv, line, 50*time.Millisecond)

	line.block()
	err := within(t, "a call without a limit", func() error { return c.Call(t.Context(), "test.slow", nil, nil) })
	if !errors.Is(err, ErrConnectionLost) || errors.Is(err, ErrNotSent) {
		t.Errorf("the call returned %v", err)
	}
	line.open()
	if err := within(t, "reconnecting", func() error { return c.ProbeOrReconnect(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DaemonInfo(t.Context()); err != nil {
		t.Errorf("a call on the new connection: %v", err)
	}
	if n := srv.dialCount.Load(); n != 2 {
		t.Errorf("connected %d times, want 2", n)
	}
}

func TestLargeMessageOverASlowLinkGoesThrough(t *testing.T) {
	t.Parallel()
	srv := newMockDaemon(t, "t")
	const stall = time.Second
	c := connectOver(t, srv, &testLine{perWrite: 4 * time.Millisecond}, stall)

	start := time.Now()
	if err := c.Call(t.Context(), "test.large", strings.Repeat("x", 80*writeChunk), nil); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < stall {
		t.Fatalf("took %s, which does not outlast the stall time", took)
	}
	if n := srv.dialCount.Load(); n != 1 {
		t.Errorf("connected %d times", n)
	}
}

// What can't have gone out says so, so that it is safe to send it again.
func TestWhatNeverWentOutSaysSo(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	for what, send := range map[string]func(c *Client, ctx context.Context, params any) error{
		"a call": func(c *Client, ctx context.Context, params any) error { return c.Call(ctx, "test.slow", params, nil) },
		"a subscription": func(c *Client, ctx context.Context, params any) error {
			_, err := c.Subscribe(ctx, protocol.MethodSubscribeThread, params)
			return err
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			line := &testLine{}
			c := connectOver(t, newMockDaemon(t, "t"), line, time.Minute)
			check := func(when string, err, want error) {
				t.Helper()
				if !errors.Is(err, ErrNotSent) || want != nil && !errors.Is(err, want) {
					t.Errorf("%s: %v, which says that nothing was sent: %t", when, err, errors.Is(err, ErrNotSent))
				}
			}
			check("after its time", send(c, ended, nil), context.DeadlineExceeded)
			check("with parameters that are none", send(c, t.Context(), make(chan int)), nil)

			// The connection breaks at a message, with another one behind it.
			line.block()
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- send(c, t.Context(), nil) }()
			<-line.waiting
			c.connMu.Lock()
			out := c.outbox
			c.connMu.Unlock()
			go func() { second <- send(c, t.Context(), nil) }()
			for queued := 0; queued == 0; time.Sleep(time.Millisecond) {
				out.mu.Lock()
				queued = len(out.queue)
				out.mu.Unlock()
			}
			out.cancel()
			if err := within(t, "the message that was going out", func() error { return <-first }); !errors.Is(err, ErrConnectionLost) || errors.Is(err, ErrNotSent) {
				t.Errorf("the message that was going out: %v", err)
			}
			check("behind a message that broke the connection", within(t, "the one behind it", func() error { return <-second }), ErrConnectionLost)
			line.open()

			_ = c.Close()
			check("on a closed client", send(c, t.Context(), nil), ErrClientClosed)
		})
	}
}

// A caller that gives up just as the connection breaks still hears whether its
// message went out.
func TestDropAfterTheConnectionBroke(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := &outbox{ctx: ctx, cancel: cancel, stall: time.Minute, sending: true} // its run is this one
	behind := o.post(nil)
	o.run()
	if !o.drop(behind) {
		t.Error("a message that never goes out may have gone out")
	}
	for err, want := range map[error]bool{nil: false, ErrConnectionLost: false} {
		m := &outMessage{sent: make(chan error, 1)}
		m.sent <- err
		if o.drop(m) != want {
			t.Errorf("one that ended with %v never went out", err)
		}
	}
	if o.drop(&outMessage{sent: make(chan error, 1)}) {
		t.Error("one that is going out never went out")
	}
}
