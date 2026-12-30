package server_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/portcarry"
	"glitched-nova/internal/protocol"
)

func devServer(t *testing.T) int {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_, msg, _ := ws.Read(r.Context())
			_ = ws.Write(r.Context(), websocket.MessageText, append([]byte("echo "), msg...))
			return
		}
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %d", strings.Repeat("x", 300_000), len(body))
	}))
	t.Cleanup(ts.Close)
	u, _ := url.Parse(ts.URL)
	p, _ := strconv.Atoi(u.Port())
	return p
}

func carry(t *testing.T, c *client.Client, hostID string, port int) (*portcarry.Carrier, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := portcarry.Listen(ctx, port, func(ctx context.Context) (net.Conn, error) {
		ws, err := c.DialPath(ctx, portcarry.Path(hostID, port))
		if err != nil {
			return nil, err
		}
		return portcarry.Conn(ctx, ws), nil
	})
	if got != nil {
		t.Cleanup(got.Close)
	}
	return got, err
}

// checkCarried asks the server through the port here: big answers, many at
// once, and a WebSocket as dev servers use to reload pages.
func checkCarried(t *testing.T, here int) {
	t.Helper()
	at := "127.0.0.1:" + strconv.Itoa(here)
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() {
			res, err := hc.Post("http://"+at+"/", "text/plain", strings.NewReader(strings.Repeat("y", 200_000)))
			if err == nil {
				var raw []byte
				raw, err = io.ReadAll(res.Body)
				_ = res.Body.Close()
				if err == nil && (len(raw) != 300_007 || !strings.HasSuffix(string(raw), "x 200000")) {
					err = fmt.Errorf("%d bytes came", len(raw))
				}
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://"+at+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(ctx, websocket.MessageText, []byte("hi"))
	if _, msg, err := ws.Read(ctx); err != nil || string(msg) != "echo hi" {
		t.Errorf("the WebSocket: %q, %v", msg, err)
	}
}

// A server that listens only on the hub's machine is reached through the hub (263).
func TestPortIsCarriedOver(t *testing.T) {
	srv := startTestServer(t)
	port := devServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	c, err := carry(t, user, "", port)
	if err != nil {
		t.Fatal(err)
	}
	if c.Port() == port {
		t.Fatal("it took the port of a server that is here")
	}
	checkCarried(t, c.Port())
	c.Close()
	if conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(c.Port())); err == nil {
		_ = conn.Close()
		t.Error("it still listens after its end")
	}
}

// Nobody but the user's own apps gets there, and a port where nothing answers
// is said to be so (263).
func TestPortCarryRefuses(t *testing.T) {
	srv := startTestServer(t)
	port := devServer(t)
	if _, err := carry(t, newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent), "", port); err == nil || !strings.Contains(err.Error(), "got 403") {
		t.Errorf("an agent: %v", err)
	}
	get := func(edit func(*http.Request)) int {
		req, _ := http.NewRequest("GET", srv.URL()+portcarry.Path("", port), nil)
		edit(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if got := get(func(*http.Request) {}); got != 401 {
		t.Errorf("without a token: %d", got)
	}
	if got := get(func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
		r.Header.Set("Origin", "https://evil.example")
	}); got != 403 {
		t.Errorf("from a web page: %d", got)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	free := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if _, err := carry(t, newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull), "", free); err == nil || !strings.Contains(err.Error(), "got 502") {
		t.Errorf("nothing there: %v", err)
	}
}

// The hub passes it on to a host that it is paired with (263).
func TestPortIsCarriedThroughTheHub(t *testing.T) {
	ctx := context.Background()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	code, err := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull).HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "peer", Transport: protocol.HostTransportDirect, Address: peer.URL(), PairCode: code.Code})
	if err != nil {
		t.Fatal(err)
	}
	c, err := carry(t, user, host.ID, devServer(t))
	if err != nil {
		t.Fatal(err)
	}
	checkCarried(t, c.Port())
}

// The ports of a host that the request names are that host's own, also when it
// knows of the thread only that it is elsewhere by now.
func TestPortsOfTheHostThatIsNamed(t *testing.T) {
	ctx := context.Background()
	hub, peer := startTestServer(t), startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	code, err := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull).HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "peer", Transport: protocol.HostTransportDirect, Address: peer.URL(), PairCode: code.Code})
	if err != nil {
		t.Fatal(err)
	}
	moved := store.CrewLink{ThreadID: "thr_moved", HostID: "far", CaptainID: "thr_captain", Title: "Moved"}
	if err := peer.Store().SaveCrewLink(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if err := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull).Call(ctx, protocol.MethodPortsList, protocol.PortsListParams{ThreadID: moved.ThreadID}, nil); err == nil {
		t.Fatal("the peer doesn't look for the thread elsewhere")
	}
	var got protocol.PortsListResult
	if err := user.Call(ctx, protocol.MethodPortsList, protocol.PortsListParams{HostID: host.ID, ThreadID: moved.ThreadID, WorktreePath: t.TempDir()}, &got); err != nil {
		t.Fatal(err)
	}
	for _, p := range got.Ports {
		if p.HostID != host.ID {
			t.Errorf("port %d is on %q", p.Port, p.HostID)
		}
	}
}
