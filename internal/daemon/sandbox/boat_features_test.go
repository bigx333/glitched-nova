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

	// 3. StartWithTTL waits out archiving, then resumes with the requested ttlSeconds + noEnv:true;
	// calling Start again when already running renews TTL via PATCH instead of double-resuming.
	if _, applied, err := adapter.StartWithTTL(ctx, creds, "bx_feat1", 3600); err != nil || !applied {
		t.Fatalf("StartWithTTL from archiving: applied=%v err=%v", applied, err)
	}
	if _, err := adapter.Start(ctx, creds, "bx_feat1"); err != nil {
		t.Fatalf("Start when already running: %v", err)
	}
	mu.Lock()
	if resumeCalls != 1 {
		t.Fatalf("expected exactly 1 /resume call, got %d", resumeCalls)
	}
	if _, ok := resumeBody["freshMachine"]; ok {
		t.Fatalf("a normal start asked for a fresh machine: %+v", resumeBody)
	}
	if resumeBody["noEnv"] != true {
		t.Fatalf("expected noEnv=true on /resume, got %+v", resumeBody)
	}
	if ttl, ok := resumeBody["ttlSeconds"].(float64); !ok || int(ttl) != 3600 {
		t.Fatalf("expected ttlSeconds=3600 on /resume, got %+v", resumeBody["ttlSeconds"])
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

func TestBoatClientlessClaimFlowRotationFallbackAndRevoke(t *testing.T) {
	var (
		claimPollCalls   atomic.Int32
		jwtRefreshCalls  atomic.Int32
		revokeHintSeen   atomic.Value
		revokeTokenSeen  atomic.Value
		disableSvcAuth   atomic.Bool
		badVerifyOrigin  atomic.Bool
		revokedAssertion atomic.Bool
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/agent/identity":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body["type"] {
			case "service_auth":
				if disableSvcAuth.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "service_auth_not_enabled"})
					return
				}
				verURI := srv.URL + "/api/boat/agent/identity/claim?claim_attempt_token=att_1"
				if badVerifyOrigin.Load() {
					verURI = "https://evil.example/claim"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"claim_token": "clm_svc_1",
					"claim": map[string]any{
						"user_code":        "482910",
						"verification_uri": verURI,
						"expires_in":       300,
						"interval":         1,
					},
				})
			case "anonymous":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"claim_token": "clm_anon_2",
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/agent/identity/claim":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["claim_token"] != "clm_anon_2" || body["email"] == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_code":        "777888",
				"verification_uri": srv.URL + "/api/boat/agent/identity/claim?claim_attempt_token=att_anon",
				"expires_in":       300,
				"interval":         1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/token":
			_ = r.ParseForm()
			switch r.Form.Get("grant_type") {
			case boatGrantTypeClaim:
				n := claimPollCalls.Add(1)
				if n == 1 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
					return
				}
				if n == 2 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "slow_down"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":       "boat_claim_tok_v1",
					"token_type":         "Bearer",
					"expires_in":         3600,
					"scope":              "box.me box.limits box.write box.billing",
					"identity_assertion": "eyJ_assertion_v1",
					"assertion_expires":  time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339),
				})
			case boatGrantTypeJWTBearer:
				jwtRefreshCalls.Add(1)
				if revokedAssertion.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
					return
				}
				if r.Form.Get("assertion") != "eyJ_assertion_v1" || !strings.HasSuffix(r.Form.Get("resource"), "/api/v1/") {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":       "boat_claim_tok_v2",
					"token_type":         "Bearer",
					"expires_in":         3600,
					"scope":              "box.me box.limits box.write box.billing",
					"identity_assertion": "eyJ_assertion_v2",
					"assertion_expires":  time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339),
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"login": "boat-claim-user", "email": "claim@boat.test"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/revoke":
			_ = r.ParseForm()
			revokeTokenSeen.Store(r.Form.Get("token"))
			revokeHintSeen.Store(r.Form.Get("token_type_hint"))
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	secrets := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:         t.TempDir(),
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	mgr := NewBoatOAuthManager(secrets)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetClaimPollInterval(15 * time.Millisecond)

	// 1. Without email or client_id, StartFlow returns ErrBoatEmailRequired.
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{BaseURL: srv.URL + "/api/v1"}); !errors.Is(err, ErrBoatEmailRequired) {
		t.Fatalf("expected ErrBoatEmailRequired, got %v", err)
	}

	// 2. Cross-origin verification_uri from untrusted response must be rejected.
	badVerifyOrigin.Store(true)
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "claim@boat.test",
		BaseURL: srv.URL + "/api/v1",
	}); err == nil {
		t.Fatal("expected cross-origin verification_uri to be rejected")
	}
	badVerifyOrigin.Store(false)

	// 3. Full clientless service_auth flow: returns 6-digit code, polls pending -> slow_down -> connected.
	changed := make(chan struct{}, 4)
	mgr.SetOnChange(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	st, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "claim@boat.test",
		BaseURL: srv.URL + "/api/v1",
	})
	if err != nil || !st.Pending || st.Mode != BoatOAuthModeClaim || st.UserCode != "482910" || st.VerificationURI == "" {
		t.Fatalf("StartFlow(claim) mismatch: %+v err=%v", st, err)
	}

	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for claim poller to complete")
	}
	doneSt := mgr.Status()
	if !doneSt.Connected || doneSt.Pending || doneSt.Login != "boat-claim-user" || doneSt.Email != "claim@boat.test" {
		t.Fatalf("status after claim completion = %+v", doneSt)
	}

	// 4. Single-flight jwt-bearer rotation refreshes access_token and rotates identity_assertion.
	stored, _ := secrets.Get(protocol.SandboxProviderBoat)
	stored[CredTokenExpiresAt] = time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339Nano)
	_ = secrets.Set(protocol.SandboxProviderBoat, stored)

	var wg sync.WaitGroup
	gotToks := make([]string, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if fresh, ferr := mgr.EnsureFreshCreds(context.Background(), stored); ferr == nil {
				gotToks[idx] = BoatBearerToken(fresh)
			}
		}(i)
	}
	wg.Wait()
	for i, tok := range gotToks {
		if tok != "boat_claim_tok_v2" {
			t.Fatalf("caller %d got token %q, want boat_claim_tok_v2", i, tok)
		}
	}
	if jwtRefreshCalls.Load() != 1 {
		t.Fatalf("expected 1 single-flight jwt-bearer refresh, got %d", jwtRefreshCalls.Load())
	}
	afterRot, _ := secrets.Get(protocol.SandboxProviderBoat)
	if afterRot[CredIdentityAssertion] != "eyJ_assertion_v2" {
		t.Fatalf("expected rotated identity_assertion eyJ_assertion_v2, got %q", afterRot[CredIdentityAssertion])
	}

	// 5. Disconnect revokes access_token with token_type_hint=access_token and wipes assertion.
	if err := mgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if tok, _ := revokeTokenSeen.Load().(string); tok != "boat_claim_tok_v2" {
		t.Fatalf("revoked token = %q, want boat_claim_tok_v2", tok)
	}
	if hint, _ := revokeHintSeen.Load().(string); hint != "access_token" {
		t.Fatalf("revoke token_type_hint = %q, want access_token", hint)
	}
	if afterDisc, _ := secrets.Get(protocol.SandboxProviderBoat); afterDisc[CredIdentityAssertion] != "" || afterDisc[CredAccessToken] != "" {
		t.Fatalf("expected credentials wiped on Disconnect, got %+v", afterDisc)
	}

	// 6. Revoked assertion (invalid_grant) marks connection revoked cleanly.
	revokedAssertion.Store(true)
	_ = secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:        "oauth",
		CredAccessToken:       "boat_expired",
		CredTokenExpiresAt:    time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
		CredIdentityAssertion: "eyJ_assertion_v1",
		CredBaseURL:           srv.URL + "/api/v1",
	})
	expCreds, _ := secrets.Get(protocol.SandboxProviderBoat)
	if _, err := mgr.EnsureFreshCreds(context.Background(), expCreds); !errors.Is(err, ErrBoatOAuthRevoked) {
		t.Fatalf("expected ErrBoatOAuthRevoked, got %v", err)
	}
	if stRev := secrets.Status(protocol.SandboxProviderBoat); stRev.Configured || !stRev.Revoked {
		t.Fatalf("expected revoked status, got %+v", stRev)
	}

	// 7. service_auth_not_enabled falls back transparently to anonymous + /agent/identity/claim.
	disableSvcAuth.Store(true)
	claimPollCalls.Store(0)
	anonSt, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "fallback@boat.test",
		BaseURL: srv.URL + "/api/v1",
	})
	if err != nil || !anonSt.Pending || anonSt.UserCode != "777888" {
		t.Fatalf("anonymous claim fallback mismatch: %+v err=%v", anonSt, err)
	}
	mgr.CancelFlow()
}

