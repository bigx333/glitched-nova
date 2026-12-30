package hosts_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// stallingConn takes nothing more once it is a WebSocket, if stall is set.
type stallingConn struct {
	net.Conn
	stall     *atomic.Bool
	upgraded  atomic.Bool
	closeOnce sync.Once
	closed    chan struct{}
}

func (c *stallingConn) Write(p []byte) (int, error) {
	if c.upgraded.Load() && c.stall.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	if bytes.Contains(p, []byte("Upgrade: websocket")) {
		c.upgraded.Store(true)
	}
	return c.Conn.Write(p)
}

func (c *stallingConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// A machine that stalls right after the connect holds its caller, and the
// others who want that machine, only as long as the caller waits. The stream
// of events then outlives the caller's context.
func TestConnectEndsWithItsCallerWhenTheMachineStalls(t *testing.T) {
	novad := startTestDaemon(t, "box")
	var stall atomic.Bool
	var events atomic.Int32
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub",
		SecretLookup: func(string) (string, map[string]string, string, error) { return novad.Tokens().Full, nil, "", nil },
		EventSink: func(ev protocol.RealtimeEvent) {
			if ev.Hint != nil && ev.Hint.Table == protocol.TableProjects && ev.Hint.Seq > 0 {
				events.Add(1)
			}
		},
		HTTPClient: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := new(net.Dialer).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &stallingConn{Conn: conn, stall: &stall, closed: make(chan struct{})}, nil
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

	stall.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	began := time.Now()
	if _, err := mgr.Connect(ctx, "box"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("connect to a machine that stalls: %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the caller waited %s, although it wanted to wait a second", took.Round(time.Second))
	}

	stall.Store(false)
	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := mgr.Connect(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	peer, err := mgr.PeerClient(ctx, "box") // Afterwards, this could connect anew.
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := peer.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "app", RootPath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); events.Load() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no events after the caller's context ended")
		}
	}
}
