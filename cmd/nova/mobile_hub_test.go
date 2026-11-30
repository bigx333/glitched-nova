package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// startMockRemoteHubServer starts a lightweight httptest server speaking the
// novad /healthz, /api/pair/redeem, and /ws NDJSON RPC protocol with ZERO
// daemon, SQLite, or PTY imports.
func startMockRemoteHubServer(t *testing.T, hostID, pairCode, issuedToken string) *httptest.Server {
	t.Helper()

	var (
		mu       sync.Mutex
		redeemed bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
			Ready:           true,
			HostID:          hostID,
			ProtocolVersion: protocol.ProtocolVersion,
			Version:         "0.1.0-vps",
			Platform:        "linux",
			Arch:            "amd64",
		})
	})

	mux.HandleFunc("/api/pair/redeem", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.HostPairRedeemParams
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if redeemed || !strings.EqualFold(strings.TrimSpace(req.Code), pairCode) {
			http.Error(w, "invalid or already used pairing code", http.StatusUnauthorized)
			return
		}
		redeemed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{
			Token:    issuedToken,
			HostID:   hostID,
			Name:     "prod-vps",
			Platform: "linux",
			Arch:     "amd64",
			Version:  "0.1.0-vps",
		})
	})

	checkAuth := func(r *http.Request) bool {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if auth == "Bearer "+issuedToken {
			return true
		}
		if strings.TrimSpace(r.Header.Get("X-Nova-Token")) == issuedToken {
			return true
		}
		return false
	}

	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req protocol.Request
			if err := json.Unmarshal(bytes.TrimSpace(data), &req); err != nil {
				continue
			}
			if req.Cancel || req.Method == protocol.MethodSubscribeEvents {
				// Keep subscribe.events stream open until canceled or closed.
				continue
			}

			var res any = map[string]any{}
			if req.Method == protocol.MethodDaemonInfo {
				res = protocol.DaemonInfo{
					Version:         "0.1.0-vps",
					ProtocolVersion: protocol.ProtocolVersion,
					HostID:          hostID,
					Platform:        "linux",
					Arch:            "amd64",
				}
			}
			payload, _ := json.Marshal(res)
			resp, _ := json.Marshal(protocol.Response{ID: req.ID, OK: payload})
			if err := conn.Write(r.Context(), websocket.MessageText, append(resp, '\n')); err != nil {
				return
			}
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestMobileHubManagerPairingLifecycleAndNoLocalDaemon(t *testing.T) {
	srv := startMockRemoteHubServer(t, "host-vps-mobile-1", "NOVA-7777-8888", "tok-mobile-secret-99")

	dataDir := t.TempDir()
	backend := newClientBackend(nil)
	var stateMu sync.Mutex
	backend.SetDispatcher(func(fn func()) {
		stateMu.Lock()
		defer stateMu.Unlock()
		fn()
	})
	st := state.NewAppState(backend)
	st.ActiveHub = state.HubProfileView{}
	st.Connection = state.ConnDisconnected

	mgr := NewMobileHubManager(MobileHubManagerOptions{
		DataDir:       dataDir,
		Backend:       backend,
		State:         st,
		HTTPClient:    srv.Client(),
		AllowKeychain: false,
	})
	t.Cleanup(mgr.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Fresh mobile launch: no saved remote hub -> stays cleanly disconnected, never starts a local daemon.
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("fresh Start() returned error: %v", err)
	}
	if st.Connection != state.ConnDisconnected {
		t.Fatalf("expected ConnDisconnected on fresh mobile start, got %v", st.Connection)
	}
	if hubs, activeID, err := mgr.ListHubs(ctx); err != nil || len(hubs) != 0 || activeID != "" {
		t.Fatalf("expected 0 remote hubs initially, got hubs=%+v active=%q err=%v", hubs, activeID, err)
	}

	// Attempting to switch to "local" returns the clear mobile message.
	if err := mgr.SwitchHub(ctx, "local"); err == nil || !strings.Contains(err.Error(), mobileLocalHubErrMsg) {
		t.Fatalf("SwitchHub(local) = %v, want %q", err, mobileLocalHubErrMsg)
	}
	if _, err := mgr.JoinCurrentHubAsPeer(ctx, ""); err == nil || !strings.Contains(err.Error(), mobileLocalHubErrMsg) {
		t.Fatalf("JoinCurrentHubAsPeer() = %v, want %q", err, mobileLocalHubErrMsg)
	}

	// TestHub probes /healthz without consuming the pairing code.
	probed, err := mgr.TestHub(ctx, state.HubConnectParams{Address: srv.URL, Name: "Prod VPS"})
	if err != nil {
		t.Fatalf("TestHub() failed: %v", err)
	}
	if probed.HostID != "host-vps-mobile-1" {
		t.Fatalf("TestHub HostID = %q, want host-vps-mobile-1", probed.HostID)
	}

	// Pair with code + activate connects directly to the remote httptest hub.
	added, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:        "Prod VPS",
		Address:     srv.URL,
		PairingCode: "NOVA-7777-8888",
		Activate:    true,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub(pairing code) failed: %v", err)
	}
	if !added.Active || added.HostID != "host-vps-mobile-1" || added.Kind != "remote" {
		t.Fatalf("unexpected added hub view: %+v", added)
	}

	stateMu.Lock()
	conn := st.Connection
	activeHub := st.ActiveHub
	stateMu.Unlock()
	if conn != state.ConnConnected || activeHub.ID != added.ID || !st.IsRemoteHub() {
		t.Fatalf("expected connected remote hub %q, got conn=%v hub=%+v", added.ID, conn, activeHub)
	}

	// ListHubs includes only the saved remote hub (never synthetic "local").
	hubs, activeID, err := mgr.ListHubs(ctx)
	if err != nil {
		t.Fatalf("ListHubs() failed: %v", err)
	}
	if len(hubs) != 1 || hubs[0].ID != added.ID || activeID != added.ID {
		t.Fatalf("unexpected ListHubs result: hubs=%+v activeID=%q", hubs, activeID)
	}

	// Reconnect succeeds against the live client.
	if err := mgr.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect() failed: %v", err)
	}

	// TestHub with bearer token verifies daemon.info authentication.
	authed, err := mgr.TestHub(ctx, state.HubConnectParams{
		Address: srv.URL,
		Token:   "tok-mobile-secret-99",
	})
	if err != nil {
		t.Fatalf("TestHub(token) failed: %v", err)
	}
	if authed.Version != "0.1.0-vps" {
		t.Fatalf("TestHub(token) version = %q, want 0.1.0-vps", authed.Version)
	}

	// Removing the active remote hub disconnects cleanly without touching local daemon.
	if err := mgr.RemoveHub(ctx, added.ID); err != nil {
		t.Fatalf("RemoveHub() failed: %v", err)
	}
	stateMu.Lock()
	connAfterRemove := st.Connection
	activeAfterRemove := st.ActiveHub
	stateMu.Unlock()
	if connAfterRemove != state.ConnDisconnected || activeAfterRemove.ID != "" {
		t.Fatalf("expected disconnected empty ActiveHub after remove, got conn=%v hub=%+v", connAfterRemove, activeAfterRemove)
	}
}
