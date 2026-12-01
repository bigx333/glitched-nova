package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	// LocalHubID is the synthetic identifier for the local novad hub.
	LocalHubID = "local"

	hubsFileName       = "hubs.json"
	hubSecretsFileName = "hub-secrets.json"
	hubsFileVersion    = 1
	defaultHubTimeout  = 15 * time.Second
)

var (
	// ErrHubIdentityMismatch indicates a remote hub reported a different hostId
	// than the pinned expectedHostID or disagreed between /healthz and pairing/RPC.
	ErrHubIdentityMismatch = errors.New("client: hub hostId mismatch")
	// ErrHubTLSDowngrade indicates an https/wss-pinned hub attempted to connect
	// or redirect over plaintext http/ws.
	ErrHubTLSDowngrade = errors.New("client: refusing TLS downgrade to plaintext HTTP/WS")
	// ErrHubNotFound indicates a requested hub profile ID does not exist.
	ErrHubNotFound = errors.New("client: hub profile not found")
	// ErrHubCannotDeleteLocal indicates an attempt to delete the synthetic local hub.
	ErrHubCannotDeleteLocal = errors.New("client: cannot delete local hub profile")
	// ErrHubAmbiguous indicates a selector matched multiple saved hubs by name.
	ErrHubAmbiguous = errors.New("client: ambiguous hub selector")
)

// HubHTTPError records a non-2xx HTTP response returned by a remote hub endpoint.
type HubHTTPError struct {
	Op         string
	StatusCode int
	Message    string
}

func (e *HubHTTPError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("client: %s failed (HTTP %d)", e.Op, e.StatusCode)
	}
	return fmt.Sprintf("client: %s failed (HTTP %d): %s", e.Op, e.StatusCode, e.Message)
}

// HubKind distinguishes the local daemon hub from a remote VPS hub.
type HubKind string

const (
	HubKindLocal  HubKind = "local"
	HubKindRemote HubKind = "remote"
)

// HubProfile describes a selectable Nova control server (local daemon or remote VPS).
// Plaintext auth tokens are never stored in HubProfile; they live in HubSecretStore.
type HubProfile struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Kind            HubKind   `json:"kind"`
	Address         string    `json:"address,omitempty"`
	TokenHeader     string    `json:"tokenHeader,omitempty"`
	HostID          string    `json:"hostId,omitempty"`
	Hostname        string    `json:"hostname,omitempty"`
	Platform        string    `json:"platform,omitempty"`
	Arch            string    `json:"arch,omitempty"`
	Version         string    `json:"version,omitempty"`
	CreatedAt       time.Time `json:"createdAt,omitempty"`
	LastConnectedAt time.Time `json:"lastConnectedAt,omitempty"`
}

// LocalHubProfile returns the synthetic profile representing the local daemon.
func LocalHubProfile() HubProfile {
	return HubProfile{
		ID:   LocalHubID,
		Name: "Local",
		Kind: HubKindLocal,
	}
}

// HubSecretStore persists hub authentication tokens separately from hub profile metadata.
type HubSecretStore interface {
	Get(hubID string) (token string, err error)
	Set(hubID, token string) error
	Delete(hubID string) error
}

// FileHubSecretStore persists hub tokens as a 0600 atomic JSON file at
// {dataDir}/hub-secrets.json.
type FileHubSecretStore struct {
	mu      sync.RWMutex
	dataDir string
}

// NewFileHubSecretStore returns a FileHubSecretStore rooted at dataDir.
func NewFileHubSecretStore(dataDir string) *FileHubSecretStore {
	return &FileHubSecretStore{dataDir: strings.TrimSpace(dataDir)}
}

func (s *FileHubSecretStore) filePath() string {
	if s == nil || s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, hubSecretsFileName)
}

func (s *FileHubSecretStore) readLocked() (map[string]string, error) {
	path := s.filePath()
	if path == "" {
		return map[string]string{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]string{}, nil
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("client: decode %s: %w", hubSecretsFileName, err)
	}
	if out == nil {
		out = map[string]string{}
	}
	return out, nil
}

