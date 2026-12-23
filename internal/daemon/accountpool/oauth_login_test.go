package accountpool

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestParseManualCode(t *testing.T) {
	cases := []struct {
		pasted, code, state string
		fails               bool
	}{
		{"https://console.anthropic.com/oauth/code/callback?code=c1&state=st", "c1", "st", false},
		{"https://x.example/cb?code=c1&state=other", "", "", true},
		{"c2#st", "c2", "st", false},
		{"c3#", "c3", "st", false},
		{"c4#bad", "", "", true},
		{"  c5  ", "c5", "st", false},
		{"   ", "", "", true},
	}
	for _, c := range cases {
		code, state, err := parseManualCode(c.pasted, "st")
		if (err != nil) != c.fails || code != c.code || state != c.state {
			t.Errorf("parseManualCode(%q) = %q %q %v", c.pasted, code, state, err)
		}
	}
}

func TestClaudeOAuthLoginPKCEExchange(t *testing.T) {
	var verifier string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["grant_type"] != "authorization_code" || body["code"] != "the-code" || body["client_id"] != claudeOAuthClientID {
				w.WriteHeader(400)
				return
			}
			verifier = body["code_verifier"]
			writeJSON(w, 200, nil, map[string]any{"access_token": "at", "refresh_token": "rt", "expires_in": 3600})
		case "/profile":
			if r.Header.Get("Authorization") != "Bearer at" || r.Header.Get("Anthropic-Beta") != claudeOAuthBeta {
				w.WriteHeader(401)
				return
			}
			writeJSON(w, 200, nil, map[string]any{
				"account":      map[string]any{"uuid": origUUID, "email": "p@example.com", "has_claude_max": true},
				"organization": map[string]any{"rate_limit_tier": "t5"},
			})
		}
	}))
	defer srv.Close()
	l := &ClaudeOAuthLogin{client: srv.Client(), now: func() int64 { return 1000 }, authorizeURL: "https://claude.ai/oauth/authorize", tokenURL: srv.URL + "/token", profileURL: srv.URL + "/profile"}
	id, authorize := l.Start()
	u, _ := url.Parse(authorize)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != claudeOAuthClientID || q.Get("redirect_uri") != claudeOAuthRedirectURI {
		t.Fatalf("authorize url = %s", authorize)
	}
	a, err := l.Complete(context.Background(), id, "the-code#"+q.Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(verifier))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
		t.Fatal("verifier does not match the challenge")
	}
	if a.Label != "p@example.com" || a.SubscriptionType != "max" || a.RateLimitTier != "t5" || a.AccountUUID != origUUID ||
		a.Secret.AccessToken != "at" || *a.Secret.ExpiresAt != 1000+3600_000 {
		t.Fatalf("account = %+v", a)
	}
	if _, err := l.Complete(context.Background(), id, "the-code"); err == nil {
		t.Fatal("a login session completes once")
	}
}