func TestBoatClaimReviewRegressions(t *testing.T) {
	// S1 + S3 + S5 + S6 + S7 + S8 regression coverage.
	var (
		pollStep        atomic.Int32
		blockProfile    atomic.Bool
		profileStarted  = make(chan struct{}, 2)
		releaseProfile  = make(chan struct{}, 2)
		blockPoll       atomic.Bool
		pollBlocked     = make(chan struct{}, 1)
		failRevoke      atomic.Bool
		revokeAttempts  atomic.Int32
		refreshAttempts atomic.Int32
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/agent/identity":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"claim_token":      "claim_reg_1",
				"user_code":        "112233",
				"verification_uri": srv.URL + "/api/boat/agent/identity/claim?claim_attempt_token=reg1",
				"expires_in":       120,
				"interval":         1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/token":
			_ = r.ParseForm()
			switch r.Form.Get("grant_type") {
			case boatGrantTypeClaim:
				if blockPoll.Load() {
					select {
					case pollBlocked <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					return
				}
				switch pollStep.Add(1) {
				case 1:
					w.WriteHeader(http.StatusTooManyRequests)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "rate_limited"})
				case 2:
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
				default:
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":       "boat_tok_reg",
						"expires_in":         3600,
						"identity_assertion": "eyJ_reg_1",
						"assertion_expires":  time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339),
					})
				}
			case boatGrantTypeJWTBearer:
				refreshAttempts.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			if blockProfile.Load() {
				select {
				case profileStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseProfile:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{"login": "reg-user", "email": "reg@boat.test"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/boat/oauth2/revoke":
			revokeAttempts.Add(1)
			if failRevoke.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	secrets := NewSecretStore(t.TempDir())
	reg := NewRegistry(secrets, NewBoatAdapter())
	mgr := reg.BoatOAuth()
	mgr.SetHTTPClient(srv.Client())
	mgr.SetClaimPollInterval(10 * time.Millisecond)

	// S7: HTTP 429 and 503 during claim polling back off & retry, then succeed.
	changed := make(chan struct{}, 8)
	mgr.SetOnChange(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "reg@boat.test",
		BaseURL: srv.URL + "/api/v1",
	}); err != nil {
		t.Fatalf("StartFlow (429/503 retry): %v", err)
	}
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for claim flow to recover after 429 and 503")
	}
	if !mgr.Status().Connected {
		t.Fatalf("expected Connected after 429/503 retries, got %+v", mgr.Status())
	}

	// S5: Disconnect returns error and retains credentials when Boat revoke fails; retry succeeds.
	failRevoke.Store(true)
	if err := mgr.Disconnect(context.Background()); err == nil {
		t.Fatal("expected Disconnect to fail when Boat revoke returns 502")
	}
	if st := secrets.Status(protocol.SandboxProviderBoat); !st.Configured {
		t.Fatalf("expected credentials retained for retry after failed revoke, got %+v", st)
	}
	failRevoke.Store(false)
	if err := mgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("expected Disconnect retry to succeed: %v", err)
	}
	if st := secrets.Status(protocol.SandboxProviderBoat); st.Configured {
		t.Fatalf("expected credentials cleared after successful revoke, got %+v", st)
	}

	// S6: EnsureFreshCreds with stale expired snapshot after Disconnect returns ErrMissingCredentials
	// and does NOT call Boat refresh or recreate a revoked record.
	staleCreds := map[string]string{
		CredAuthMethod:        "oauth",
		CredAccessToken:       "boat_stale",
		CredTokenExpiresAt:    time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
		CredIdentityAssertion: "eyJ_stale",
		CredBaseURL:           srv.URL + "/api/v1",
	}
	if _, err := mgr.EnsureFreshCreds(context.Background(), staleCreds); !errors.Is(err, ErrMissingCredentials) {
		t.Fatalf("expected ErrMissingCredentials after Disconnect, got %v", err)
	}
	if refreshAttempts.Load() != 0 {
		t.Fatalf("expected 0 refresh attempts after Disconnect, got %d", refreshAttempts.Load())
	}
	if st := secrets.Status(protocol.SandboxProviderBoat); st.Revoked || st.Configured {
		t.Fatalf("expected clean store (not recreated revoked record), got %+v", st)
	}

	// S1: Changing Boat origin via SetCredentials cancels any pending claim flow.
	pollStep.Store(0)
	blockPoll.Store(true)
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "reg@boat.test",
		BaseURL: srv.URL + "/api/v1",
	}); err != nil {
		t.Fatalf("StartFlow (origin cancel): %v", err)
	}
	if _, err := reg.SetCredentials(context.Background(), protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		BaseURL:    "https://other-origin.example/api/v1",
	}); err != nil {
		t.Fatalf("SetCredentials(origin change): %v", err)
	}
	if mgr.Status().Pending {
		t.Fatal("expected pending claim cancelled when Boat origin changed")
	}

	// S1: Saving default-origin tokens must persist explicit DefaultBoatBaseURL, never inheriting a custom URL.
	if err := mgr.saveOAuthCredentialsLocked(BoatOAuthTokens{
		AccessToken: "tok_default_origin",
		ExpiresAt:   time.Now().UTC().Add(time.Hour),
	}, "", "", DefaultBoatBaseURL, "", "u", "u@boat.test"); err != nil {
		t.Fatalf("saveOAuthCredentialsLocked: %v", err)
	}
	if saved, _ := secrets.Get(protocol.SandboxProviderBoat); saved[CredBaseURL] != DefaultBoatBaseURL {
		t.Fatalf("expected explicit DefaultBoatBaseURL persisted, got %q", saved[CredBaseURL])
	}
	_ = secrets.Delete(protocol.SandboxProviderBoat)

	// S3: CancelFlow during in-flight FetchProfile must prevent credentials from being saved.
	blockPoll.Store(false)
	blockProfile.Store(true)
	pollStep.Store(2) // succeed immediately on first poll
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "reg@boat.test",
		BaseURL: srv.URL + "/api/v1",
	}); err != nil {
		t.Fatalf("StartFlow (cancel during profile): %v", err)
	}
	select {
	case <-profileStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for FetchProfile to start")
	}
	mgr.CancelFlow()
	releaseProfile <- struct{}{}
	time.Sleep(40 * time.Millisecond)
	if st := secrets.Status(protocol.SandboxProviderBoat); st.Configured {
		t.Fatalf("cancelled claim must not save credentials after CancelFlow, got %+v", st)
	}

	// S8: Signing in after revocation exposes OAuthPending=true & OAuthError="" separately from revoked Error,
	// and publishes terminal OAuthError without being masked by the revoked Error.
	_ = secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:   "oauth",
		CredOAuthRevoked: "true",
		CredBaseURL:      srv.URL + "/api/v1",
	})
	blockProfile.Store(false)
	blockPoll.Store(true)
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Email:   "reg@boat.test",
		BaseURL: srv.URL + "/api/v1",
	}); err != nil {
		t.Fatalf("StartFlow (after revoke): %v", err)
	}
	provs := reg.ListProviders(context.Background())
	if len(provs) == 0 || !provs[0].Credentials.Revoked || !provs[0].Credentials.OAuthPending || provs[0].Credentials.OAuthError != "" {
		t.Fatalf("expected Revoked=true, OAuthPending=true, OAuthError='' during sign-in; got %+v", provs)
	}
	mgr.CancelFlow()

	// S7: Deadline expiry during an in-flight HTTP poll publishes expiry error and notifies change.
	blockPoll.Store(true)
	shortCancelCtx, shortCancel := context.WithCancel(context.Background())
	shortFlow := &pendingBoatOAuthFlow{
		gen:          99,
		mode:         BoatOAuthModeClaim,
		claimToken:   "claim_exp_inflight",
		userCode:     "999000",
		baseURL:      srv.URL + "/api/v1",
		pollInterval: 10 * time.Millisecond,
		expiresAt:    time.Now().UTC().Add(60 * time.Millisecond),
		ctx:          shortCancelCtx,
		cancel:       shortCancel,
	}
	mgr.flowMu.Lock()
	mgr.flowGen = 99
	mgr.pending = shortFlow
	mgr.lastError = ""
	mgr.lastErrorGen = 0
	mgr.flowMu.Unlock()
	for len(changed) > 0 {
		<-changed
	}
	go mgr.pollClaimFlow(shortCancelCtx, 60*time.Millisecond, shortFlow)
	select {
	case <-pollBlocked:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for in-flight poll to enter HTTP handler")
	}
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected notifyChange when deadline expires during in-flight HTTP poll")
	}
	provsAfter := reg.ListProviders(context.Background())
	if provsAfter[0].Credentials.OAuthPending || provsAfter[0].Credentials.OAuthFlowID != 99 || !strings.Contains(provsAfter[0].Credentials.OAuthError, "expired") {
		t.Fatalf("expected terminal OAuthError with OAuthFlowID=99 (unmasked by revoked Error), got %+v", provsAfter[0].Credentials)
	}

	// S7: If PollClaimToken succeeds right before TTL expires during FetchProfile,
	// already-redeemed tokens are still committed instead of silently dropped.
	_ = secrets.Delete(protocol.SandboxProviderBoat)
	blockPoll.Store(false)
	pollStep.Store(2)
	blockProfile.Store(true)
	profCancelCtx, profCancel := context.WithCancel(context.Background())
	profFlow := &pendingBoatOAuthFlow{
		mode:         BoatOAuthModeClaim,
		claimToken:   "claim_redeemed_before_ttl",
		userCode:     "555444",
		email:        "reg@boat.test",
		baseURL:      srv.URL + "/api/v1",
		pollInterval: 5 * time.Millisecond,
		expiresAt:    time.Now().UTC().Add(35 * time.Millisecond),
		ctx:          profCancelCtx,
		cancel:       profCancel,
	}
	mgr.flowMu.Lock()
	mgr.pending = profFlow
	mgr.lastError = ""
	mgr.flowMu.Unlock()
	for len(changed) > 0 {
		<-changed
	}
	go mgr.pollClaimFlow(profCancelCtx, 35*time.Millisecond, profFlow)
	select {
	case <-profileStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for FetchProfile during TTL boundary test")
	}
	// Let the 35ms poll TTL expire while FetchProfile is still blocked.
	time.Sleep(55 * time.Millisecond)
	releaseProfile <- struct{}{}
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected notifyChange when already-redeemed tokens commit after poll TTL")
	}
	if !mgr.Status().Connected {
		t.Fatalf("expected redeemed tokens committed after poll TTL elapsed during FetchProfile, got %+v", mgr.Status())
	}

	// S2: Mode="claim" with blank email must NEVER silently switch to PKCE even when a client_id is stored.
	_ = secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredOAuthClientID: "boat_stored_client",
		CredBaseURL:       srv.URL + "/api/v1",
	})
	if _, err := mgr.StartFlow(context.Background(), BoatOAuthStartOptions{
		Mode:    BoatOAuthModeClaim,
		BaseURL: srv.URL + "/api/v1",
	}); !errors.Is(err, ErrBoatEmailRequired) {
		t.Fatalf("expected Mode=claim with blank email to stay in claim mode (ErrBoatEmailRequired), got %v", err)
	}
}