func (s *FileHubSecretStore) writeLocked(data map[string]string) error {
	path := s.filePath()
	if path == "" {
		return errors.New("client: secret store dataDir is required")
	}
	if len(data) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(path, raw, 0o600)
}

// Get retrieves the stored bearer token for hubID.
func (s *FileHubSecretStore) Get(hubID string) (string, error) {
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return "", os.ErrNotExist
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := s.readLocked()
	if err != nil {
		return "", err
	}
	tok, ok := data[hubID]
	if !ok || strings.TrimSpace(tok) == "" {
		return "", os.ErrNotExist
	}
	return tok, nil
}

// Set persists token for hubID atomically with 0600 permissions.
func (s *FileHubSecretStore) Set(hubID, token string) error {
	hubID = strings.TrimSpace(hubID)
	token = strings.TrimSpace(token)
	if hubID == "" {
		return errors.New("client: hubID is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.readLocked()
	if err != nil {
		return err
	}
	if token == "" {
		delete(data, hubID)
	} else {
		data[hubID] = token
	}
	return s.writeLocked(data)
}

// Delete removes any stored token for hubID.
func (s *FileHubSecretStore) Delete(hubID string) error {
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.readLocked()
	if err != nil {
		return err
	}
	if _, ok := data[hubID]; !ok {
		return nil
	}
	delete(data, hubID)
	return s.writeLocked(data)
}

type hubsFile struct {
	Version     int          `json:"version"`
	ActiveHubID string       `json:"activeHubId"`
	Profiles    []HubProfile `json:"profiles"`
}

// HubStore persists remote hub profiles and the active hub selection in
// {dataDir}/hubs.json (0600, atomic writes) while delegating token storage
// to HubSecretStore.
type HubStore struct {
	mu      sync.RWMutex
	dataDir string
	secrets HubSecretStore
}

// NewHubStore constructs a HubStore rooted at dataDir.
// If secrets is nil, FileHubSecretStore(dataDir) is used.
func NewHubStore(dataDir string, secrets HubSecretStore) *HubStore {
	dir := strings.TrimSpace(dataDir)
	if secrets == nil {
		secrets = NewFileHubSecretStore(dir)
	}
	return &HubStore{
		dataDir: dir,
		secrets: secrets,
	}
}

func (s *HubStore) filePath() string {
	if s == nil || s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, hubsFileName)
}

func (s *HubStore) readLocked() (hubsFile, error) {
	hf := hubsFile{
		Version:     hubsFileVersion,
		ActiveHubID: LocalHubID,
	}
	path := s.filePath()
	if path == "" {
		return hf, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return hf, nil
		}
		return hf, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return hf, nil
	}
	if err := json.Unmarshal(raw, &hf); err != nil {
		return hubsFile{}, fmt.Errorf("client: decode %s: %w", hubsFileName, err)
	}
	if hf.Version == 0 {
		hf.Version = hubsFileVersion
	}
	// Filter out any accidental synthetic local profile persisted on disk.
	filtered := make([]HubProfile, 0, len(hf.Profiles))
	for _, p := range hf.Profiles {
		if strings.TrimSpace(p.ID) == "" || strings.EqualFold(strings.TrimSpace(p.ID), LocalHubID) {
			continue
		}
		if p.Kind == "" {
			p.Kind = HubKindRemote
		}
		filtered = append(filtered, p)
	}
	hf.Profiles = filtered

	hf.ActiveHubID = strings.TrimSpace(hf.ActiveHubID)
	if hf.ActiveHubID == "" || !hubIDExists(hf.Profiles, hf.ActiveHubID) {
		hf.ActiveHubID = LocalHubID
	}
	return hf, nil
}

