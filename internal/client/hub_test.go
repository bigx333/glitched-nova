package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

func TestHubStoreCRUDAndSecretIsolation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewHubStore(dir, nil)

	// Default state: synthetic "local" hub is first and active.
	profiles, activeID, err := store.List()
	if err != nil {
		t.Fatalf("List() empty store: %v", err)
	}
	if activeID != LocalHubID {
		t.Fatalf("expected default active hub %q, got %q", LocalHubID, activeID)
	}
	if len(profiles) != 1 || profiles[0].ID != LocalHubID || profiles[0].Kind != HubKindLocal {
		t.Fatalf("expected single synthetic local hub, got %+v", profiles)
	}

	active, err := store.Active()
	if err != nil {
		t.Fatalf("Active(): %v", err)
	}
	if active.ID != LocalHubID {
		t.Fatalf("expected Active() == local, got %+v", active)
	}

	localProf, ok, err := store.Get(LocalHubID)
	if err != nil || !ok || localProf.ID != LocalHubID {
		t.Fatalf("Get(local) = (%+v, %v, %v)", localProf, ok, err)
	}

	// Save a remote hub profile with a secret token.
	secretToken := "super-secret-vps-token-987654321"
	saved, err := store.Save(HubProfile{
		Name:        "Prod VPS",
		Address:     "  https://vps.example.com/nova/  ",
		TokenHeader: "X-Nova-Token",
		HostID:      "host-vps-1",
		Hostname:    "vps-01",
		Platform:    "linux",
		Arch:        "amd64",
		Version:     "1.2.3",
	}, secretToken)
	if err != nil {
		t.Fatalf("Save(): %v", err)
	}
	if saved.ID == "" {
		t.Fatal("expected Save to assign UUID when ID is empty")
	}
	if saved.Kind != HubKindRemote {
		t.Fatalf("expected Kind=%q, got %q", HubKindRemote, saved.Kind)
	}
	if saved.Address != "https://vps.example.com/nova" {
		t.Fatalf("expected normalized address, got %q", saved.Address)
	}
	if saved.CreatedAt.IsZero() {
		t.Fatal("expected CreatedAt to be populated")
	}

	// Verify hubs.json contains ZERO plaintext token bytes and has 0600 permissions.
	hubsPath := filepath.Join(dir, hubsFileName)
	hubsBytes, err := os.ReadFile(hubsPath)
	if err != nil {
		t.Fatalf("read hubs.json: %v", err)
	}
	if bytes.Contains(hubsBytes, []byte(secretToken)) {
		t.Fatalf("SECURITY VIOLATION: hubs.json contains plaintext token!\n%s", string(hubsBytes))
	}
	hubsInfo, err := os.Stat(hubsPath)
	if err != nil {
		t.Fatalf("stat hubs.json: %v", err)
	}
	if perm := hubsInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected hubs.json mode 0600, got %04o", perm)
	}

	// Verify hub-secrets.json has 0600 permissions and holds the token.
	secretsPath := filepath.Join(dir, hubSecretsFileName)
	secInfo, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatalf("stat hub-secrets.json: %v", err)
	}
	if perm := secInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected hub-secrets.json mode 0600, got %04o", perm)
	}

	gotToken, err := store.TokenFor(saved.ID)
	if err != nil {
		t.Fatalf("TokenFor(): %v", err)
	}
	if gotToken != secretToken {
		t.Fatalf("expected token %q, got %q", secretToken, gotToken)
	}

	// Updating metadata with empty token preserves existing secret and CreatedAt.
	saved.Version = "1.2.4"
	saved.LastConnectedAt = time.Now().UTC().Truncate(time.Second)
	updated, err := store.Save(saved, "")
	if err != nil {
		t.Fatalf("Save update: %v", err)
	}
	if !updated.CreatedAt.Equal(saved.CreatedAt) {
		t.Fatalf("expected CreatedAt preserved: got %v want %v", updated.CreatedAt, saved.CreatedAt)
	}
	gotToken, err = store.TokenFor(saved.ID)
	if err != nil || gotToken != secretToken {
		t.Fatalf("expected secret preserved after metadata update, got (%q, %v)", gotToken, err)
	}

	// TLS downgrade on existing HTTPS profile is rejected.
	downgraded := updated
	downgraded.Address = "http://vps.example.com/nova"
	if _, err := store.Save(downgraded, ""); !errors.Is(err, ErrHubTLSDowngrade) {
		t.Fatalf("expected ErrHubTLSDowngrade on https->http update, got %v", err)
	}

	// SetActive validates IDs and persists across fresh store instances.
	if err := store.SetActive("does-not-exist"); !errors.Is(err, ErrHubNotFound) {
		t.Fatalf("expected ErrHubNotFound for unknown hub, got %v", err)
	}
	if err := store.SetActive(saved.ID); err != nil {
		t.Fatalf("SetActive(%s): %v", saved.ID, err)
	}

	reloaded := NewHubStore(dir, nil)
	profiles, activeID, err = reloaded.List()
	if err != nil {
		t.Fatalf("reloaded.List(): %v", err)
	}
	if activeID != saved.ID {
		t.Fatalf("expected persisted activeID %q, got %q", saved.ID, activeID)
	}
	if len(profiles) != 2 || profiles[0].ID != LocalHubID || profiles[1].ID != saved.ID {
		t.Fatalf("unexpected reloaded profiles: %+v", profiles)
	}

	active, err = reloaded.Active()
	if err != nil || active.ID != saved.ID {
		t.Fatalf("reloaded.Active() = (%+v, %v)", active, err)
	}

	// Delete rejects "local".
	if err := reloaded.Delete(LocalHubID); !errors.Is(err, ErrHubCannotDeleteLocal) {
		t.Fatalf("expected ErrHubCannotDeleteLocal, got %v", err)
	}

	// Delete active hub resets ActiveHubID to "local" and deletes secret.
	if err := reloaded.Delete(saved.ID); err != nil {
		t.Fatalf("Delete(%s): %v", saved.ID, err)
	}
	profiles, activeID, err = reloaded.List()
	if err != nil {
		t.Fatalf("List after Delete: %v", err)
	}
	if activeID != LocalHubID {
		t.Fatalf("expected active hub reset to %q after deleting active hub, got %q", LocalHubID, activeID)
	}
	if len(profiles) != 1 || profiles[0].ID != LocalHubID {
		t.Fatalf("expected only local profile after delete, got %+v", profiles)
	}
	if _, err := reloaded.TokenFor(saved.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected secret deleted (os.ErrNotExist), got %v", err)
	}
}

