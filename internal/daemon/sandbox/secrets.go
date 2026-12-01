package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"

	"github.com/egoist/mygo"
)

const (
	// SecretServiceName is the OS keychain service name used by Glitched Nova sandbox credentials.
	SecretServiceName = "glitched-nova.sandbox"

	// SecretFallbackFileName is the 0600 fallback file inside dataDir used when
	// the OS credential store returns errors.ErrUnsupported (headless Linux / tests).
	SecretFallbackFileName = "sandbox-secrets.json"
)

// SecretBackend abstracts OS keyring storage (mygo.Secrets.Service("glitched-nova.sandbox"))
// so tests can simulate keychain availability or errors.ErrUnsupported cleanly.
type SecretBackend interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

type mygoSecretBackend struct {
	svc mygo.SecretsModule
}

func (b mygoSecretBackend) Get(key string) ([]byte, error) {
	return b.svc.Get(key)
}

func (b mygoSecretBackend) Set(key string, value []byte) error {
	return b.svc.Set(key, value)
}

func (b mygoSecretBackend) Delete(key string) error {
	return b.svc.Delete(key)
}

type providerEnvMapping struct {
	APIKeyEnv  string
	BaseURLEnv string
	ExtraEnvs  map[string]string
}

var defaultProviderEnvMappings = map[protocol.SandboxProviderID]providerEnvMapping{
	protocol.SandboxProviderBoat: {
		APIKeyEnv:  "BOAT_API_KEY",
		BaseURLEnv: "BOAT_API_URL",
		ExtraEnvs:  map[string]string{CredOrg: "BOAT_ORG"},
	},
	protocol.SandboxProviderDocker: {
		ExtraEnvs: map[string]string{CredSocketPath: "DOCKER_HOST"},
	},
	protocol.SandboxProviderDaytona: {
		APIKeyEnv:  "DAYTONA_API_KEY",
		BaseURLEnv: "DAYTONA_API_URL",
	},
	protocol.SandboxProviderSprites: {
		APIKeyEnv:  "SPRITES_TOKEN",
		BaseURLEnv: "SPRITES_API_URL",
	},
	protocol.SandboxProviderE2B: {
		APIKeyEnv:  "E2B_API_KEY",
		BaseURLEnv: "E2B_API_URL",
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
// It uses mygo.Secrets.Service("glitched-nova.sandbox") by default and automatically falls back
// to an atomic 0600 JSON file ({dataDir}/sandbox-secrets.json) when the OS keyring
// reports errors.ErrUnsupported, plus optional environment variable fallback.
type SecretStore struct {
	mu              sync.RWMutex
	dataDir         string
	backend         SecretBackend
	disableKeychain bool
	disableEnv      bool
	envLookup       func(string) string
}

// NewSecretStore creates a SecretStore backed by mygo.Secrets.Service("glitched-nova.sandbox")
// with automatic 0600 file fallback inside dataDir and env-var fallback.
// Under `go test` or NOVA_DISABLE_KEYCHAIN=1, OS keychain access is bypassed
// automatically so test binaries never trigger interactive OS keychain prompts.
func NewSecretStore(dataDir string) *SecretStore {
	return NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir: dataDir,
	})
}

func sandboxEnvTruthy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// NewSecretStoreWithOptions creates a SecretStore with explicit options.
func NewSecretStoreWithOptions(opts SecretStoreOptions) *SecretStore {
	lookup := opts.EnvLookup
	if lookup == nil {
		lookup = os.Getenv
	}
	disableKeychain := opts.DisableKeychain
	backend := opts.Backend
	if backend == nil {
		if testing.Testing() || sandboxEnvTruthy(lookup("NOVA_DISABLE_KEYCHAIN")) {
			disableKeychain = true
		} else if !disableKeychain {
			backend = mygoSecretBackend{svc: mygo.Secrets.Service(SecretServiceName)}
		}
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
	baseURL := strings.TrimSpace(creds[CredBaseURL])
	configured := apiKey != "" || (providerID == protocol.SandboxProviderDocker && strings.TrimSpace(creds[CredSocketPath]) != "")
	hint := ""
	if apiKey != "" {
		hint = MaskSecret(apiKey)
	} else if sock := strings.TrimSpace(creds[CredSocketPath]); sock != "" {
		hint = sock
	}
	return protocol.SandboxCredentialStatus{
		Configured: configured,
		Source:     source,
		MaskedHint: hint,
		BaseURL:    baseURL,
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
	// Preserve recognizable provider prefix (e.g. "boat_", "e2b_") when short.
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
	if err := lifecycle.WriteFileAtomic(path, raw, 0o600); err != nil {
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
	return errors.Is(err, mygo.ErrSecretNotFound) ||
		errors.Is(err, errors.ErrUnsupported) ||
		errors.Is(err, os.ErrNotExist)
}