func (s *HubStore) writeLocked(hf hubsFile) error {
	path := s.filePath()
	if path == "" {
		return errors.New("client: hub store dataDir is required")
	}
	hf.Version = hubsFileVersion
	if hf.ActiveHubID == "" {
		hf.ActiveHubID = LocalHubID
	}
	if hf.Profiles == nil {
		hf.Profiles = []HubProfile{}
	}
	raw, err := json.MarshalIndent(hf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(path, raw, 0o600)
}

func hubIDExists(profiles []HubProfile, id string) bool {
	if id == LocalHubID {
		return true
	}
	for _, p := range profiles {
		if p.ID == id {
			return true
		}
	}
	return false
}

// List returns all hub profiles (always with the synthetic "local" profile first)
// along with the currently active hub ID.
func (s *HubStore) List() ([]HubProfile, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	hf, err := s.readLocked()
	if err != nil {
		return nil, "", err
	}
	out := make([]HubProfile, 0, 1+len(hf.Profiles))
	out = append(out, LocalHubProfile())
	out = append(out, hf.Profiles...)
	return out, hf.ActiveHubID, nil
}

// Get returns the hub profile matching id, including the synthetic "local" profile.
func (s *HubStore) Get(id string) (HubProfile, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return HubProfile{}, false, nil
	}
	if id == LocalHubID {
		return LocalHubProfile(), true, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	hf, err := s.readLocked()
	if err != nil {
		return HubProfile{}, false, err
	}
	for _, p := range hf.Profiles {
		if p.ID == id {
			return p, true, nil
		}
	}
	return HubProfile{}, false, nil
}

// Active returns the currently active HubProfile (defaulting to "local").
func (s *HubStore) Active() (HubProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	hf, err := s.readLocked()
	if err != nil {
		return HubProfile{}, err
	}
	if hf.ActiveHubID == LocalHubID {
		return LocalHubProfile(), nil
	}
	for _, p := range hf.Profiles {
		if p.ID == hf.ActiveHubID {
			return p, nil
		}
	}
	return LocalHubProfile(), nil
}

// SetActive updates the active hub ID after verifying it is "local" or an existing saved profile.
func (s *HubStore) SetActive(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: empty hub id", ErrHubNotFound)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	hf, err := s.readLocked()
	if err != nil {
		return err
	}
	if !hubIDExists(hf.Profiles, id) {
		return fmt.Errorf("%w: %s", ErrHubNotFound, id)
	}
	hf.ActiveHubID = id
	return s.writeLocked(hf)
}

// Save creates or updates a remote HubProfile. It normalizes Address, assigns a UUID
// if ID is empty, stores token in HubSecretStore when non-empty, and persists the
// profile without any plaintext token in hubs.json.
func (s *HubStore) Save(profile HubProfile, token string) (HubProfile, error) {
	profile.ID = strings.TrimSpace(profile.ID)
	profile.Name = strings.TrimSpace(profile.Name)
	profile.TokenHeader = strings.TrimSpace(profile.TokenHeader)
	profile.HostID = strings.TrimSpace(profile.HostID)
	profile.Hostname = strings.TrimSpace(profile.Hostname)
	profile.Platform = strings.TrimSpace(profile.Platform)
	profile.Arch = strings.TrimSpace(profile.Arch)
	profile.Version = strings.TrimSpace(profile.Version)
	token = strings.TrimSpace(token)

	if strings.EqualFold(profile.ID, LocalHubID) || profile.Kind == HubKindLocal {
		return HubProfile{}, errors.New("client: cannot save local hub profile")
	}
	profile.Kind = HubKindRemote

	httpBase, _, err := NormalizeHubAddress(profile.Address)
	if err != nil {
		return HubProfile{}, err
	}
	profile.Address = httpBase

	if profile.ID == "" {
		profile.ID = uuid.NewString()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	hf, err := s.readLocked()
	if err != nil {
		return HubProfile{}, err
	}

	existingIdx := -1
	for i, existing := range hf.Profiles {
		if existing.ID == profile.ID {
			existingIdx = i
			break
		}
	}

	if existingIdx >= 0 {
		existing := hf.Profiles[existingIdx]
		if err := ValidateNoTLSDowngrade(existing.Address, profile.Address); err != nil {
			return HubProfile{}, err
		}
		if profile.CreatedAt.IsZero() {
			profile.CreatedAt = existing.CreatedAt
		}
		if profile.LastConnectedAt.IsZero() {
			profile.LastConnectedAt = existing.LastConnectedAt
		}
	}
	if profile.CreatedAt.IsZero() {
		profile.CreatedAt = time.Now().UTC()
	}
	if profile.Name == "" {
		if profile.Hostname != "" {
			profile.Name = profile.Hostname
		} else if u, perr := url.Parse(profile.Address); perr == nil && u.Host != "" {
			profile.Name = u.Host
		} else {
			profile.Name = profile.ID
		}
	}

	if token != "" {
		if err := s.secrets.Set(profile.ID, token); err != nil {
			return HubProfile{}, fmt.Errorf("client: save hub secret: %w", err)
		}
	}

	if existingIdx >= 0 {
		hf.Profiles[existingIdx] = profile
	} else {
		hf.Profiles = append(hf.Profiles, profile)
	}

	if err := s.writeLocked(hf); err != nil {
		return HubProfile{}, err
	}
	return profile, nil
}

// Delete removes a saved remote hub profile and its stored secret.
// Deleting "local" is rejected. If the deleted hub was active, ActiveHubID resets to "local".
func (s *HubStore) Delete(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: empty hub id", ErrHubNotFound)
	}
	if strings.EqualFold(id, LocalHubID) {
		return ErrHubCannotDeleteLocal
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	hf, err := s.readLocked()
	if err != nil {
		return err
	}

	idx := -1
	for i, p := range hf.Profiles {
		if p.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("%w: %s", ErrHubNotFound, id)
	}

	if err := s.secrets.Delete(id); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("client: delete hub secret: %w", err)
	}

	hf.Profiles = append(hf.Profiles[:idx], hf.Profiles[idx+1:]...)
	if hf.ActiveHubID == id {
		hf.ActiveHubID = LocalHubID
	}
	return s.writeLocked(hf)
}

// TokenFor returns the stored authentication token for hub id from HubSecretStore.
func (s *HubStore) TokenFor(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == LocalHubID {
		return "", os.ErrNotExist
	}
	return s.secrets.Get(id)
}

// Resolve finds a hub profile matching selector by "local", exact ID, or unique
// case-insensitive Name.
func (s *HubStore) Resolve(selector string) (HubProfile, bool, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return HubProfile{}, false, nil
	}
	if strings.EqualFold(selector, LocalHubID) {
		return LocalHubProfile(), true, nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	hf, err := s.readLocked()
	if err != nil {
		return HubProfile{}, false, err
	}

	for _, p := range hf.Profiles {
		if p.ID == selector {
			return p, true, nil
		}
	}

	var matches []HubProfile
	for _, p := range hf.Profiles {
		if strings.EqualFold(p.Name, selector) {
			matches = append(matches, p)
		}
	}
	switch len(matches) {
	case 0:
		return HubProfile{}, false, nil
	case 1:
		return matches[0], true, nil
	default:
		return HubProfile{}, false, fmt.Errorf("%w: %q matches %d hubs", ErrHubAmbiguous, selector, len(matches))
	}
}

// --- Remote Hub Networking & Security Helpers ---

// NormalizeHubAddress validates and normalizes a remote hub URL or explicit host:port.
// It trims whitespace and trailing slashes, defaults scheme to http:// only when an
// explicit host:port has no scheme, derives ws://.../ws or wss://.../ws, and preserves
// any path prefix.
func NormalizeHubAddress(raw string) (httpBase string, wsURL string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("client: hub address is required")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", "", fmt.Errorf("client: invalid hub address %q", raw)
	}

	hasScheme := strings.Contains(raw, "://")
	candidate := raw
	if !hasScheme {
		candidate = "http://" + raw
	}

	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("client: invalid hub address %q", raw)
	}
	if u.User != nil {
		return "", "", fmt.Errorf("client: hub address must not contain credentials")
	}
	if u.Fragment != "" {
		return "", "", fmt.Errorf("client: hub address must not contain fragment")
	}

	hostname := strings.TrimSpace(u.Hostname())
	if hostname == "" {
		return "", "", fmt.Errorf("client: invalid hub address %q", raw)
	}

	portStr := u.Port()
	if !hasScheme && portStr == "" {
		return "", "", fmt.Errorf("client: hub address %q requires an explicit scheme (https:// or http://) or host:port", raw)
	}
	if portStr != "" {
		portNum, perr := strconv.Atoi(portStr)
		if perr != nil || portNum < 1 || portNum > 65535 {
			return "", "", fmt.Errorf("client: invalid port %q in hub address %q", portStr, raw)
		}
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
	case "ws":
		scheme = "http"
	case "wss":
		scheme = "https"
	default:
		return "", "", fmt.Errorf("client: unsupported hub URL scheme %q", u.Scheme)
	}

	basePath := strings.TrimRight(u.Path, "/")
	basePath = strings.TrimSuffix(basePath, "/ws")

	httpCopy := *u
	httpCopy.Scheme = scheme
	httpCopy.Path = basePath
	httpCopy.RawPath = ""
	httpCopy.Fragment = ""
	httpBase = httpCopy.String()

	wsScheme := "ws"
	if scheme == "https" {
		wsScheme = "wss"
	}
	wsCopy := *u
	wsCopy.Scheme = wsScheme
	wsCopy.Path = basePath + "/ws"
	wsCopy.RawPath = ""
	wsCopy.Fragment = ""
	wsURL = wsCopy.String()
	return httpBase, wsURL, nil
}