func TestHubStoreResolve(t *testing.T) {
	t.Parallel()

	store := NewHubStore(t.TempDir(), nil)
	h1, err := store.Save(HubProfile{Name: "EU-West VPS", Address: "https://eu.example.com"}, "tok-1")
	if err != nil {
		t.Fatalf("save h1: %v", err)
	}
	h2, err := store.Save(HubProfile{Name: "staging", Address: "http://10.0.0.2:3773"}, "tok-2")
	if err != nil {
		t.Fatalf("save h2: %v", err)
	}
	h3, err := store.Save(HubProfile{Name: "STAGING", Address: "http://10.0.0.3:3773"}, "tok-3")
	if err != nil {
		t.Fatalf("save h3: %v", err)
	}

	// Match "local" case-insensitively.
	got, ok, err := store.Resolve("LOCAL")
	if err != nil || !ok || got.ID != LocalHubID {
		t.Fatalf("Resolve(LOCAL) = (%+v, %v, %v)", got, ok, err)
	}

	// Match exact ID even when names collide.
	got, ok, err = store.Resolve(h2.ID)
	if err != nil || !ok || got.ID != h2.ID {
		t.Fatalf("Resolve(h2.ID) = (%+v, %v, %v)", got, ok, err)
	}
	got, ok, err = store.Resolve(h3.ID)
	if err != nil || !ok || got.ID != h3.ID {
		t.Fatalf("Resolve(h3.ID) = (%+v, %v, %v)", got, ok, err)
	}

	// Match unique case-insensitive name.
	got, ok, err = store.Resolve("eu-west vps")
	if err != nil || !ok || got.ID != h1.ID {
		t.Fatalf("Resolve(eu-west vps) = (%+v, %v, %v)", got, ok, err)
	}

	// Ambiguous name returns ErrHubAmbiguous.
	_, ok, err = store.Resolve("Staging")
	if ok || !errors.Is(err, ErrHubAmbiguous) {
		t.Fatalf("expected ErrHubAmbiguous for duplicate name, got (ok=%v, err=%v)", ok, err)
	}

	// Unknown selector returns (zero, false, nil).
	_, ok, err = store.Resolve("missing")
	if err != nil || ok {
		t.Fatalf("expected (false, nil) for missing hub, got (ok=%v, err=%v)", ok, err)
	}
}