func TestCodexDeviceLoginFlow(t *testing.T) {
	var polls atomic.Int32
	idToken := fakeJWT(map[string]any{"email": "d@example.com", chatGPTAuthClaim: map[string]any{"chatgpt_account_id": "acct-9"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			writeJSON(w, 200, nil, map[string]any{"device_auth_id": "dev", "user_code": "ABCD", "interval": "5", "expires_in": 900})
		case "/api/accounts/deviceauth/token":
			switch polls.Add(1) {
			case 1:
				writeJSON(w, 400, nil, map[string]any{"error": map[string]any{"code": "slow_down"}})
			case 2:
				writeJSON(w, 403, nil, map[string]any{})
			default:
				writeJSON(w, 200, nil, map[string]any{"authorization_code": "ac", "code_challenge": "cc", "code_verifier": "cv"})
			}
		case "/oauth/token":
			_ = r.ParseForm()
			if r.PostForm.Get("code") != "ac" || r.PostForm.Get("code_verifier") != "cv" {
				w.WriteHeader(400)
				return
			}
			writeJSON(w, 200, nil, map[string]any{"access_token": "at", "refresh_token": "rt", "id_token": idToken})
		}
	}))
	defer srv.Close()
	now := int64(0)
	l := &CodexDeviceLogin{client: srv.Client(), now: func() int64 { return now }, authBaseURL: srv.URL, sessions: map[string]*codexDeviceSession{}}
	ctx := context.Background()
	start, err := l.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if start.IntervalMS != 5000 || start.ExpiresAt != 600_000 || start.VerificationURI != srv.URL+"/codex/device" {
		t.Fatalf("start = %+v", start)
	}
	if p := l.Poll(ctx, start.SessionID); !p.Pending || polls.Load() != 0 {
		t.Fatal("poll before the interval must not call the server")
	}
	now = 5000
	if p := l.Poll(ctx, start.SessionID); !p.Pending {
		t.Fatalf("slow_down poll = %+v", p)
	}
	now = 10_000
	if p := l.Poll(ctx, start.SessionID); !p.Pending || polls.Load() != 1 {
		t.Fatal("slow_down must widen the interval by 5s")
	}
	now = 15_000
	if p := l.Poll(ctx, start.SessionID); !p.Pending || polls.Load() != 2 {
		t.Fatal("403 means still pending")
	}
	now = 25_000
	p := l.Poll(ctx, start.SessionID)
	if p.Account == nil || p.Account.AccountID != "acct-9" || p.Account.Email != "d@example.com" || p.Account.Secret.IDToken != idToken {
		t.Fatalf("complete = %+v", p)
	}
	if p := l.Poll(ctx, start.SessionID); p.Message != errStartAgainNotFound {
		t.Fatalf("finished session = %+v", p)
	}

	again, _ := l.Start(ctx)
	if !l.Cancel(again.SessionID) || l.Cancel(again.SessionID) {
		t.Fatal("cancel reports whether the session existed")
	}
	expiring, _ := l.Start(ctx)
	now += 600_000
	if p := l.Poll(ctx, expiring.SessionID); p.Message != errCodeExpired {
		t.Fatalf("expired = %+v", p)
	}
}

func TestCodexDeviceLoginCancelDuringExchange(t *testing.T) {
	exchangeStarted := make(chan struct{})
	releaseExchange := make(chan struct{})
	idToken := fakeJWT(map[string]any{"email": "c@example.com", chatGPTAuthClaim: map[string]any{"chatgpt_account_id": "acct-cancel"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			writeJSON(w, 200, nil, map[string]any{"device_auth_id": "dev", "user_code": "WXYZ", "interval": "1", "expires_in": 900})
		case "/api/accounts/deviceauth/token":
			writeJSON(w, 200, nil, map[string]any{"authorization_code": "ac", "code_challenge": "cc", "code_verifier": "cv"})
		case "/oauth/token":
			close(exchangeStarted)
			select {
			case <-releaseExchange:
			case <-r.Context().Done():
				return
			}
			writeJSON(w, 200, nil, map[string]any{"access_token": "at", "refresh_token": "rt", "id_token": idToken})
		}
	}))
	defer srv.Close()

	now := int64(0)
	l := &CodexDeviceLogin{client: srv.Client(), now: func() int64 { return now }, authBaseURL: srv.URL, sessions: map[string]*codexDeviceSession{}}
	start, err := l.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now = 2000
	var committed atomic.Bool
	pollDone := make(chan CodexLoginPoll, 1)
	go func() {
		pollDone <- l.pollWithCommit(context.Background(), start.SessionID, func(context.Context, CodexDeviceAccount) error {
			committed.Store(true)
			return nil
		})
	}()
	<-exchangeStarted
	if !l.Cancel(start.SessionID) {
		t.Fatal("Cancel during token exchange must find and cancel the session")
	}
	close(releaseExchange)
	res := <-pollDone
	if res.Account != nil || committed.Load() {
		t.Fatalf("canceled login must not succeed or commit: res=%+v committed=%v", res, committed.Load())
	}
}

func fakeJWT(claims map[string]any) string {
	raw, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".sig"
}
