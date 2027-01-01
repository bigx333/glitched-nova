package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/protocol"
)

const (
	// SecretServiceName is the legacy credential service name retained for compatibility.
	SecretServiceName = "glitched-nova.sandbox"

	// SecretFallbackFileName is the atomic 0600 credentials file inside dataDir
	// used by default to store sandbox provider credentials.
	SecretFallbackFileName = "sandbox-secrets.json"
)

// SecretBackend abstracts optional external secret storage (primarily for tests
// verifying backend fallback behavior).
type SecretBackend interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

type providerEnvMapping struct {
	APIKeyEnv  string
	BaseURLEnv string
	ExtraEnvs  map[string]string
}

var defaultProviderEnvMappings = map[protocol.SandboxProviderID]providerEnvMapping{
	protocol.SandboxProviderBoat: {
		BaseURLEnv: "BOAT_API_URL",
		ExtraEnvs: map[string]string{
			CredOrg:               "BOAT_ORG",
			CredOAuthClientID:     "BOAT_OAUTH_CLIENT_ID",
			CredOAuthClientSecret: "BOAT_OAUTH_CLIENT_SECRET",
		},
	},
	protocol.SandboxProviderInstaBox: {APIKeyEnv: "INSTABOX_API_KEY"},
	protocol.SandboxProviderDocker: {
		ExtraEnvs: map[string]string{CredSocketPath: "DOCKER_HOST"},
	},
}

// SecretStoreOptions customizes SecretStore construction (primarily for tests).
type SecretStoreOptions struct {
	DataDir         string
	Backend         SecretBackend
	DisableKeychain bool
	DisableEnv      bool
	EnvLookup       func(string) string
}

// SecretStore manages BYOA/K sandbox provider credentials strictly on the local machine.
// By default it stores credentials in an atomic 0600 JSON file ({dataDir}/sandbox-secrets.json)
// with optional environment variable fallback, and supports an explicit SecretBackend override
// (primarily for unit tests).
type SecretStore struct {
	mu              sync.RWMutex
	dataDir         string
	backend         SecretBackend
	disableKeychain bool
	disableEnv      bool
	envLookup       func(string) string
}

// NewSecretStore creates a SecretStore backed by an atomic 0600 JSON file
// inside dataDir ({dataDir}/sandbox-secrets.json) plus env-var fallback.
func NewSecretStore(dataDir string) *SecretStore {
	return NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir: dataDir,
	})
}

// NewSecretStoreWithOptions creates a SecretStore with explicit options.
// When opts.Backend is nil, credentials are always stored in the 0600 JSON file
// inside dataDir (with env-var fallback) without touching any OS keychain.
func NewSecretStoreWithOptions(opts SecretStoreOptions) *SecretStore {
	lookup := opts.EnvLookup
	if lookup == nil {
		lookup = os.Getenv
	}
	disableKeychain := opts.DisableKeychain
	backend := opts.Backend
	if backend == nil {
		disableKeychain = true
	}
	return &SecretStore{
		dataDir:         strings.TrimSpace(opts.DataDir),
		backend:         backend,
		disableKeychain: disableKeychain,
		disableEnv:      opts.DisableEnv,
		envLookup:       lookup,
	}
}

// FallbackFilePath returns the path to the 0600 fallback credentials file.
func (s *SecretStore) FallbackFilePath() string {
	if s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, SecretFallbackFileName)
}

// Get returns a fresh copy of the stored credentials for providerID, resolving
// in order: OS Keychain -> 0600 fallback file -> optional environment variables.
// Returns (nil, nil) if no credentials are configured.
func (s *SecretStore) Get(providerID protocol.SandboxProviderID) (map[string]string, error) {
	creds, _, err := s.resolve(providerID)
	if err != nil {
		return nil, err
	}
	return creds, nil
}

