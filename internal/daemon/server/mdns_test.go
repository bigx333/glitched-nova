package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

func TestServeMDNSConnRepliesUnicastOnQU(t *testing.T) {
	t.Parallel()
	srvConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen server udp: %v", err)
	}
	defer srvConn.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveMDNSConn(ctx, srvConn, nil, func() (client.MDNSAnnouncement, bool) {
			return client.MDNSAnnouncement{
				Instance:     "Praetor",
				Name:         "Praetor",
				HostID:       "host-praetor-mdns",
				Port:         3773,
				TailscaleDNS: "praetor.tail1f7c6.ts.net",
				TailscaleIP:  "100.65.136.8",
				TailscaleURL: "http://praetor.tail1f7c6.ts.net:3773",
				LANIP:        "127.0.0.1",
				Version:      "0.1.0",
				PairingMode:  true,
			}, true
		})
	}()

	cliConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client udp: %v", err)
	}
	defer cliConn.Close()

	query, err := client.EncodeMDNSQuery(client.NovaMDNSService, true)
	if err != nil {
		t.Fatalf("encode query: %v", err)
	}
	if _, err := cliConn.WriteToUDP(query, srvConn.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatalf("send query: %v", err)
	}

	_ = cliConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := cliConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("read unicast mDNS reply: %v", err)
	}

	ann, ok := client.ParseMDNSResponse(buf[:n], "127.0.0.1")
	if !ok {
		t.Fatal("failed to parse mDNS reply")
	}
	if ann.HostID != "host-praetor-mdns" || ann.Port != 3773 || ann.TailscaleURL != "http://praetor.tail1f7c6.ts.net:3773" || !ann.PairingMode {
		t.Fatalf("unexpected mDNS reply: %+v", ann)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveMDNSConn did not exit after cancel")
	}
}

// Shutdown closes the connections that it finds. One over Tailscale that is only
// being added then must not stay open on the closed daemon.
func TestShutdownRefusesALateTailscaleConnection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv, err := New(Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		srv.shutting.Store(false) // Only the test had set it.
		_ = srv.Shutdown(context.Background())
	}()
	if err := srv.attachCompanionListener("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}

	srv.connsMu.Lock() // As Shutdown does to look for connections.
	ws, _, err := websocket.Dial(ctx, "ws://"+srv.TailscaleAddr()+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"X-Nova-Token": {srv.Tokens().Full}}})
	if err != nil {
		srv.connsMu.Unlock()
		t.Fatal(err)
	}
	defer ws.CloseNow()
	// The connection is about to be added once it holds mu and waits for connsMu.
	for held := 0; held < 20 && ctx.Err() == nil; time.Sleep(time.Millisecond) {
		if srv.mu.TryLock() {
			srv.mu.Unlock()
			held = 0
		} else {
			held++
		}
	}
	srv.shutting.Store(true)
	srv.connsMu.Unlock()

	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Errorf("the late connection ended with %v, want it closed by the daemon", err)
	}
	srv.connsMu.Lock()
	defer srv.connsMu.Unlock()
	if n := len(srv.conns); n != 0 {
		t.Errorf("the closing daemon has %d connections, want none", n)
	}
}