func TestHubStoreConcurrentAccess(t *testing.T) {
	t.Parallel()

	store := NewHubStore(t.TempDir(), nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := store.Save(HubProfile{
				Name:    "hub-" + string(rune('a'+idx)),
				Address: "https://vps.example.com",
			}, "token-"+string(rune('a'+idx)))
			if err != nil {
				t.Errorf("concurrent Save(%d): %v", idx, err)
				return
			}
			if _, _, err := store.List(); err != nil {
				t.Errorf("concurrent List(%d): %v", idx, err)
			}
			if tok, err := store.TokenFor(p.ID); err != nil || tok == "" {
				t.Errorf("concurrent TokenFor(%d): (%q, %v)", idx, tok, err)
			}
		}(i)
	}
	wg.Wait()

	profiles, _, err := store.List()
	if err != nil {
		t.Fatalf("final List: %v", err)
	}
	if len(profiles) != 9 { // local + 8 remote
		t.Fatalf("expected 9 profiles (1 local + 8 remote), got %d", len(profiles))
	}
}

func TestNormalizeHubAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      string
		wantHTTP string
		wantWS   string
		wantErr  bool
	}{
		{
			name:     "http host port",
			raw:      "http://127.0.0.1:3773",
			wantHTTP: "http://127.0.0.1:3773",
			wantWS:   "ws://127.0.0.1:3773/ws",
		},
		{
			name:     "https trailing slash and spaces",
			raw:      "  https://vps.tailnet.ts.net/  ",
			wantHTTP: "https://vps.tailnet.ts.net",
			wantWS:   "wss://vps.tailnet.ts.net/ws",
		},
		{
			name:     "https custom path prefix",
			raw:      "https://edge.example.com/nova/hub/",
			wantHTTP: "https://edge.example.com/nova/hub",
			wantWS:   "wss://edge.example.com/nova/hub/ws",
		},
		{
			name:     "wss with ws suffix normalized",
			raw:      "wss://edge.example.com/nova/ws",
			wantHTTP: "https://edge.example.com/nova",
			wantWS:   "wss://edge.example.com/nova/ws",
		},
		{
			name:     "explicit host port defaults to http",
			raw:      "100.64.0.10:3773",
			wantHTTP: "http://100.64.0.10:3773",
			wantWS:   "ws://100.64.0.10:3773/ws",
		},
		{
			name:     "explicit ipv6 host port with path",
			raw:      "[::1]:3773/sub/",
			wantHTTP: "http://[::1]:3773/sub",
			wantWS:   "ws://[::1]:3773/sub/ws",
		},
		{
			name:    "empty",
			raw:     "   ",
			wantErr: true,
		},
		{
			name:    "bare hostname without scheme or port rejected",
			raw:     "vps.example.com",
			wantErr: true,
		},
		{
			name:    "unsupported scheme",
			raw:     "ftp://vps.example.com:21",
			wantErr: true,
		},
		{
			name:    "missing host",
			raw:     "https://",
			wantErr: true,
		},
		{
			name:    "port only",
			raw:     ":3773",
			wantErr: true,
		},
		{
			name:    "invalid port out of range",
			raw:     "127.0.0.1:99999",
			wantErr: true,
		},
		{
			name:    "embedded credentials rejected",
			raw:     "https://user:pass@vps.example.com",
			wantErr: true,
		},
		{
			name:     "boat proxy token query preserved",
			raw:      "https://sub-28480.on.boat.dev?_token=tok123",
			wantHTTP: "https://sub-28480.on.boat.dev?_token=tok123",
			wantWS:   "wss://sub-28480.on.boat.dev/ws?_token=tok123",
		},
		{
			name:     "boat proxy path and token query preserved",
			raw:      "wss://sub-28480.on.boat.dev/proxy/ws?_token=tok123",
			wantHTTP: "https://sub-28480.on.boat.dev/proxy?_token=tok123",
			wantWS:   "wss://sub-28480.on.boat.dev/proxy/ws?_token=tok123",
		},
		{
			name:    "fragment rejected",
			raw:     "https://vps.example.com#frag",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			httpBase, wsURL, err := NormalizeHubAddress(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NormalizeHubAddress(%q) expected error, got (%q, %q)", tc.raw, httpBase, wsURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeHubAddress(%q) unexpected error: %v", tc.raw, err)
			}
			if httpBase != tc.wantHTTP || wsURL != tc.wantWS {
				t.Fatalf("NormalizeHubAddress(%q) = (%q, %q), want (%q, %q)", tc.raw, httpBase, wsURL, tc.wantHTTP, tc.wantWS)
			}
		})
	}
}

