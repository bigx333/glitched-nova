package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestBoatAutoprFeaturesLifecycleForkStreamsAndFiles(t *testing.T) {
	origPoll := BoatLifecyclePollInterval
	origArchTimeout := BoatArchivingWaitTimeout
	origForkTimeout := BoatForkSnapshotTimeout
	origStreamTimeout := BoatStreamReadyTimeout
	BoatLifecyclePollInterval = 10 * time.Millisecond
	BoatArchivingWaitTimeout = 2 * time.Second
	BoatForkSnapshotTimeout = 2 * time.Second
	BoatStreamReadyTimeout = 2 * time.Second
	defer func() {
		BoatLifecyclePollInterval = origPoll
		BoatArchivingWaitTimeout = origArchTimeout
		BoatForkSnapshotTimeout = origForkTimeout
		BoatStreamReadyTimeout = origStreamTimeout
	}()

	const token = "boat_feature_test_1234"
	var (
		mu              sync.Mutex
		createBody      map[string]any
		createIdemp     string
		forkBody        map[string]any
		forkIdemp       string
		hostBody        map[string]any
		resumeBody      map[string]any
		patchTTLs       []int
		patchExtendOnly []bool
		resumeCalls     int
		snapshotPolls   int
		archivingPolls  int
		desktopPolls    int
		browserPolls    int
		deletedSnapshot string
		curState        = "archiving"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			_ = json.NewDecoder(r.Body).Decode(&createBody)
			createIdemp = r.Header.Get("Idempotency-Key")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "sandbox.created", "status": "ready",
				"sandbox": map[string]any{"id": "bx_feat1", "name": "feat-box", "state": "ready", "type": "default"},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_feat1/host":
			_ = json.NewDecoder(r.Body).Decode(&hostBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "success": true, "port": 27480, "localhost": true,
				"url": "https://bx-feat1-27480.on.boat.dev?_token=tok_loopback&_generation=1",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_feat1":
			st := curState
			sb := map[string]any{"id": "bx_feat1", "name": "feat-box", "state": st, "type": "default"}
			if curState == "archiving" {
				archivingPolls++
				if archivingPolls >= 2 {
					curState = "archived"
					st = "archived"
					sb["state"] = st
				}
			} else if curState == "ready" {
				snapshotPolls++
				ts := time.Now().UTC().Add(-2 * time.Minute)
				if snapshotPolls >= 2 {
					ts = time.Now().UTC().Add(2 * time.Second)
				}
				sb["snapshotVerifiedAt"] = ts.Format(time.RFC3339Nano)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": sb,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_shared":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"sandbox": map[string]any{
					"id":                 "bx_shared",
					"state":              "ready",
					"visibility":         "shared",
					"team":               map[string]any{"id": "org_1", "name": "Acme"},
					"snapshotVerifiedAt": time.Now().UTC().Add(5 * time.Second).Format(time.RFC3339Nano),
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_feat1/resume":
			resumeCalls++
			_ = json.NewDecoder(r.Body).Decode(&resumeBody)
			curState = "ready"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "id": "bx_feat1", "status": "ready",
				"sandbox": map[string]any{"id": "bx_feat1", "name": "feat-box", "state": "ready", "type": "default"},
			})

		case r.Method == http.MethodPatch && r.URL.Path == "/sandboxes/bx_feat1":
			var body struct {
				TTLSeconds *int `json:"ttlSeconds"`
				ExtendOnly bool `json:"extendOnly"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.TTLSeconds != nil {
				patchTTLs = append(patchTTLs, *body.TTLSeconds)
				patchExtendOnly = append(patchExtendOnly, body.ExtendOnly)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_feat1/fork":
			_ = json.NewDecoder(r.Body).Decode(&forkBody)
			forkIdemp = r.Header.Get("Idempotency-Key")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "id": "bx_fork1", "status": "ready",
				"sandbox": map[string]any{"id": "bx_fork1", "name": "bx_fork1", "state": "ready", "type": "default"},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_fork1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": map[string]any{"id": "bx_fork1", "name": "bx_fork1", "state": "ready", "type": "default"},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_expired/fork":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": false, "code": "snapshot_data_expired", "message": "disk snapshot expired",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_expired":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": map[string]any{"id": "bx_expired", "state": "archived"},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_feat1/desktop":
			desktopPolls++
			if desktopPolls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "provisioning": true})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "desktopUrl": "https://desktop.boat.dev/s/1"})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_feat1/browser":
			browserPolls++
			if browserPolls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "browser_not_ready", "message": "starting chrome"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "browserUrl": "https://browser.boat.dev/s/1"})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_feat1/files":
			if r.URL.Query().Get("path") == "/home/user/hello.bin" && r.URL.Query().Get("encoding") == "base64" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true, "encoding": "base64",
					"content": base64.StdEncoding.EncodeToString([]byte{0, 255, 10, 42}),
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "not_found"})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/saved-snapshots/"):
			deletedSnapshot = strings.TrimPrefix(r.URL.Path, "/saved-snapshots/")
			if deletedSnapshot == "missing-snap" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "not_found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	creds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: token}
	ctx := context.Background()

	// 1. Create sends autopr isolation defaults + Idempotency-Key.
	if _, err := adapter.Create(ctx, creds, protocol.SandboxCreateParams{Name: "feat-box"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	mu.Lock()
	if createBody["noEnv"] != true || createBody["visibility"] != "private" || createBody["monitoring"] != false || createBody["snapshots"] != true {
		t.Fatalf("unexpected Create isolation body: %+v", createBody)
	}
	if ttl, ok := createBody["ttlSeconds"].(float64); !ok || int(ttl) != DefaultBoatTTLSeconds {
		t.Fatalf("expected default ttlSeconds=%d, got %+v", DefaultBoatTTLSeconds, createBody["ttlSeconds"])
	}
	if createIdemp == "" {
		t.Fatal("expected Idempotency-Key header on Create")
	}
	mu.Unlock()

	// 2. Endpoint requests localhost:true loopback relay and strips ?_token into _port_auth cookie.
	ep, err := adapter.Endpoint(ctx, creds, "bx_feat1", DefaultNovadPort)
	if err != nil {
		t.Fatalf("Endpoint: %v", err)
	}
	if ep.HTTPURL != "https://bx-feat1-27480.on.boat.dev" || ep.Headers["Cookie"] != "_port_auth=tok_loopback" {
		t.Fatalf("unexpected Endpoint: %+v", ep)
	}
	mu.Lock()
	if hostBody["localhost"] != true {
		t.Fatalf("expected localhost=true on /host request, got %+v", hostBody)
	}
	mu.Unlock()

	// 3. Start waits out archiving, then resumes with ttlSeconds + noEnv:true;
	// calling Start again when already running renews TTL via PATCH instead of double-resuming.
	if _, err := adapter.Start(ctx, creds, "bx_feat1"); err != nil {
		t.Fatalf("Start from archiving: %v", err)
	}
	if _, err := adapter.Start(ctx, creds, "bx_feat1"); err != nil {
		t.Fatalf("Start when already running: %v", err)
	}
	mu.Lock()
	if resumeCalls != 1 {
		t.Fatalf("expected exactly 1 /resume call, got %d", resumeCalls)
	}
	if resumeBody["noEnv"] != true {
		t.Fatalf("expected noEnv=true on /resume, got %+v", resumeBody)
	}
	if len(patchTTLs) != 1 || patchTTLs[0] != DefaultBoatTTLSeconds {
		t.Fatalf("expected 1 PATCH ttlSeconds renewal when Start called on running VM, got %+v", patchTTLs)
	}
	mu.Unlock()

	// 4. KeepAlive sends PATCH /sandboxes/{id} with ttlSeconds + extendOnly: true.
	if err := adapter.KeepAlive(ctx, creds, "bx_feat1", 600); err != nil {
		t.Fatalf("KeepAlive: %v", err)
	}
	mu.Lock()
	if len(patchTTLs) != 2 || patchTTLs[1] != 600 || len(patchExtendOnly) != 2 || !patchExtendOnly[0] || !patchExtendOnly[1] {
		t.Fatalf("expected KeepAlive PATCH ttlSeconds=600 + extendOnly=true, got ttls=%+v extendOnly=%+v", patchTTLs, patchExtendOnly)
	}
	snapshotPolls = 0
	mu.Unlock()

	// 5. Fork on running VM waits for post-request snapshotVerifiedAt, omits unsupported visibility, and rejects shared org sources.
	forked, err := adapter.Fork(ctx, creds, "bx_feat1", "")
	if err != nil || forked.ID != "bx_fork1" {
		t.Fatalf("Fork: inst=%+v err=%v", forked, err)
	}
	mu.Lock()
	if snapshotPolls < 2 {
		t.Fatalf("expected Fork to wait for post-request snapshotVerifiedAt (>=2 polls), got %d", snapshotPolls)
	}
	if _, hasVis := forkBody["visibility"]; hasVis || forkBody["noEnv"] != true || forkBody["monitoring"] != false || forkIdemp == "" {
		t.Fatalf("unexpected Fork body=%+v idemp=%q", forkBody, forkIdemp)
	}
	mu.Unlock()

	if _, err := adapter.Fork(ctx, creds, "bx_shared", ""); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatalf("expected shared organization sandbox fork to be rejected, got err=%v", err)
	}

	// 6. Fork maps snapshot_data_expired to ErrSandboxNotFound.
	if _, err := adapter.Fork(ctx, creds, "bx_expired", ""); !errors.Is(err, ErrSandboxNotFound) {
		t.Fatalf("expected ErrSandboxNotFound for snapshot_data_expired, got %v", err)
	}

	// 7. StreamURL polls desktop provisioning and browser 503 browser_not_ready retries.
	deskURL, err := adapter.StreamURL(ctx, creds, "bx_feat1", "desktop")
	if err != nil || deskURL != "https://desktop.boat.dev/s/1" {
		t.Fatalf("StreamURL(desktop): url=%q err=%v", deskURL, err)
	}
	browserURL, err := adapter.StreamURL(ctx, creds, "bx_feat1", "browser")
	if err != nil || browserURL != "https://browser.boat.dev/s/1" {
		t.Fatalf("StreamURL(browser): url=%q err=%v", browserURL, err)
	}

	// 8. ReadFile decodes base64 bytes cleanly.
	raw, err := adapter.ReadFile(ctx, creds, "bx_feat1", "/home/user/hello.bin")
	if err != nil || len(raw) != 4 || raw[0] != 0 || raw[1] != 255 || raw[3] != 42 {
		t.Fatalf("ReadFile: raw=%v err=%v", raw, err)
	}

	// 9. DeleteSnapshot deletes existing snapshot and treats 404 as idempotent success.
	if err := adapter.DeleteSnapshot(ctx, creds, "snap-old"); err != nil {
		t.Fatalf("DeleteSnapshot(snap-old): %v", err)
	}
	if err := adapter.DeleteSnapshot(ctx, creds, "missing-snap"); err != nil {
		t.Fatalf("DeleteSnapshot(missing-snap) should ignore 404, got: %v", err)
	}
}

func TestBoatOAuthFlowRefreshRevokeAndSingleFlight(t *testing.T) {
	var (
		exchangeCalls atomic.Int32
		refreshCalls  atomic.Int32
		revokeCalls   atomic.Int32
		revokedMode   atomic.Bool
	)

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/boat/oauth2/token":
			_ = r.ParseForm()
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				exchangeCalls.Add(1)
				if r.Form.Get("code") != "auth-code-1" || r.Form.Get("code_verifier") == "" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_request"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "boat_access_v1",
					"refresh_token": "boat_refresh_v1",
					"expires_in":    120, // inside 10m refresh margin -> triggers refresh
					"scope":         strings.Join(BoatOAuthScopes, " "),
				})
			case "refresh_token":
				refreshCalls.Add(1)
				if revokedMode.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error":             "invalid_grant",
						"error_description": "refresh token revoked",
					})
					return
				}
				time.Sleep(25 * time.Millisecond) // allow concurrent callers to contend on refreshMu
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "boat_access_v2",
					"refresh_token": "boat_refresh_v2",
					"expires_in":    7200,
					"scope":         strings.Join(BoatOAuthScopes, " "),
				})
			}
		case "/api/boat/oauth2/revoke":
			revokeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"user": map[string]any{
					"login": "capt-nova",
					"email": "nova@example.com",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	secrets := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:         t.TempDir(),
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	mgr := NewBoatOAuthManager(secrets)
	mgr.SetHTTPClient(oauthSrv.Client())
	defer mgr.CancelFlow()

	// 1. StartFlow generates PKCE S256 authorize URL with all required Boat scopes.
	st, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		ClientID: "boat_client_123",
		BaseURL:  oauthSrv.URL + "/api/v1",
	})
	if err != nil {
		t.Fatalf("StartFlow: %v", err)
	}
	if !st.Pending || st.AuthURL == "" || st.RedirectURI == "" {
		t.Fatalf("expected pending OAuth flow, got %+v", st)
	}
	parsedAuth, err := url.Parse(st.AuthURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	q := parsedAuth.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("client_id") != "boat_client_123" {
		t.Fatalf("unexpected authorize query: %v", q)
	}
	if !strings.Contains(q.Get("scope"), "sandbox.fork") || !strings.Contains(q.Get("scope"), "desktop") {
		t.Fatalf("authorize scope missing required Boat scopes: %q", q.Get("scope"))
	}

	// 2. Hit loopback callback TWICE with the same code -> single-use claim exchanges ONLY ONCE.
	cbURL := st.RedirectURI + "?code=auth-code-1&state=" + url.QueryEscape(q.Get("state"))
	resp1, err := http.Get(cbURL)
	if err != nil {
		t.Fatalf("callback 1: %v", err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("callback 1 status = %d, want 200", resp1.StatusCode)
	}
	if resp2, err2 := http.Get(cbURL); err2 == nil {
		_ = resp2.Body.Close()
	}
	if got := exchangeCalls.Load(); got != 1 {
		t.Fatalf("expected authorization code exchanged exactly once, got %d", got)
	}

	// SecretStore status reflects connected Boat OAuth profile without exposing raw tokens.
	credStatus := secrets.Status(protocol.SandboxProviderBoat)
	if !credStatus.Configured || credStatus.AuthMethod != "oauth" || credStatus.AccountLogin != "capt-nova" || credStatus.AccountEmail != "nova@example.com" {
		t.Fatalf("unexpected OAuth credential status: %+v", credStatus)
	}
	rawJSON, _ := json.Marshal(credStatus)
	if strings.Contains(string(rawJSON), "boat_access_v1") || strings.Contains(string(rawJSON), "boat_refresh_v1") {
		t.Fatalf("credential status leaked OAuth tokens: %s", string(rawJSON))
	}

	// 3. Concurrent EnsureFreshCreds calls serialize under refreshMu -> ONLY ONE refresh request.
	stored, _ := secrets.Get(protocol.SandboxProviderBoat)
	var wg sync.WaitGroup
	results := make([]string, 5)
	errs := make([]error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			fresh, ferr := mgr.EnsureFreshCreds(context.Background(), stored)
			errs[idx] = ferr
			if ferr == nil {
				results[idx] = BoatBearerToken(fresh)
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 5; i++ {
		if errs[i] != nil || results[i] != "boat_access_v2" {
			t.Fatalf("caller %d got token=%q err=%v, want boat_access_v2", i, results[i], errs[i])
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected single-flight refresh (1 call), got %d", got)
	}

	// 4. Revoked refresh token (invalid_grant) marks connection revoked cleanly.
	revokedMode.Store(true)
	expiredCreds, _ := secrets.Get(protocol.SandboxProviderBoat)
	expiredCreds[CredTokenExpiresAt] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	_ = secrets.Set(protocol.SandboxProviderBoat, expiredCreds)
	if _, err := mgr.EnsureFreshCreds(context.Background(), expiredCreds); !errors.Is(err, ErrBoatOAuthRevoked) {
		t.Fatalf("expected ErrBoatOAuthRevoked, got %v", err)
	}
	revStatus := secrets.Status(protocol.SandboxProviderBoat)
	if revStatus.Configured || !revStatus.Revoked {
		t.Fatalf("expected revoked status after invalid_grant, got %+v", revStatus)
	}

	// 5. Disconnect revokes refresh token and clears secrets.
	_ = secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:   "oauth",
		CredAccessToken:  "boat_access_v2",
		CredRefreshToken: "boat_refresh_v2",
		CredBaseURL:      oauthSrv.URL + "/api/v1",
	})
	if err := mgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if revokeCalls.Load() != 1 {
		t.Fatalf("expected 1 revoke call on Disconnect, got %d", revokeCalls.Load())
	}
	if after := secrets.Status(protocol.SandboxProviderBoat); after.Configured || after.Revoked {
		t.Fatalf("expected clean unconfigured status after Disconnect, got %+v", after)
	}

	// 6. Changing Boat API origin clears stored OAuth tokens so tokens are never sent across origins.
	reg := NewRegistry(secrets, NewBoatAdapter())
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:   "oauth",
		CredAccessToken:  "tok_origin_a",
		CredRefreshToken: "ref_origin_a",
		CredBaseURL:      "https://origin-a.example/api/v1",
	}); err != nil {
		t.Fatalf("seed origin-a oauth: %v", err)
	}
	if _, err := reg.TestCredentials(context.Background(), protocol.SandboxTestCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		BaseURL:    "https://origin-b.example/api/v1",
	}); err == nil {
		t.Fatalf("expected TestCredentials across different origin to fail")
	}
	stOrigin, err := reg.SetCredentials(context.Background(), protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		BaseURL:    "https://origin-b.example/api/v1",
	})
	if err != nil || stOrigin.Configured {
		t.Fatalf("expected OAuth session cleared on origin change, got %+v err=%v", stOrigin, err)
	}
	if stored, _ := secrets.Get(protocol.SandboxProviderBoat); stored[CredAccessToken] != "" || stored[CredRefreshToken] != "" {
		t.Fatalf("expected tokens wiped on origin change, got %+v", stored)
	}
}