// Set stores credentials for providerID in the OS keychain, falling back to an
// atomic 0600 JSON file inside dataDir if the OS keychain returns errors.ErrUnsupported
// (or when keychain storage is disabled).
func (s *SecretStore) Set(providerID protocol.SandboxProviderID, creds map[string]string) error {
	if strings.TrimSpace(string(providerID)) == "" {
		return errors.New("provider ID is required")
	}
	cleaned := sanitizeCreds(creds)
	if len(cleaned) == 0 {
		return s.Delete(providerID)
	}

	raw, err := json.Marshal(cleaned)
	if err != nil {
		return fmt.Errorf("marshal sandbox credentials: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.disableKeychain && s.backend != nil {
		err := s.backend.Set(secretKey(providerID), raw)
		if err == nil {
			// Clear stale fallback entry if one existed so keychain is authoritative.
			_ = s.deleteFromFileLocked(providerID)
			return nil
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			return fmt.Errorf("store sandbox credentials in keychain: %w", err)
		}
	}

	return s.writeToFileLocked(providerID, cleaned)
}

// Delete removes stored credentials for providerID from both OS keychain and
// fallback file (environment variables remain external to Nova).
func (s *SecretStore) Delete(providerID protocol.SandboxProviderID) error {
	if strings.TrimSpace(string(providerID)) == "" {
		return errors.New("provider ID is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var firstErr error
	if !s.disableKeychain && s.backend != nil {
		err := s.backend.Delete(secretKey(providerID))
		if err != nil && !isNotFoundOrUnsupported(err) {
			firstErr = fmt.Errorf("delete sandbox credentials from keychain: %w", err)
		}
	}
	if err := s.deleteFromFileLocked(providerID); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Status returns non-secret credential status (configured, source, masked hint,
// base URL) for providerID. It NEVER returns raw API keys.
func (s *SecretStore) Status(providerID protocol.SandboxProviderID) protocol.SandboxCredentialStatus {
	creds, source, err := s.resolve(providerID)
	if err != nil {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
			Error:      err.Error(),
		}
	}
	if len(creds) == 0 {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Source:     "none",
		}
	}
	apiKey := strings.TrimSpace(creds[CredAPIKey])
	accessToken := strings.TrimSpace(creds[CredAccessToken])
	refreshToken := strings.TrimSpace(creds[CredRefreshToken])
	identityAssertion := strings.TrimSpace(creds[CredIdentityAssertion])
	baseURL := strings.TrimSpace(creds[CredBaseURL])
	revoked := strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true")
	login := strings.TrimSpace(creds[CredOAuthLogin])
	email := strings.TrimSpace(creds[CredOAuthEmail])

	if providerID == protocol.SandboxProviderBoat {
		hasOAuth := !revoked && (accessToken != "" || refreshToken != "" || identityAssertion != "")
		hint := ""
		authMethod := ""
		errMsg := ""
		outSource := "none"
		if hasOAuth {
			switch {
			case email != "" && login != "":
				hint = fmt.Sprintf("%s (%s)", login, email)
			case email != "":
				hint = email
			case login != "":
				hint = login
			default:
				hint = "Boat OAuth"
			}
			authMethod = "oauth"
			outSource = "oauth"
		} else if revoked {
			authMethod = "oauth"
			outSource = "oauth"
			errMsg = "Boat OAuth connection was revoked. Sign in again in Settings."
		}
		return protocol.SandboxCredentialStatus{
			Configured:   hasOAuth,
			Source:       outSource,
			AuthMethod:   authMethod,
			AccountLogin: login,
			AccountEmail: email,
			Revoked:      revoked,
			MaskedHint:   hint,
			BaseURL:      baseURL,
			Org:          strings.TrimSpace(creds[CredOrg]),
			Error:        errMsg,
		}
	}

	authMethod := strings.TrimSpace(creds[CredAuthMethod])
	if authMethod == "" {
		if accessToken != "" || refreshToken != "" {
			authMethod = "oauth"
		} else if apiKey != "" {
			authMethod = "api_key"
		}
	}

	hasOAuth := !revoked && (accessToken != "" || refreshToken != "")
	configured := apiKey != "" || hasOAuth || (providerID == protocol.SandboxProviderDocker && strings.TrimSpace(creds[CredSocketPath]) != "")

	hint := ""
	switch {
	case authMethod == "oauth" && hasOAuth:
		switch {
		case email != "" && login != "":
			hint = fmt.Sprintf("%s (%s)", login, email)
		case email != "":
			hint = email
		case login != "":
			hint = login
		default:
			hint = "OAuth"
		}
		source = "oauth"
	case apiKey != "":
		hint = MaskSecret(apiKey)
		authMethod = "api_key"
		revoked = false
	case strings.TrimSpace(creds[CredSocketPath]) != "":
		hint = strings.TrimSpace(creds[CredSocketPath])
	}

	errMsg := ""
	if revoked && apiKey == "" {
		errMsg = "OAuth connection was revoked. Sign in again in Settings."
	}

	return protocol.SandboxCredentialStatus{
		Configured:   configured,
		Source:       source,
		AuthMethod:   authMethod,
		AccountLogin: login,
		AccountEmail: email,
		Revoked:      revoked && apiKey == "",
		MaskedHint:   hint,
		BaseURL:      baseURL,
		Error:        errMsg,
	}
}

// CredsFromSetParams builds a normalized credential map from SandboxSetCredentialsParams.
func CredsFromSetParams(params protocol.SandboxSetCredentialsParams) map[string]string {
	return buildCredsMap(params.APIKey, params.BaseURL, params.Extra)
}

// CredsFromTestParams builds a normalized credential map from SandboxTestCredentialsParams.
func CredsFromTestParams(params protocol.SandboxTestCredentialsParams) map[string]string {
	return buildCredsMap(params.APIKey, params.BaseURL, params.Extra)
}

func buildCredsMap(apiKey, baseURL string, extra map[string]string) map[string]string {
	out := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if v := strings.TrimSpace(apiKey); v != "" {
		out[CredAPIKey] = v
	}
	if v := strings.TrimSpace(baseURL); v != "" {
		out[CredBaseURL] = v
	}
	return out
}

// MaskSecret redacts a secret string into a non-sensitive hint suitable for UI/logs.
// It never returns the full secret.
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	// Preserve recognizable provider prefix (e.g. "boat_") when short.
	if idx := strings.IndexByte(s, '_'); idx > 0 && idx <= 8 && len(s) > idx+6 {
		return s[:idx+1] + "..." + s[len(s)-4:]
	}
	return s[:3] + "..." + s[len(s)-4:]
}

func (s *SecretStore) resolve(providerID protocol.SandboxProviderID) (map[string]string, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keychainUnsupported := s.disableKeychain || s.backend == nil
	if !keychainUnsupported {
		raw, err := s.backend.Get(secretKey(providerID))
		if err == nil && len(raw) > 0 {
			var parsed map[string]string
			if uerr := json.Unmarshal(raw, &parsed); uerr != nil {
				return nil, "none", fmt.Errorf("decode keychain credentials: %w", uerr)
			}
			cleaned := sanitizeCreds(parsed)
			if len(cleaned) > 0 {
				return cleaned, "keychain", nil
			}
		} else if err != nil && !isNotFoundOrUnsupported(err) {
			return nil, "none", fmt.Errorf("read keychain credentials: %w", err)
		}
	}

	// Fallback file (used on ErrUnsupported or when file already holds credentials).
	fileMap, err := s.readFileLocked()
	if err != nil {
		return nil, "none", err
	}
	if creds := sanitizeCreds(fileMap[string(providerID)]); len(creds) > 0 {
		return creds, "file", nil
	}

	// Optional environment variable fallback.
	if !s.disableEnv {
		if envCreds := s.readEnvLocked(providerID); len(envCreds) > 0 {
			return envCreds, "env", nil
		}
	}

	return nil, "none", nil
}

func (s *SecretStore) readEnvLocked(providerID protocol.SandboxProviderID) map[string]string {
	mapping, ok := defaultProviderEnvMappings[providerID]
	if !ok {
		return nil
	}
	out := map[string]string{}
	if mapping.APIKeyEnv != "" {
		if v := strings.TrimSpace(s.envLookup(mapping.APIKeyEnv)); v != "" {
			out[CredAPIKey] = v
		}
	}
	if mapping.BaseURLEnv != "" {
		if v := strings.TrimSpace(s.envLookup(mapping.BaseURLEnv)); v != "" {
			out[CredBaseURL] = v
		}
	}
	for k, envName := range mapping.ExtraEnvs {
		if v := strings.TrimSpace(s.envLookup(envName)); v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *SecretStore) readFileLocked() (map[string]map[string]string, error) {
	path := s.FallbackFilePath()
	if path == "" {
		return map[string]map[string]string{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]map[string]string{}, nil
		}
		return nil, fmt.Errorf("read sandbox secrets file: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]map[string]string{}, nil
	}
	var data map[string]map[string]string
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("decode sandbox secrets file: %w", err)
	}
	if data == nil {
		data = map[string]map[string]string{}
	}
	return data, nil
}

func (s *SecretStore) writeToFileLocked(providerID protocol.SandboxProviderID, creds map[string]string) error {
	path := s.FallbackFilePath()
	if path == "" {
		return fmt.Errorf("cannot store sandbox credentials: keychain unsupported and dataDir is empty")
	}
	data, err := s.readFileLocked()
	if err != nil {
		return err
	}
	data[string(providerID)] = creds
	return s.persistFileLocked(path, data)
}

func (s *SecretStore) deleteFromFileLocked(providerID protocol.SandboxProviderID) error {
	path := s.FallbackFilePath()
	if path == "" {
		return nil
	}
	data, err := s.readFileLocked()
	if err != nil {
		return err
	}
	if _, exists := data[string(providerID)]; !exists {
		return nil
	}
	delete(data, string(providerID))
	if len(data) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove empty sandbox secrets file: %w", err)
		}
		return nil
	}
	return s.persistFileLocked(path, data)
}

func (s *SecretStore) persistFileLocked(path string, data map[string]map[string]string) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal sandbox secrets file: %w", err)
	}
	raw = append(raw, '\n')
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return fmt.Errorf("write sandbox secrets file: %w", err)
	}
	return nil
}

func secretKey(providerID protocol.SandboxProviderID) string {
	return "provider:" + strings.TrimSpace(string(providerID))
}

func sanitizeCreds(creds map[string]string) map[string]string {
	if len(creds) == 0 {
		return nil
	}
	out := make(map[string]string, len(creds))
	for k, v := range creds {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isNotFoundOrUnsupported(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, errors.ErrUnsupported) ||
		errors.Is(err, os.ErrNotExist)
}