func appendHubURLPath(baseURL, suffix string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("client: invalid hub URL %q", baseURL)
	}
	u.Path = strings.TrimRight(u.Path, "/") + suffix
	u.RawPath = ""
	u.Fragment = ""
	return u.String(), nil
}

// ValidateNoTLSDowngrade rejects candidateAddr when pinnedAddr uses TLS (https/wss)
// and candidateAddr uses plaintext (http/ws).
func ValidateNoTLSDowngrade(pinnedAddr, candidateAddr string) error {
	pinnedAddr = strings.TrimSpace(pinnedAddr)
	if pinnedAddr == "" {
		return nil
	}
	pinnedHTTP, _, err := NormalizeHubAddress(pinnedAddr)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(pinnedHTTP, "https://") {
		return nil
	}
	candHTTP, _, err := NormalizeHubAddress(candidateAddr)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(candHTTP, "https://") {
		return ErrHubTLSDowngrade
	}
	return nil
}

// ProbeHub sends an unauthenticated GET {httpBase}/healthz request, verifies valid JSON
// and a non-empty hostId, enforces no TLS downgrade on redirects, and checks expectedHostID
// when non-empty.
func ProbeHub(ctx context.Context, httpClient *http.Client, address, expectedHostID string) (protocol.HealthStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, _, err := NormalizeHubAddress(address)
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	tlsRequired := strings.HasPrefix(httpBase, "https://")

	endpoint, err := appendHubURLPath(httpBase, "/healthz")
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return protocol.HealthStatus{}, err
	}

	cli := hubHTTPClient(httpClient, tlsRequired)
	resp, err := cli.Do(req)
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return protocol.HealthStatus{}, &HubHTTPError{
			Op:         "GET /healthz",
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(body)),
		}
	}

	var status protocol.HealthStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status); err != nil {
		return protocol.HealthStatus{}, fmt.Errorf("client: decode /healthz: %w", err)
	}

	expectedHostID = strings.TrimSpace(expectedHostID)
	status.HostID = strings.TrimSpace(status.HostID)
	if status.HostID == "" {
		if expectedHostID != "" {
			return status, fmt.Errorf("%w: expected %q, remote /healthz returned empty hostId", ErrHubIdentityMismatch, expectedHostID)
		}
		return status, errors.New("client: remote /healthz returned empty hostId")
	}
	if expectedHostID != "" && status.HostID != expectedHostID {
		return status, fmt.Errorf("%w: expected %q, remote /healthz returned %q", ErrHubIdentityMismatch, expectedHostID, status.HostID)
	}
	return status, nil
}

