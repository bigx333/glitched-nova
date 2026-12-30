package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestHubRedirects(t *testing.T) {
	for _, tc := range []struct {
		first, last, to string
		want            string // "" follows, "plain" is a downgrade, "other" another address.
	}{
		{"http://hub:5000/healthz", "", "http://hub:5000/x/healthz", ""},
		{"https://hub/healthz", "", "https://HUB:443/x", ""},
		{"http://hub/healthz", "", "https://hub/healthz", ""},
		{"http://hub:8080/healthz", "", "https://hub:8443/healthz", ""},
		{"http://hub/healthz", "", "http://hub:8080/healthz", "other"},
		{"https://hub/healthz", "", "https://hub:8443/healthz", "other"},
		{"http://hub/healthz", "", "http://evil/healthz", "other"},
		{"http://hub/healthz", "", "https://evil/healthz", "other"},
		{"https://example.com/healthz", "", "https://hub.example.com/healthz", "other"},
		{"http://hub/healthz", "https://hub/healthz", "https://evil/healthz", "other"},
		{"https://hub/healthz", "", "http://hub/healthz", "plain"},
		{"http://hub/healthz", "https://hub/healthz", "http://hub/healthz", "plain"},
	} {
		parse := func(s string) *url.URL {
			u, err := url.Parse(s)
			if err != nil {
				t.Fatal(err)
			}
			return u
		}
		last := tc.last
		if last == "" {
			last = tc.first
		}
		got := ""
		err := checkHubRedirect(parse(tc.first), parse(last), parse(tc.to))
		if _, ok := errors.AsType[*HubRedirectError](err); ok {
			got = "other"
		} else if errors.Is(err, ErrHubTLSDowngrade) {
			got = "plain"
		} else if err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("%s by way of %s to %s: %q, want %q", tc.first, last, tc.to, got, tc.want)
		}
	}
}

// Whatever a client sends to a hub stays there when the hub names another place.
func TestNothingFollowsAHubElsewhere(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		http.NotFound(w, r)
	}))
	defer other.Close()
	var asked atomic.Int32
	healthy := true
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy && r.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "hub"})
			return
		}
		asked.Add(1)
		http.Redirect(w, r, other.URL+r.URL.Path+"?secret=1", http.StatusTemporaryRedirect)
	}))
	defer hub.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ws := "ws" + strings.TrimPrefix(hub.URL, "http") + "/ws"
	cli, err := New(Options{
		StaticConfig: &protocol.BootstrapConfig{HTTPURL: hub.URL, WSURL: ws, Token: "secret", ProtocolVersion: protocol.ProtocolVersion},
		TokenHeader:  "X-Hub-Token",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	for name, send := range map[string]func() error{
		"pairing code": func() error {
			_, _, err := RedeemPairingCode(ctx, nil, hub.URL, "NOVA-1234-5678", "")
			return err
		},
		"socket": func() error {
			_, _, err := cli.dialOnce(ctx)
			return err
		},
		"upload": func() error {
			_, err := cli.UploadAttachment(ctx, "th", "a.txt", "text/plain", strings.NewReader("a"))
			return err
		},
		"attachment": func() error {
			_, _, err := cli.DownloadAttachment(ctx, "a")
			return err
		},
		"artifact": func() error {
			_, _, err := cli.DownloadArtifact(ctx, "th", strings.Repeat("a", 64))
			return err
		},
		"artifact for another client": func() error {
			return cli.ProxyArtifactHTTP(ctx, httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), "th", strings.Repeat("a", 64))
		},
		"visual": func() error {
			_, _, err := cli.VisualDownload(ctx, "v", 0)
			return err
		},
	} {
		asked.Store(0)
		err := send()
		if _, ok := errors.AsType[*HubRedirectError](err); !ok || asked.Load() != 1 {
			t.Errorf("%s: %v, after %d requests", name, err, asked.Load())
		}
	}

	healthy = false
	_, err = ProbeHub(ctx, nil, hub.URL, "")
	want := hub.URL + " redirects to " + other.URL + ", which is another address. Nova doesn't send your login there. If you trust that address, use it as the machine's address."
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the other address got %d requests", n)
	}
}

// A proxy in front of a hub sends http to https, and may add to the path.
func TestPairingThroughAProxyThatWantsHTTPS(t *testing.T) {
	var code atomic.Value
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "hub"})
		case "/api/pair/redeem":
			http.Redirect(w, r, "/nova/api/pair/redeem", http.StatusPermanentRedirect)
		case "/nova/api/pair/redeem":
			var p protocol.HostPairRedeemParams
			_ = json.NewDecoder(r.Body).Decode(&p)
			code.Store(p.Code)
			_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{HostID: "hub", Token: "minted"})
		}
	}))
	defer secure.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secure.URL+r.URL.Path, http.StatusPermanentRedirect)
	}))
	defer plain.Close()

	res, _, err := RedeemPairingCode(t.Context(), secure.Client(), plain.URL, "NOVA-1234-5678", "")
	if err != nil || res.Token != "minted" || code.Load() != "NOVA-1234-5678" {
		t.Fatalf("got %+v, %v; the hub got the code %v", res, err, code.Load())
	}
}