func TestAttachTailscaleCompanionListenerAuthAndShutdown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := New(Config{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		Version:        "0.1.0-ts-companion",
		SkipWriteFiles: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = srv.Shutdown(sCtx)
	}()

	// attachTailscaleListener must reject wildcard, loopback, and LAN addresses before binding.
	for _, bad := range []string{"0.0.0.0:28480", ":28480", "[::]:28480", "192.168.1.10:28480", "10.0.0.5:28480", "127.0.0.1:28480"} {
		if err := srv.attachTailscaleListener(bad); err == nil {
			t.Fatalf("attachTailscaleListener(%q) succeeded, want rejection", bad)
		}
	}
	if err := validateTailscaleBindAddr("100.65.136.8:28480"); err != nil {
		t.Fatalf("validateTailscaleBindAddr(100.65.136.8:28480) failed: %v", err)
	}
	// StrictListenAddr (--listen 127.0.0.1:28480) must disable auto-binding the companion listener.
	strictSrv := &Server{cfg: Config{StrictListenAddr: true}}
	if strictSrv.shouldAutoBindTailscale(28480) {
		t.Fatal("shouldAutoBindTailscale must return false when StrictListenAddr is true")
	}

	// Simulate attaching a companion listener (bound to a separate local port) and detaching it.
	if err := srv.attachCompanionListener("127.0.0.1:0"); err != nil {
		t.Fatalf("attachCompanionListener: %v", err)
	}
	tsAddr := srv.TailscaleAddr()
	if tsAddr == "" || tsAddr == srv.Addr() {
		t.Fatalf("expected distinct companion listener address, got tsAddr=%q primary=%q", tsAddr, srv.Addr())
	}

	httpCli := &http.Client{Timeout: 2 * time.Second}

	// 1. /healthz is reachable on the companion listener and reports HostID + Hostname.
	resp, err := httpCli.Get("http://" + tsAddr + "/healthz")
	if err != nil {
		t.Fatalf("GET companion /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("companion /healthz status = %d, want 200", resp.StatusCode)
	}
	var health protocol.HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode companion /healthz: %v", err)
	}
	if !health.Ready || health.HostID == "" || health.Hostname == "" {
		t.Fatalf("unexpected companion health: %+v", health)
	}

	// 2. Privileged endpoint rejects unauthenticated requests on the companion listener.
	unauthReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+tsAddr+"/api/ws-ticket", nil)
	unauthResp, err := httpCli.Do(unauthReq)
	if err != nil {
		t.Fatalf("POST unauthenticated /api/ws-ticket: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/ws-ticket status = %d, want 401", unauthResp.StatusCode)
	}

	// 3. Authenticated request succeeds on the companion listener.
	authReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+tsAddr+"/api/ws-ticket", nil)
	authReq.Header.Set("X-Nova-Token", srv.Tokens().Full)
	authResp, err := httpCli.Do(authReq)
	if err != nil {
		t.Fatalf("POST authenticated /api/ws-ticket: %v", err)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /api/ws-ticket status = %d, want 200", authResp.StatusCode)
	}

	// 4. Active upgraded WebSocket on the companion listener is closed upon
	// replacement and detach, while primary loopback WebSockets stay open.
	dialHeader := http.Header{"X-Nova-Token": []string{srv.Tokens().Full}}
	primaryWS, _, err := websocket.Dial(ctx, "ws://"+srv.Addr()+"/ws", &websocket.DialOptions{HTTPHeader: dialHeader})
	if err != nil {
		t.Fatalf("dial primary /ws: %v", err)
	}
	defer primaryWS.CloseNow()

	tsWS1, _, err := websocket.Dial(ctx, "ws://"+tsAddr+"/ws", &websocket.DialOptions{HTTPHeader: dialHeader})
	if err != nil {
		t.Fatalf("dial companion /ws: %v", err)
	}
	defer tsWS1.CloseNow()

	// Replacing the companion listener must terminate tsWS1.
	if err := srv.attachCompanionListener("127.0.0.1:0"); err != nil {
		t.Fatalf("replace attachCompanionListener: %v", err)
	}
	tsAddr2 := srv.TailscaleAddr()
	readCtx1, readCancel1 := context.WithTimeout(ctx, 2*time.Second)
	_, _, wsErr1 := tsWS1.Read(readCtx1)
	readCancel1()
	if wsErr1 == nil || errors.Is(wsErr1, context.DeadlineExceeded) {
		t.Fatalf("expected first companion WebSocket to close upon listener replacement, got err=%v", wsErr1)
	}

	tsWS2, _, err := websocket.Dial(ctx, "ws://"+tsAddr2+"/ws", &websocket.DialOptions{HTTPHeader: dialHeader})
	if err != nil {
		t.Fatalf("dial replaced companion /ws: %v", err)
	}
	defer tsWS2.CloseNow()

	// Detach closes both the companion listener and its active WebSocket.
	srv.detachTailscaleListener()
	if got := srv.TailscaleAddr(); got != "" {
		t.Fatalf("TailscaleAddr after detach = %q, want empty", got)
	}
	readCtx2, readCancel2 := context.WithTimeout(ctx, 2*time.Second)
	_, _, wsErr2 := tsWS2.Read(readCtx2)
	readCancel2()
	if wsErr2 == nil || errors.Is(wsErr2, context.DeadlineExceeded) {
		t.Fatalf("expected companion WebSocket to close upon detach, got err=%v", wsErr2)
	}
	if resp2, err := httpCli.Get("http://" + tsAddr2 + "/healthz"); err == nil {
		_ = resp2.Body.Close()
		t.Fatal("expected companion listener to refuse connections after detach")
	}
	// Primary loopback WebSocket must remain responsive after companion detach.
	if err := primaryWS.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"daemon.info"}`)); err != nil {
		t.Fatalf("write primary loopback WebSocket after companion detach: %v", err)
	}
	primaryReadCtx, primaryReadCancel := context.WithTimeout(ctx, 2*time.Second)
	_, primaryMsg, err := primaryWS.Read(primaryReadCtx)
	primaryReadCancel()
	if err != nil || len(primaryMsg) == 0 {
		t.Fatalf("primary loopback WebSocket should serve RPC after companion detach: err=%v msg=%q", err, string(primaryMsg))
	}
}