// RedeemPairingCode probes /healthz first, then redeems a one-time pairing code via
// POST {httpBase}/api/pair/redeem and cross-checks hostId between /healthz and the
// redeem response.
func RedeemPairingCode(ctx context.Context, httpClient *http.Client, address, code, label string) (protocol.HostPairRedeemResult, protocol.HealthStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return protocol.HostPairRedeemResult{}, protocol.HealthStatus{}, errors.New("client: pairing code is required")
	}

	httpBase, _, err := NormalizeHubAddress(address)
	if err != nil {
		return protocol.HostPairRedeemResult{}, protocol.HealthStatus{}, err
	}
	tlsRequired := strings.HasPrefix(httpBase, "https://")

	health, err := ProbeHub(ctx, httpClient, httpBase, "")
	if err != nil {
		return protocol.HostPairRedeemResult{}, health, err
	}

	payload, err := json.Marshal(protocol.HostPairRedeemParams{
		Code:  code,
		Label: strings.TrimSpace(label),
	})
	if err != nil {
		return protocol.HostPairRedeemResult{}, health, err
	}

	endpoint, err := appendHubURLPath(httpBase, "/api/pair/redeem")
	if err != nil {
		return protocol.HostPairRedeemResult{}, health, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return protocol.HostPairRedeemResult{}, health, err
	}
	req.Header.Set("Content-Type", "application/json")

	cli := hubHTTPClient(httpClient, tlsRequired)
	resp, err := cli.Do(req)
	if err != nil {
		return protocol.HostPairRedeemResult{}, health, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return protocol.HostPairRedeemResult{}, health, &HubHTTPError{
			Op:         "POST /api/pair/redeem",
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(body)),
		}
	}

	var res protocol.HostPairRedeemResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res); err != nil {
		return protocol.HostPairRedeemResult{}, health, fmt.Errorf("client: decode /api/pair/redeem: %w", err)
	}
	res.HostID = strings.TrimSpace(res.HostID)
	res.Token = strings.TrimSpace(res.Token)
	if res.Token == "" {
		return protocol.HostPairRedeemResult{}, health, errors.New("client: /api/pair/redeem returned empty token")
	}
	if health.HostID != "" && res.HostID != "" && health.HostID != res.HostID {
		return protocol.HostPairRedeemResult{}, health, fmt.Errorf("%w: /healthz reported %q but /api/pair/redeem reported %q",
			ErrHubIdentityMismatch, health.HostID, res.HostID)
	}
	if strings.TrimSpace(res.HTTPURL) != "" {
		if err := ValidateNoTLSDowngrade(httpBase, res.HTTPURL); err != nil {
			return protocol.HostPairRedeemResult{}, health, err
		}
	}
	return res, health, nil
}