func TestBoatStartDoesNotResumeAfterFailedStateCheck(t *testing.T) {
	var resumes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			resumes.Add(1)
		}
		switch r.URL.Path {
		case "/sandboxes/archiving":
			_, _ = w.Write([]byte(`{"sandbox":{"id":"archiving","state":"archiving"}}`))
		case "/sandboxes/gone":
			_, _ = w.Write([]byte(`{"sandbox":{"id":"gone","state":"cancelled"}}`))
		default:
			http.Error(w, "provider unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	adapter := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	creds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: "test"}
	previous := BoatArchivingWaitTimeout
	BoatArchivingWaitTimeout = 10 * time.Millisecond
	defer func() { BoatArchivingWaitTimeout = previous }()
	for _, id := range []string{"archiving", "gone", "unavailable"} {
		if _, err := adapter.Start(context.Background(), creds, id); err == nil {
			t.Fatalf("expected start failure for %s", id)
		}
	}
	if resumes.Load() != 0 {
		t.Fatalf("unexpected resume requests: %d", resumes.Load())
	}
}

// A fresh machine is for a sandbox whose stop has finished, also if Boat still shows it
// as running or as stopping at first.
func TestBoatStartFresh(t *testing.T) {
	states := []string{"ready", "archiving", "archived"}
	var asked []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx/resume" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["state"] = states[0]
			asked = append(asked, body)
			_, _ = w.Write([]byte(`{"sandbox":{"id":"bx","state":"ready"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"sandbox":{"id":"bx","state":"` + states[0] + `"}}`))
		if len(states) > 1 {
			states = states[1:]
		}
	}))
	defer srv.Close()
	previous := BoatLifecyclePollInterval
	BoatLifecyclePollInterval = time.Millisecond
	defer func() { BoatLifecyclePollInterval = previous }()
	adapter := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	inst, err := adapter.StartFresh(t.Context(), map[string]string{CredAuthMethod: "oauth", CredAccessToken: "test"}, "bx", 600)
	if err != nil || inst.State != StateRunning {
		t.Fatalf("%+v, %v", inst, err)
	}
	if len(asked) != 1 || asked[0]["state"] != "archived" || asked[0]["freshMachine"] != true || asked[0]["noEnv"] != true || asked[0]["ttlSeconds"] != 600.0 {
		t.Errorf("Boat was asked for %+v", asked)
	}
}
