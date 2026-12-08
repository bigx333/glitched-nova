// Package accountpool routes Claude and Codex traffic through a pool of
// subscription or API-key accounts. Account metadata, quotas, and affinity
// live in SQLite (store package); credentials live in 0600 files owned by
// SecretStore so they never enter the database or an RPC payload.
package accountpool

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"glitched-nova/internal/protocol"
)

const (
	hubTokenPrefix         = "hub-token-"
	accountSecretPrefix    = "account-"
	hubTokenGraceMS        = int64(10 * 60 * 1000)
	hubTokenLastUsedPersMS = int64(60 * 1000)
)

var (
	safeIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	hubTokenPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	errSecretMissing = errors.New("account pool: secret not found")
)

// AccountSecret is the credential for one pooled account. OAuth accounts
// carry tokens; API-key accounts carry APIKey.
type AccountSecret struct {
	Kind         protocol.PoolAccountKind `json:"kind"`
	AccessToken  string                   `json:"accessToken,omitempty"`
	RefreshToken string                   `json:"refreshToken,omitempty"`
	ExpiresAt    *int64                   `json:"expiresAt,omitempty"`
	IDToken      string                   `json:"idToken,omitempty"`
	APIKey       string                   `json:"apiKey,omitempty"`
}

func (s AccountSecret) oauth() bool { return s.Kind == protocol.PoolAccountKindOAuth }

type priorHubToken struct {
	Value     string `json:"value"`
	ExpiresAt int64  `json:"expiresAt"`
}

type storedHubToken struct {
	HostID     string          `json:"hostId"`
	Value      string          `json:"value"`
	MintedAt   int64           `json:"mintedAt"`
	LastUsedAt *int64          `json:"lastUsedAt"`
	Previous   []priorHubToken `json:"previous"`
}

// SecretStore owns {dataDir}/account-pool/secrets: one file per account
// secret and one per host hub token. All writes are atomic temp+rename.
type SecretStore struct {
	dir string
	now func() int64

	mu        sync.Mutex
	loaded    bool
	tokens    map[string]*storedHubToken
	persisted map[string]*int64
}

// NewSecretStore returns a store rooted at {dataDir}/account-pool/secrets.
func NewSecretStore(dataDir string, now func() int64) *SecretStore {
	return &SecretStore{
		dir:       filepath.Join(dataDir, "account-pool", "secrets"),
		now:       now,
		tokens:    make(map[string]*storedHubToken),
		persisted: make(map[string]*int64),
	}
}

// Dir returns the secrets directory.
func (s *SecretStore) Dir() string { return s.dir }

func (s *SecretStore) ensureDir() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(s.dir, 0o700)
}

func (s *SecretStore) writeJSON(name string, v any) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, name+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(s.dir, name))
}

func accountSecretName(accountID string) (string, error) {
	if !safeIDPattern.MatchString(accountID) {
		return "", fmt.Errorf("account pool: unsafe account id %q", accountID)
	}
	return accountSecretPrefix + accountID + ".json", nil
}

// ReadAccount returns the secret for accountID.
func (s *SecretStore) ReadAccount(accountID string) (AccountSecret, error) {
	name, err := accountSecretName(accountID)
	if err != nil {
		return AccountSecret{}, err
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return AccountSecret{}, errSecretMissing
	}
	if err != nil {
		return AccountSecret{}, err
	}
	var out AccountSecret
	if err := json.Unmarshal(raw, &out); err != nil {
		return AccountSecret{}, fmt.Errorf("account pool: decode secret %s: %w", accountID, err)
	}
	if !out.Kind.Valid() {
		return AccountSecret{}, fmt.Errorf("account pool: secret %s has invalid kind %q", accountID, out.Kind)
	}
	return out, nil
}

// WriteAccount stores the secret for accountID.
func (s *SecretStore) WriteAccount(accountID string, secret AccountSecret) error {
	name, err := accountSecretName(accountID)
	if err != nil {
		return err
	}
	return s.writeJSON(name, secret)
}

// DeleteAccount removes the secret for accountID; a missing file is fine.
func (s *SecretStore) DeleteAccount(accountID string) error {
	name, err := accountSecretName(accountID)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// safeHostID maps a host id onto a file-name-safe token key.
func safeHostID(hostID string) string {
	if safeIDPattern.MatchString(hostID) {
		return hostID
	}
	sum := sha256.Sum256([]byte(hostID))
	return "h" + hex.EncodeToString(sum[:16])
}

func (s *SecretStore) tokenName(hostID string) string {
	return hubTokenPrefix + safeHostID(hostID) + ".json"
}

func (s *SecretStore) loadLocked() error {
	if s.loaded {
		return nil
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, hubTokenPrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			return err
		}
		var tok storedHubToken
		if err := json.Unmarshal(raw, &tok); err != nil || tok.HostID == "" || !hubTokenPattern.MatchString(tok.Value) {
			continue
		}
		s.tokens[tok.HostID] = &tok
		s.persisted[tok.HostID] = tok.LastUsedAt
	}
	s.loaded = true
	return nil
}

