package hosts_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// deafConn hears nothing more once it is a WebSocket, if deaf is set.
type deafConn struct {
	net.Conn
	deaf      *atomic.Bool
	upgraded  atomic.Bool
	closeOnce sync.Once
	closed    chan struct{}
}

func (c *deafConn) Read(p []byte) (int, error) {
	if c.upgraded.Load() && c.deaf.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Read(p)
	if bytes.Contains(p[:n], []byte("101 Switching")) {
		c.upgraded.Store(true)
	}
	return n, err
}

func (c *deafConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// A machine that hangs right after its WebSocket opened doesn't show as online.
func TestAMachineThatHangsDuringConnectIsNotOnline(t *testing.T) {
	novad := startTestDaemon(t, "box")
	var deaf atomic.Bool
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub", PeerSilence: 900 * time.Millisecond,
		SecretLookup: func(string) (string, map[string]string, string, error) { return novad.Tokens().Full, nil, "", nil },
		HTTPClient: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := new(net.Dialer).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &deafConn{Conn: conn, deaf: &deaf, closed: make(chan struct{})}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect, HTTPURL: novad.URL()}); err != nil {
		t.Fatal(err)
	}
	status := func() protocol.Host {
		h, err := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: "box"})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	deaf.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := mgr.Connect(ctx, "box"); err == nil || ctx.Err() != nil {
		t.Errorf("connect: %v, %v", err, ctx.Err())
	}
	if h := status(); h.Status != protocol.HostStatusError || h.LastError == "" {
		t.Errorf("it shows as %s %q", h.Status, h.LastError)
	}
	deaf.Store(false)
	if _, err := mgr.Connect(t.Context(), "box"); err != nil || status().Status != protocol.HostStatusOnline {
		t.Errorf("once it goes on: %v, %s", err, status().Status)
	}
}