func TestValidateNoTLSDowngrade(t *testing.T) {
	t.Parallel()

	if err := ValidateNoTLSDowngrade("https://vps.example.com", "https://vps.example.com/v2"); err != nil {
		t.Fatalf("https->https should pass: %v", err)
	}
	if err := ValidateNoTLSDowngrade("wss://vps.example.com/ws", "https://vps.example.com"); err != nil {
		t.Fatalf("wss->https should pass: %v", err)
	}
	if err := ValidateNoTLSDowngrade("http://100.64.0.1:3773", "https://vps.example.com"); err != nil {
		t.Fatalf("http->https upgrade should pass: %v", err)
	}
	if err := ValidateNoTLSDowngrade("", "http://127.0.0.1:3773"); err != nil {
		t.Fatalf("unpinned should pass: %v", err)
	}
	if err := ValidateNoTLSDowngrade("https://vps.example.com", "http://vps.example.com"); !errors.Is(err, ErrHubTLSDowngrade) {
		t.Fatalf("https->http expected ErrHubTLSDowngrade, got %v", err)
	}
	if err := ValidateNoTLSDowngrade("https://vps.example.com", "vps.example.com:3773"); !errors.Is(err, ErrHubTLSDowngrade) {
		t.Fatalf("https->host:port expected ErrHubTLSDowngrade, got %v", err)
	}
}

func TestProbeHubIdentityAndTLSDowngrade(t *testing.T) {
	t.Parallel()

	var authHeaderSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Nova-Token") != "" {
			authHeaderSeen.Store(true)
		}
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:    true,
				HostID:   "host-real-123",
				Platform: "linux",
				Arch:     "amd64",
				Version:  "0.9.0",
			})
		case "/empty-id/healthz":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Valid probe with matching expectedHostID.
	health, err := ProbeHub(context.Background(), srv.Client(), srv.URL, "host-real-123")
	if err != nil {
		t.Fatalf("ProbeHub valid: %v", err)
	}
	if health.HostID != "host-real-123" || health.Platform != "linux" {
		t.Fatalf("unexpected health response: %+v", health)
	}
	if authHeaderSeen.Load() {
		t.Fatal("ProbeHub must never send auth headers on /healthz")
	}

	// ProbeHub with Boat-style query token places /healthz before ?_token=...
	var gotQueryToken string
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		gotQueryToken = r.URL.Query().Get("_token")
		if gotQueryToken != "tok123" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
			Ready:  true,
			HostID: "sbx_boat_query",
		})
	}))
	defer querySrv.Close()
	qHealth, err := ProbeHub(context.Background(), querySrv.Client(), querySrv.URL+"?_token=tok123", "sbx_boat_query")
	if err != nil {
		t.Fatalf("ProbeHub with query token: %v", err)
	}
	if gotQueryToken != "tok123" || qHealth.HostID != "sbx_boat_query" {
		t.Fatalf("unexpected query probe result: token=%q health=%+v", gotQueryToken, qHealth)
	}

	// Mismatched expectedHostID must fail with ErrHubIdentityMismatch.
	_, err = ProbeHub(context.Background(), srv.Client(), srv.URL, "host-expected-other")
	if !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected ErrHubIdentityMismatch, got %v", err)
	}

	// Empty hostId must fail (and wrap ErrHubIdentityMismatch when expectedHostID is pinned).
	if _, err := ProbeHub(context.Background(), srv.Client(), srv.URL+"/empty-id", ""); err == nil {
		t.Fatal("expected error for empty hostId in /healthz")
	}
	if _, err := ProbeHub(context.Background(), srv.Client(), srv.URL+"/empty-id", "host-real-123"); !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected ErrHubIdentityMismatch for empty hostId when pinned, got %v", err)
	}

	// HTTPS server redirecting to plaintext HTTP must be blocked with ErrHubTLSDowngrade.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/healthz", http.StatusFound)
	}))
	defer tlsSrv.Close()

	_, err = ProbeHub(context.Background(), tlsSrv.Client(), tlsSrv.URL, "")
	if !errors.Is(err, ErrHubTLSDowngrade) {
		t.Fatalf("expected ErrHubTLSDowngrade on https->http redirect, got %v", err)
	}
}

