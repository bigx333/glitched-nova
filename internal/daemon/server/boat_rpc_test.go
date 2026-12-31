package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestServer_BoatOAuthStreamSnapshotDeleteAndKeepAlive(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var (
		patchCalls      atomic.Int32
		desktopCalls    atomic.Int32
		browserCalls    atomic.Int32
		deletedSnapName atomic.Value
	)

	boatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "boat_oauth_tok_srv",
				"refresh_token": "boat_oauth_ref_srv",
				"expires_in":    7200,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/revoke":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"login": "nova-oauth", "email": "oauth@boat.test"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sandboxes":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": map[string]any{"id": "bx_rpc1", "name": "rpc-box", "state": "ready", "type": "default"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sandboxes/bx_rpc1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": map[string]any{"id": "bx_rpc1", "name": "rpc-box", "state": "ready", "type": "default"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sandboxes/bx_rpc1/host":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "success": true, "port": 27480,
				"url": "http://" + r.Host + "?_token=tok1",
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/sandboxes/bx_rpc1":
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sandboxes/bx_rpc1/desktop":
			desktopCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "desktopUrl": "https://desktop.boat.dev/rpc1"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sandboxes/bx_rpc1/browser":
			browserCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "browserUrl": "https://browser.boat.dev/rpc1"})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/saved-snapshots/"):
			deletedSnapName.Store(strings.TrimPrefix(r.URL.Path, "/api/v1/saved-snapshots/"))
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer boatSrv.Close()

	dataDir := filepath.Join(t.TempDir(), "data")
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         dataDir,
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	sbReg := sandbox.NewRegistry(
		secrets,
		&sandbox.BoatAdapter{BaseURL: boatSrv.URL + "/api/v1", HTTPClient: boatSrv.Client()},
		&sandbox.DockerAdapter{SocketPath: filepath.Join(t.TempDir(), "missing.sock")},
	)
	sbReg.BoatOAuth().SetHTTPClient(boatSrv.Client())

	srv, err := server.New(server.Config{
		DataDir:                  dataDir,
		ListenAddr:               "127.0.0.1:0",
		Registry:                 provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:                sbReg,
		SkipLock:                 true,
		SkipWriteFiles:           true,
		SkipSandboxBootstrap:     true,
		DisableCLIUpdateChecker:  true,
		SandboxIdleCheckInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. Boat OAuth start -> browser callback -> status reflects connected account.
	startRes, err := cli.SandboxOAuthStart(ctx, protocol.SandboxOAuthStartParams{
		ProviderID: protocol.SandboxProviderBoat,
		ClientID:   "client_srv_1",
		BaseURL:    boatSrv.URL + "/api/v1",
	})
	if err != nil || !startRes.Pending || startRes.AuthURL == "" || startRes.RedirectURI == "" {
		t.Fatalf("SandboxOAuthStart: %+v err=%v", startRes, err)
	}
	parsedAuth, err := url.Parse(startRes.AuthURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	cbResp, err := http.Get(startRes.RedirectURI + "?code=code123&state=" + url.QueryEscape(parsedAuth.Query().Get("state")))
	if err != nil {
		t.Fatalf("OAuth callback GET: %v", err)
	}
	_ = cbResp.Body.Close()

	stRes, err := cli.SandboxOAuthStatus(ctx, protocol.SandboxOAuthStatusParams{ProviderID: protocol.SandboxProviderBoat})
	if err != nil || !stRes.Connected || stRes.Login != "nova-oauth" || stRes.Email != "oauth@boat.test" {
		t.Fatalf("SandboxOAuthStatus after callback: %+v err=%v", stRes, err)
	}

	// 2. Create Boat sandbox using the OAuth credentials, then request desktop & browser stream URLs.
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:    protocol.SandboxProviderBoat,
		Name:          "rpc-box",
		SkipBootstrap: true,
	})
	if err != nil || created.Sandbox.ID != "bx_rpc1" {
		t.Fatalf("SandboxCreate via OAuth: %+v err=%v", created, err)
	}

	desk, err := cli.SandboxStreamURL(ctx, protocol.SandboxStreamURLParams{
		SandboxID: "bx_rpc1",
		Surface:   "desktop",
	})
	if err != nil || desk.URL != "https://desktop.boat.dev/rpc1" {
		t.Fatalf("SandboxStreamURL(desktop): %+v err=%v", desk, err)
	}
	browser, err := cli.SandboxStreamURL(ctx, protocol.SandboxStreamURLParams{
		SandboxID: "bx_rpc1",
		Surface:   "browser",
	})
	if err != nil || browser.URL != "https://browser.boat.dev/rpc1" {
		t.Fatalf("SandboxStreamURL(browser): %+v err=%v", browser, err)
	}

	// 3. Snapshot delete RPC forwards to DELETE /saved-snapshots/{name}.
	if err := cli.SandboxSnapshotDelete(ctx, protocol.SandboxSnapshotDeleteParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "snap-to-delete",
	}); err != nil {
		t.Fatalf("SandboxSnapshotDelete: %v", err)
	}
	if got, _ := deletedSnapName.Load().(string); got != "snap-to-delete" {
		t.Fatalf("expected deleted snapshot snap-to-delete, got %q", got)
	}

	// 4. Background Boat keep-awake loop renews TTL on active Boat sandboxes via PATCH.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && patchCalls.Load() == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if patchCalls.Load() == 0 {
		t.Fatalf("expected background keep-awake loop to call Boat KeepAlive PATCH")
	}

	// 5. OAuth disconnect clears stored connection.
	if err := cli.SandboxOAuthDisconnect(ctx, protocol.SandboxOAuthDisconnectParams{ProviderID: protocol.SandboxProviderBoat}); err != nil {
		t.Fatalf("SandboxOAuthDisconnect: %v", err)
	}
	afterDisc, err := cli.SandboxOAuthStatus(ctx, protocol.SandboxOAuthStatusParams{ProviderID: protocol.SandboxProviderBoat})
	if err != nil || afterDisc.Connected {
		t.Fatalf("expected disconnected status after SandboxOAuthDisconnect, got %+v err=%v", afterDisc, err)
	}

	// 6. Split local-callback / hub-persisted flow (for remote hubs):
	// Desktop client owns RedirectURI locally and forwards (code, state) to hub via sandbox.oauthComplete.
	remoteStart, err := cli.SandboxOAuthStart(ctx, protocol.SandboxOAuthStartParams{
		ProviderID:  protocol.SandboxProviderBoat,
		ClientID:    "client_srv_1",
		BaseURL:     boatSrv.URL + "/api/v1",
		RedirectURI: "http://127.0.0.1:27481/api/boat/callback",
	})
	if err != nil || !remoteStart.Pending || remoteStart.RedirectURI != "http://127.0.0.1:27481/api/boat/callback" {
		t.Fatalf("SandboxOAuthStart(external RedirectURI): %+v err=%v", remoteStart, err)
	}
	parsedRemoteAuth, err := url.Parse(remoteStart.AuthURL)
	if err != nil {
		t.Fatalf("parse remote AuthURL: %v", err)
	}
	completeRes, err := cli.SandboxOAuthComplete(ctx, protocol.SandboxOAuthCompleteParams{
		ProviderID: protocol.SandboxProviderBoat,
		State:      parsedRemoteAuth.Query().Get("state"),
		Code:       "remote_code_456",
	})
	if err != nil || !completeRes.Connected || completeRes.Email != "oauth@boat.test" {
		t.Fatalf("SandboxOAuthComplete: %+v err=%v", completeRes, err)
	}
}

