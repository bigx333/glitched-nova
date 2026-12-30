// Package portcarry carries the port of a server on another machine over to
// this one, through the connection to its hub, as `ssh -L` does. Both ends
// are on the loopback interface.
package portcarry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Path is the hub's WebSocket route to the port of a host that it knows, or
// its own for "".
func Path(hostID string, port int) string {
	p := "/api/ports/" + strconv.Itoa(port)
	if hostID != "" {
		p += "/" + hostID
	}
	return p
}

// Conn adapts ws for Join.
func Conn(ctx context.Context, ws *websocket.Conn) net.Conn {
	return websocket.NetConn(ctx, ws, websocket.MessageBinary)
}

// DialLocal connects to a server that listens on this machine only.
func DialLocal(ctx context.Context, port int) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		if c6, err6 := d.DialContext(ctx, "tcp", net.JoinHostPort("::1", strconv.Itoa(port))); err6 == nil {
			return c6, nil
		}
	}
	return c, err
}

// Join carries bytes both ways until one side ends, and closes both.
func Join(a, b net.Conn) {
	var wg sync.WaitGroup
	for _, way := range [][2]net.Conn{{a, b}, {b, a}} {
		wg.Go(func() {
			_, _ = io.Copy(way[0], way[1])
			_ = way[0].Close()
			_ = way[1].Close()
		})
	}
	wg.Wait()
}

// Carrier listens on this machine for one port of another.
type Carrier struct {
	ln     net.Listener
	cancel context.CancelFunc
}

// Listen carries port over: dial connects to it. It takes the same number
// here if that is free, as pages often name their own address.
func Listen(ctx context.Context, port int, dial func(context.Context) (net.Conn, error)) (*Carrier, error) {
	ln, err := listenFor(ctx, port, dial)
	if err != nil {
		return nil, err
	}
	run, cancel := context.WithCancel(context.Background())
	c := &Carrier{ln: ln, cancel: cancel}
	go func() {
		for {
			here, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			} else if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			go func() {
				there, err := dial(run)
				if err != nil {
					_ = here.Close()
					return
				}
				stop := context.AfterFunc(run, func() { _ = here.Close(); _ = there.Close() })
				defer stop()
				Join(here, there)
			}()
		}
	}()
	return c, nil
}

// listenFor takes a port here for the one that dial connects to.
func listenFor(ctx context.Context, port int, dial func(context.Context) (net.Conn, error)) (net.Listener, error) {
	// Nothing is shown for a server that can't be reached.
	first, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	_ = first.Close()
	ln, err := listenAt(port)
	if err != nil {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, fmt.Errorf("carry port %d over: %w", port, err)
		}
	}
	return ln, nil
}

// listenAt takes the port, unless a server of this machine has it: one that
// listens on all addresses, or on IPv6 only, leaves 127.0.0.1 free.
func listenAt(port int) (net.Listener, error) {
	if c, err := DialLocal(context.Background(), port); err == nil {
		_ = c.Close()
		return nil, fmt.Errorf("port %d is taken", port)
	}
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// Port is where it listens here.
func (c *Carrier) Port() int { return c.ln.Addr().(*net.TCPAddr).Port }

// Close ends it with all its connections.
func (c *Carrier) Close() {
	c.cancel()
	_ = c.ln.Close()
}