func TestRedeemPairingCode(t *testing.T) {
	t.Parallel()

	var healthzHits atomic.Int32
	var mode atomic.Int32 // 0=ok, 1=409, 2=401, 3=mismatch

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			healthzHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:    true,
				HostID:   "host-vps-42",
				Platform: "linux",
				Arch:     "arm64",
				Version:  "1.0.0",
			})
		case "/api/pair/redeem":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var p protocol.HostPairRedeemParams
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			switch mode.Load() {
			case 0:
				if p.Code != "NOVA-ABCD-1234" {
					http.Error(w, "code not normalized: "+p.Code, http.StatusBadRequest)
					return
				}
				if p.Label != "My MacBook" {
					http.Error(w, "unexpected label: "+p.Label, http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{
					HostID:   "host-vps-42",
					Name:     "prod-vps",
					Token:    "minted-remote-token-xyz",
					Platform: "linux",
					Arch:     "arm64",
					Version:  "1.0.0",
				})
			case 1:
				http.Error(w, "pairing code already redeemed", http.StatusConflict)
			case 2:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			case 3:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{
					HostID: "host-spoofed-99",
					Name:   "spoof",
					Token:  "spoof-token",
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Success path.
	mode.Store(0)
	res, health, err := RedeemPairingCode(context.Background(), srv.Client(), srv.URL, " nova-abcd-1234 ", "My MacBook")
	if err != nil {
		t.Fatalf("RedeemPairingCode success: %v", err)
	}
	if healthzHits.Load() < 1 {
		t.Fatal("expected RedeemPairingCode to probe /healthz first")
	}
	if res.Token != "minted-remote-token-xyz" || res.HostID != "host-vps-42" || health.HostID != "host-vps-42" {
		t.Fatalf("unexpected redeem result: res=%+v health=%+v", res, health)
	}

	// 2. 409 Conflict (already redeemed).
	mode.Store(1)
	_, _, err = RedeemPairingCode(context.Background(), srv.Client(), srv.URL, "NOVA-ABCD-1234", "My MacBook")
	var httpErr *HubHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
		t.Fatalf("expected HubHTTPError 409, got %v", err)
	}

	// 3. 401 Unauthorized.
	mode.Store(2)
	_, _, err = RedeemPairingCode(context.Background(), srv.Client(), srv.URL, "NOVA-ABCD-1234", "My MacBook")
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected HubHTTPError 401, got %v", err)
	}

	// 4. hostId mismatch between /healthz and /api/pair/redeem.
	mode.Store(3)
	_, _, err = RedeemPairingCode(context.Background(), srv.Client(), srv.URL, "NOVA-ABCD-1234", "My MacBook")
	if !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected ErrHubIdentityMismatch, got %v", err)
	}
}