// RemoteBootstrap returns a BootstrapFunc for connecting directly to a remote hub.
// When expectedHostID is non-empty, it probes /healthz first without credentials so
// bearer tokens are never transmitted to a spoofed host.
func RemoteBootstrap(address, token, tokenHeader string, expectedHostID string, httpClient *http.Client) BootstrapFunc {
	addr := strings.TrimSpace(address)
	tok := strings.TrimSpace(token)
	hdr := strings.TrimSpace(tokenHeader)
	pinnedHostID := strings.TrimSpace(expectedHostID)

	return func(ctx context.Context) (protocol.BootstrapConfig, error) {
		httpBase, wsURL, err := NormalizeHubAddress(addr)
		if err != nil {
			return protocol.BootstrapConfig{}, err
		}
		if err := ValidateNoTLSDowngrade(addr, httpBase); err != nil {
			return protocol.BootstrapConfig{}, err
		}
		var daemonInfo protocol.DaemonInfo
		if pinnedHostID != "" {
			health, err := ProbeHub(ctx, httpClient, httpBase, pinnedHostID)
			if err != nil {
				return protocol.BootstrapConfig{}, err
			}
			daemonInfo = protocol.DaemonInfo{
				HostID:          health.HostID,
				Platform:        health.Platform,
				Arch:            health.Arch,
				Version:         health.Version,
				BuildID:         health.BuildID,
				ProtocolVersion: health.ProtocolVersion,
				Capabilities:    health.Capabilities,
				HTTPURL:         httpBase,
				WSURL:           wsURL,
			}
		}
		return protocol.BootstrapConfig{
			HTTPURL:         httpBase,
			WSURL:           wsURL,
			Token:           tok,
			TokenHeader:     hdr,
			Scope:           protocol.ScopeFull,
			ProtocolVersion: protocol.ProtocolVersion,
			Daemon:          daemonInfo,
		}, nil
	}
}

