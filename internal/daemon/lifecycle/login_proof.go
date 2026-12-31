package lifecycle

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// LoginProofPath is where novad proves that it knows a login, before a hub sends it
// that. Anybody can say the ID of a novad. So the hub sends a random value, and novad
// returns an HMAC of it, whose key is the hash of the login: of some logins it keeps
// no more. It needs no login itself.
const LoginProofPath = "/api/prove"

const loginNonceSize = 32

var (
	// ErrNoLoginProof is a novad from before this check, or something that says so.
	ErrNoLoginProof = errors.New("novad is too old to prove that it knows the login")
	// ErrLoginUnknown is an answer that the login isn't known there, or no longer.
	ErrLoginUnknown = errors.New("novad doesn't know the login")
	// ErrNotProven is an answer from something that doesn't know the login.
	ErrNotProven = errors.New("Whoever answers at the machine's address could not prove that it is its Nova")
)

type loginQuestion struct {
	Login string `json:"login"` // Says which login is meant, and nothing about it.
	Nonce []byte `json:"nonce"`
}

type loginAnswer struct {
	HostID string `json:"hostId,omitempty"`
	Proof  []byte `json:"proof,omitempty"`
}

func signWithLogin(hash, label string, parts ...string) []byte {
	mac := hmac.New(sha256.New, []byte(hash))
	mac.Write([]byte("nova " + label + ":" + strings.Join(parts, "")))
	return mac.Sum(nil)
}

// LoginID names the login with this HashToken.
func LoginID(hash string) string { return fmt.Sprintf("%x", signWithLogin(hash, "login id")[:12]) }

// The nonce always has the same size, so the parts can't be read in another way.
func loginProof(hash string, nonce []byte, hostID string) []byte {
	return signWithLogin(hash, "login proof", string(nonce), hostID)
}

// AnswerLoginProof is novad's side. hashes are the HashToken of every login that it
// accepts now. One that it never knew and a revoked one get the same answer.
func AnswerLoginProof(w http.ResponseWriter, r *http.Request, hostID string, hashes func(context.Context) ([]string, error)) {
	var q loginQuestion
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&q); err != nil || len(q.Nonce) != loginNonceSize {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	known, err := hashes(r.Context())
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var a loginAnswer
	for _, hash := range known {
		if hmac.Equal([]byte(LoginID(hash)), []byte(q.Login)) {
			a = loginAnswer{hostID, loginProof(hash, q.Nonce, hostID)}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(a)
}

// AskLoginProof has whoever answers at base prove that it knows token, and returns its
// host ID. base has no slash at its end. It doesn't send the token, so headers must
// have no login for novad. Any error but the ones above says that it isn't clear.
func AskLoginProof(ctx context.Context, client *http.Client, base string, headers map[string]string, token string) (hostID string, err error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", errors.New("the machine's address can't be used") // The parser's error has all of it.
	}
	if u.Path += LoginProofPath; u.RawPath != "" {
		u.RawPath += LoginProofPath
	}
	u.Fragment = ""
	hash, nonce := HashToken(token), make([]byte, loginNonceSize)
	_, _ = rand.Read(nonce) // It never fails.
	body, _ := json.Marshal(loginQuestion{LoginID(hash), nonce})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return "", errors.New("the machine's address can't be used")
	}
	for k, v := range headers {
		if k = strings.TrimSpace(k); k != "" {
			req.Header.Set(k, v)
		}
	}
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	if err != nil {
		return "", err
	}
	// In Go's own words: a proxy that doesn't find the machine says 404 too.
	if resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(raw)) == "404 page not found" {
		return "", ErrNoLoginProof
	}
	var a loginAnswer
	switch err := json.Unmarshal(raw, &a); {
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("POST %s returned status %d", LoginProofPath, resp.StatusCode)
	case err == nil && len(a.Proof) == 0:
		return "", ErrLoginUnknown
	case err != nil || !hmac.Equal(a.Proof, loginProof(hash, nonce, a.HostID)):
		return "", ErrNotProven
	}
	return a.HostID, nil
}