func TestRemoteBootstrapRefusesCredentialsOnHostIDMismatch(t *testing.T) {
	t.Parallel()

	var wsTokenSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Nova-Token") != "" {
				wsTokenSeen.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:   true,
				HostID:  "host-spoofed",
				Version: "1.0.0",
			})
		case "/ws":
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Nova-Token") != "" {
				wsTokenSeen.Store(true)
			}
			http.Error(w, "should never be reached", http.StatusForbidden)
		}
	}))
	defer srv.Close()

	bootstrap := RemoteBootstrap(srv.URL, "top-secret-token", "X-Nova-Token", "host-expected", srv.Client())
	cfg, err := bootstrap(context.Background())
	if !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected ErrHubIdentityMismatch from RemoteBootstrap, got %v", err)
	}
	if cfg.Token != "" {
		t.Fatalf("SECURITY VIOLATION: RemoteBootstrap returned non-empty token on mismatch: %+v", cfg)
	}

	// Also verify through Client.Connect that no token is ever sent on /healthz or /ws.
	cli, err := New(Options{
		Bootstrap:   bootstrap,
		HTTPClient:  srv.Client(),
		TokenHeader: "X-Nova-Token",
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer cli.Close()

	if err := cli.Connect(context.Background()); !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected Client.Connect to fail with ErrHubIdentityMismatch, got %v", err)
	}
	if wsTokenSeen.Load() {
		t.Fatal("SECURITY VIOLATION: token was transmitted to spoofed host!")
	}
}

func TestTestHubAuthSuccessAndRejection(t *testing.T) {
	t.Parallel()

	const (
		validToken = "remote-vps-auth-token-ok"
		realHostID = "host-vps-auth-1"
	)

	var wsAuthSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:    true,
				HostID:   realHostID,
				Platform: "linux",
				Arch:     "amd64",
				Version:  "2.0.0",
			})
		case "/ws":
			auth := r.Header.Get("Authorization")
			xTok := r.Header.Get("X-Nova-Token")
			if auth != "" || xTok != "" {
				wsAuthSeen.Store(true)
			}
			authorized := auth == "Bearer "+validToken || xTok == validToken
			if !authorized {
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
				if req.Method == protocol.MethodDaemonInfo {
					payload, _ := json.Marshal(protocol.DaemonInfo{
						HostID:          realHostID,
						Platform:        "linux",
						Arch:            "amd64",
						Version:         "2.0.0",
						ProtocolVersion: protocol.ProtocolVersion,
					})
					resp, _ := json.Marshal(protocol.Response{ID: req.ID, OK: payload})
					_ = conn.Write(r.Context(), websocket.MessageText, append(resp, '\n'))
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Mismatched expectedHostID must fail BEFORE sending token to /ws.
	_, _, err := TestHubAuth(context.Background(), srv.Client(), srv.URL, validToken, "", "host-wrong")
	if !errors.Is(err, ErrHubIdentityMismatch) {
		t.Fatalf("expected ErrHubIdentityMismatch, got %v", err)
	}
	if wsAuthSeen.Load() {
		t.Fatal("SECURITY VIOLATION: TestHubAuth sent token despite hostId mismatch")
	}

	// 2. Valid token with default Authorization: Bearer header succeeds.
	health, info, err := TestHubAuth(context.Background(), srv.Client(), srv.URL, validToken, "", realHostID)
	if err != nil {
		t.Fatalf("TestHubAuth Bearer: %v", err)
	}
	if health.HostID != realHostID || info.HostID != realHostID || info.Version != "2.0.0" {
		t.Fatalf("unexpected TestHubAuth result: health=%+v info=%+v", health, info)
	}

	// 3. Valid token with custom X-Nova-Token header succeeds.
	_, info, err = TestHubAuth(context.Background(), srv.Client(), srv.URL, validToken, "X-Nova-Token", realHostID)
	if err != nil {
		t.Fatalf("TestHubAuth X-Nova-Token: %v", err)
	}
	if info.HostID != realHostID {
		t.Fatalf("unexpected info: %+v", info)
	}

	// 4. Invalid token fails authentication.
	_, _, err = TestHubAuth(context.Background(), srv.Client(), srv.URL, "wrong-token", "", realHostID)
	if err == nil {
		t.Fatal("expected TestHubAuth to fail with wrong token")
	}
	if !strings.Contains(err.Error(), "401") && !strings.Contains(strings.ToLower(err.Error()), "status") {
		t.Logf("wrong token error: %v", err)
	}
}