// TestHubAuth probes /healthz (verifying expectedHostID before transmitting any token),
// then opens a short-lived Client using RemoteBootstrap and invokes daemon.info to prove
// that token authenticates against the remote hub.
func TestHubAuth(ctx context.Context, httpClient *http.Client, address, token, tokenHeader, expectedHostID string) (protocol.HealthStatus, protocol.DaemonInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, _, err := NormalizeHubAddress(address)
	if err != nil {
		return protocol.HealthStatus{}, protocol.DaemonInfo{}, err
	}

	// Probe unauthenticated /healthz and verify pinned hostId BEFORE sending credentials.
	health, err := ProbeHub(ctx, httpClient, httpBase, expectedHostID)
	if err != nil {
		return health, protocol.DaemonInfo{}, err
	}

	token = strings.TrimSpace(token)
	if token == "" {
		return health, protocol.DaemonInfo{}, errors.New("client: hub token is required")
	}

	pinnedHostID := strings.TrimSpace(expectedHostID)
	if pinnedHostID == "" {
		pinnedHostID = health.HostID
	}

	tlsRequired := strings.HasPrefix(httpBase, "https://")
	cli, err := New(Options{
		Bootstrap:   RemoteBootstrap(httpBase, token, tokenHeader, pinnedHostID, httpClient),
		HTTPClient:  hubHTTPClient(httpClient, tlsRequired),
		TokenHeader: strings.TrimSpace(tokenHeader),
		DialTimeout: defaultHubTimeout,
	})
	if err != nil {
		return health, protocol.DaemonInfo{}, err
	}
	defer cli.Close()

	if err := cli.Connect(ctx); err != nil {
		return health, protocol.DaemonInfo{}, err
	}

	info, err := cli.DaemonInfo(ctx)
	if err != nil {
		return health, protocol.DaemonInfo{}, err
	}
	if pinnedHostID != "" && strings.TrimSpace(info.HostID) != "" && strings.TrimSpace(info.HostID) != pinnedHostID {
		return health, *info, fmt.Errorf("%w: expected %q, daemon.info returned %q", ErrHubIdentityMismatch, pinnedHostID, info.HostID)
	}
	return health, *info, nil
}

func hubHTTPClient(base *http.Client, tlsRequired bool) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: defaultHubTimeout}
	}
	cp := *base
	origCheck := base.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if tlsRequired && !strings.EqualFold(req.URL.Scheme, "https") {
			return ErrHubTLSDowngrade
		}
		if len(via) > 0 && strings.EqualFold(via[0].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return ErrHubTLSDowngrade
		}
		if origCheck != nil {
			return origCheck(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cp
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}

	base := filepath.Base(path)
	var tmpPath string
	var f *os.File
	var openErr error
	for i := 0; i < 8; i++ {
		suffixBytes := make([]byte, 8)
		if _, err := rand.Read(suffixBytes); err != nil {
			return fmt.Errorf("generate temp suffix: %w", err)
		}
		tmpPath = filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", base, hex.EncodeToString(suffixBytes)))
		f, openErr = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if openErr == nil {
			break
		}
		if !errors.Is(openErr, os.ErrExist) {
			return fmt.Errorf("create temp file %s: %w", tmpPath, openErr)
		}
	}
	if openErr != nil {
		return fmt.Errorf("create unique temp file for %s: %w", path, openErr)
	}

	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	if _, err := f.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp file %s -> %s: %w", tmpPath, path, err)
	}
	return nil
}
