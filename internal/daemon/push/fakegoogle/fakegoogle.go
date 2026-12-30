// Package fakegoogle stands in for Google in tests of notifications.
package fakegoogle

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
)

// Server takes the notifications of the project "nova-test".
type Server struct {
	*httptest.Server
	Key *rsa.PrivateKey

	mu     sync.Mutex
	sent   []string
	logins int
	refuse func(http.ResponseWriter) bool

	OnSend func() // runs once, as a message arrives, and may call Accept
}

func New(t testing.TB) *Server {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &Server{Key: key}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

// Keys are the two files that Firebase would give out.
func (g *Server) Keys() protocol.PushSetKeysParams {
	der, _ := x509.MarshalPKCS8PrivateKey(g.Key)
	account, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "nova-test", "private_key_id": "key-1", "client_email": "push@nova-test.example",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	return protocol.PushSetKeysParams{ServiceAccount: string(account), GoogleServices: `{"project_info":{"project_number":"42","project_id":"nova-test"},"client":[
		{"client_info":{"mobilesdk_app_id":"other","android_client_info":{"package_name":"com.example"}},"api_key":[{"current_key":"no"}]},
		{"client_info":{"mobilesdk_app_id":"1:42:android:1","android_client_info":{"package_name":"dev.glitched.nova"}},"api_key":[{"current_key":"public-key"}]}]}`}
}

// Refuse has the server answer with status and body, until status is 0.
func (g *Server) Refuse(status int, retryAfter, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = func(w http.ResponseWriter) bool {
		if status == 0 {
			return false
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	}
}

// Accept ends what Refuse began, for OnSend.
func (g *Server) Accept() { g.refuse = nil }

// Take returns the messages that were sent since the last call, as JSON.
func (g *Server) Take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.sent
	g.sent = nil
	return out
}

func (g *Server) Logins() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.logins
}

func (g *Server) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.URL.Path == "/token":
		if err := g.checkLogin(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		g.logins++
		fmt.Fprintf(w, `{"access_token":"access-%d","expires_in":3600}`, g.logins)
	case r.URL.Path != "/v1/projects/nova-test/messages:send" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer access-%d", g.logins):
		http.Error(w, "{}", http.StatusUnauthorized)
	default:
		if during := g.OnSend; during != nil {
			g.OnSend = nil
			during()
		}
		if g.refuse != nil && g.refuse(w) {
			return
		}
		raw, _ := io.ReadAll(r.Body)
		g.sent = append(g.sent, string(raw))
	}
}

func (g *Server) checkLogin(r *http.Request) error {
	signed, sig, _ := cutLast(r.FormValue("assertion"), ".")
	raw, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(signed))
	if err := rsa.VerifyPKCS1v15(&g.Key.PublicKey, crypto.SHA256, sum[:], raw); err != nil {
		return err
	}
	_, claims, _ := strings.Cut(signed, ".")
	text, _ := base64.RawURLEncoding.DecodeString(claims)
	for _, want := range []string{`"iss":"push@nova-test.example"`, `"aud":"https://oauth2.googleapis.com/token"`, `"scope":"https://www.googleapis.com/auth/firebase.messaging"`} {
		if !strings.Contains(string(text), want) {
			return fmt.Errorf("%s lacks %s", text, want)
		}
	}
	return nil
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