func (s *SecretStore) writeTokenLocked(tok *storedHubToken) error {
	if err := s.writeJSON(s.tokenName(tok.HostID), tok); err != nil {
		return err
	}
	s.tokens[tok.HostID] = tok
	s.persisted[tok.HostID] = tok.LastUsedAt
	return nil
}

func newTokenValue() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// pruneExpiredLocked drops previous tokens past their grace window.
func (s *SecretStore) pruneExpiredLocked(tok *storedHubToken, now int64) {
	kept := tok.Previous[:0:0]
	for _, p := range tok.Previous {
		if p.ExpiresAt > now {
			kept = append(kept, p)
		}
	}
	tok.Previous = kept
}

// ForHost returns hostID's hub token, minting one on first use.
func (s *SecretStore) ForHost(hostID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return "", err
	}
	if tok := s.tokens[hostID]; tok != nil {
		return tok.Value, nil
	}
	tok := &storedHubToken{HostID: hostID, Value: newTokenValue(), MintedAt: s.now(), Previous: []priorHubToken{}}
	if err := s.writeTokenLocked(tok); err != nil {
		return "", err
	}
	return tok.Value, nil
}

// Rotate mints a new token for hostID. The old one keeps working for ten
// minutes so running sessions can finish their turn.
func (s *SecretStore) Rotate(hostID string) (protocol.PoolHubTokenSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return protocol.PoolHubTokenSummary{}, err
	}
	now := s.now()
	next := &storedHubToken{HostID: hostID, Value: newTokenValue(), MintedAt: now, Previous: []priorHubToken{}}
	if cur := s.tokens[hostID]; cur != nil {
		s.pruneExpiredLocked(cur, now)
		next.Previous = append([]priorHubToken{{Value: cur.Value, ExpiresAt: now + hubTokenGraceMS}}, cur.Previous...)
	}
	if err := s.writeTokenLocked(next); err != nil {
		return protocol.PoolHubTokenSummary{}, err
	}
	return tokenSummary(next), nil
}

func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func tokenMatches(tok *storedHubToken, presented string, now int64) bool {
	match := tokenEqual(presented, tok.Value)
	for _, p := range tok.Previous {
		if tokenEqual(presented, p.Value) && p.ExpiresAt > now {
			match = true
		}
	}
	return match
}

// Authenticate returns the host that owns presented, or "" when no current
// or in-grace token matches.
func (s *SecretStore) Authenticate(presented string) (string, error) {
	if presented == "" {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return "", err
	}
	now := s.now()
	var matched *storedHubToken
	for _, tok := range s.tokens {
		if tokenMatches(tok, presented, now) {
			matched = tok
		}
	}
	if matched == nil {
		return "", nil
	}
	used := now
	next := *matched
	next.LastUsedAt = &used
	next.Previous = append([]priorHubToken(nil), matched.Previous...)
	s.pruneExpiredLocked(&next, now)
	persisted := s.persisted[matched.HostID]
	if persisted == nil || used-*persisted >= hubTokenLastUsedPersMS {
		if err := s.writeTokenLocked(&next); err != nil {
			return "", err
		}
	} else {
		s.tokens[matched.HostID] = &next
	}
	return matched.HostID, nil
}

// List summarizes every host token, ordered by host id.
func (s *SecretStore) List() ([]protocol.PoolHubTokenSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	out := make([]protocol.PoolHubTokenSummary, 0, len(s.tokens))
	for _, tok := range s.tokens {
		out = append(out, tokenSummary(tok))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HostID < out[j].HostID })
	return out, nil
}

// Prune deletes tokens for hosts not in keep.
func (s *SecretStore) Prune(keep []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	allowed := make(map[string]bool, len(keep))
	for _, id := range keep {
		allowed[id] = true
	}
	for hostID := range s.tokens {
		if allowed[hostID] {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, s.tokenName(hostID))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		delete(s.tokens, hostID)
		delete(s.persisted, hostID)
	}
	return nil
}

func tokenSummary(tok *storedHubToken) protocol.PoolHubTokenSummary {
	return protocol.PoolHubTokenSummary{HostID: tok.HostID, MintedAt: tok.MintedAt, LastUsedAt: tok.LastUsedAt}
}