func TestServer_BoatClientlessClaimOAuthLifecycle(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var (
		polls   atomic.Int32
		revoked atomic.Int32
		boatSrv *httptest.Server
	)
	boatSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/agent/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"claim_token": "clm_rpc_99",
				"claim": map[string]any{
					"user_code":        "654321",
					"verification_uri": boatSrv.URL + "/api/boat/agent/identity/claim?claim_attempt_token=rpc_att",
					"expires_in":       300,
					"interval":         1,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/token":
			if polls.Add(1) < 2 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":       "boat_rpc_claim_tok",
				"token_type":         "Bearer",
				"expires_in":         3600,
				"identity_assertion": "eyJ_rpc_assert",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"login": "rpc-boat", "email": "rpc@boat.test"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/revoke":
			revoked.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer boatSrv.Close()

	dataDir := filepath.Join(t.TempDir(), "data")
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         dataDir,
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	sbReg := sandbox.NewRegistry(
		secrets,
		&sandbox.BoatAdapter{BaseURL: boatSrv.URL + "/api/v1", HTTPClient: boatSrv.Client()},
		&sandbox.DockerAdapter{SocketPath: filepath.Join(t.TempDir(), "missing.sock")},
	)
	sbReg.BoatOAuth().SetHTTPClient(boatSrv.Client())
	sbReg.BoatOAuth().SetClaimPollInterval(15 * time.Millisecond)

	srv, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Registry:                provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:               sbReg,
		SkipLock:                true,
		SkipWriteFiles:          true,
		SkipSandboxBootstrap:    true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Start clientless claim with ONLY email (no ClientID and no RedirectURI).
	startRes, err := cli.SandboxOAuthStart(ctx, protocol.SandboxOAuthStartParams{
		ProviderID: protocol.SandboxProviderBoat,
		Email:      "rpc@boat.test",
		BaseURL:    boatSrv.URL + "/api/v1",
	})
	if err != nil || !startRes.Pending || startRes.Mode != sandbox.BoatOAuthModeClaim || startRes.UserCode != "654321" || startRes.VerificationURI == "" {
		t.Fatalf("SandboxOAuthStart(claim): %+v err=%v", startRes, err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var stRes *protocol.SandboxOAuthStatusResult
	for time.Now().Before(deadline) {
		stRes, err = cli.SandboxOAuthStatus(ctx, protocol.SandboxOAuthStatusParams{ProviderID: protocol.SandboxProviderBoat})
		if err == nil && stRes.Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || stRes == nil || !stRes.Connected || stRes.Email != "rpc@boat.test" || stRes.Login != "rpc-boat" {
		t.Fatalf("expected connected claim status, got %+v err=%v", stRes, err)
	}

	if err := cli.SandboxOAuthDisconnect(ctx, protocol.SandboxOAuthDisconnectParams{ProviderID: protocol.SandboxProviderBoat}); err != nil {
		t.Fatalf("SandboxOAuthDisconnect: %v", err)
	}
	if revoked.Load() != 1 {
		t.Fatalf("expected 1 revoke call on disconnect, got %d", revoked.Load())
	}
}

func TestServer_BoatForkBootstrapsAndStartReusesHealthyDaemon(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	peerSrc := startTestServer(t)

	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peerSrc)

	hubDir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	seedMockBoatOAuth(t, secrets, "boat_fork_boot_tok")

	hub, err := server.New(server.Config{
		DataDir:                 hubDir,
		ListenAddr:              "127.0.0.1:0",
		Registry:                provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:               sandbox.NewRegistry(secrets, adapter),
		NovadBinaryPath:         stubNovadBinary(t),
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer hub.Shutdown(context.Background())

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)

	// 1. Create running source sandbox (bootstraps novad once).
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "src-box",
	})
	if err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	srcID := created.Sandbox.ID

	// 2. Starting an already-running, healthy sandbox must reuse the existing daemon
	// instead of re-bootstrapping novad (S7).
	execsBeforeStart := adapter.execCalls.Load()
	if _, err := cli.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: srcID}); err != nil {
		t.Fatalf("SandboxStart already-running: %v", err)
	}
	execsAfterStart := adapter.execCalls.Load()
	if execsAfterStart != execsBeforeStart+1 { // The look who has novad's port, before the hub uses its login there.
		t.Fatalf("expected Start on already-running healthy sandbox to skip bootstrap (execs before=%d after=%d)", execsBeforeStart, execsAfterStart)
	}

	// 3. Fork must bootstrap novad on the copy (S1).
	forked, err := cli.SandboxFork(ctx, protocol.SandboxForkParams{
		SandboxID: srcID,
		Name:      "fork-box",
	})
	if err != nil {
		t.Fatalf("SandboxFork: %v", err)
	}
	if afterFork := adapter.execCalls.Load(); afterFork <= execsAfterStart {
		t.Fatalf("expected SandboxFork to bootstrap novad on forked sandbox %s (execs before=%d after=%d)", forked.Sandbox.ID, execsAfterStart, afterFork)
	}
}
