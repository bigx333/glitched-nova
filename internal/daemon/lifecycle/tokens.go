package lifecycle

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"capy/internal/protocol"
)

// TokenByteLen is the raw CSPRNG byte length of each IPC bearer token (32 bytes = 64 hex chars).
const TokenByteLen = 32

// TokenPair holds the rotated full-authority and restricted agent-authority tokens.
type TokenPair struct {
	Full  string
	Agent string
}

// DaemonInfo is the persisted daemon.json discovery record written atomically on startup.
// It embeds protocol.DaemonInfo while also recording the explicit numeric Port.
type DaemonInfo struct {
	protocol.DaemonInfo
	Port int `json:"port"`
}

// GenerateToken mints a fresh 32-byte cryptographically random hex token.
func GenerateToken() (string, error) {
	raw := make([]byte, TokenByteLen)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// WriteFileAtomic writes data to a unique O_CREATE|O_EXCL temporary file in the
// same directory, fsyncs it, ensures perm, and atomically renames it over path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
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

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return nil
}

// WriteToken atomically writes a single IPC token file with 0600 permissions.
func WriteToken(path, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("cannot write empty token")
	}
	return WriteFileAtomic(path, []byte(token+"\n"), 0o600)
}

// RotateTokens generates fresh 32-byte CSPRNG hex tokens and atomically writes
// both ipc-token (full authority) and ipc-token-agent (restricted agent/MCP authority)
// with 0600 permissions inside dataDir.
func RotateTokens(dataDir string) (TokenPair, error) {
	fullTok, err := GenerateToken()
	if err != nil {
		return TokenPair{}, fmt.Errorf("generate full token: %w", err)
	}
	agentTok, err := GenerateToken()
	if err != nil {
		return TokenPair{}, fmt.Errorf("generate agent token: %w", err)
	}

	if err := WriteToken(filepath.Join(dataDir, TokenFileName), fullTok); err != nil {
		return TokenPair{}, fmt.Errorf("write %s: %w", TokenFileName, err)
	}
	if err := WriteToken(filepath.Join(dataDir, AgentTokenFileName), agentTok); err != nil {
		return TokenPair{}, fmt.Errorf("write %s: %w", AgentTokenFileName, err)
	}

	return TokenPair{
		Full:  fullTok,
		Agent: agentTok,
	}, nil
}

// ReadToken reads and trims a token file from disk.
func ReadToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}
	return tok, nil
}

// ReadTokens reads both ipc-token and ipc-token-agent from dataDir.
func ReadTokens(dataDir string) (TokenPair, error) {
	fullTok, err := ReadToken(filepath.Join(dataDir, TokenFileName))
	if err != nil {
		return TokenPair{}, err
	}
	agentTok, err := ReadToken(filepath.Join(dataDir, AgentTokenFileName))
	if err != nil {
		return TokenPair{}, err
	}
	return TokenPair{
		Full:  fullTok,
		Agent: agentTok,
	}, nil
}

// ValidateBearer validates an HTTP Authorization header value ("Bearer <token>")
// or a raw token string against expected using constant-time comparison.
func ValidateBearer(headerOrToken, expected string) bool {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return false
	}
	candidate := extractBearerToken(headerOrToken)
	if candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

// ValidateTokenScope checks an Authorization header or raw token against a TokenPair
// and returns the matching protocol.Scope using constant-time comparison.
func ValidateTokenScope(headerOrToken string, pair TokenPair) (protocol.Scope, bool) {
	if ValidateBearer(headerOrToken, pair.Full) {
		return protocol.ScopeFull, true
	}
	if ValidateBearer(headerOrToken, pair.Agent) {
		return protocol.ScopeAgent, true
	}
	return "", false
}

func extractBearerToken(headerOrToken string) string {
	s := strings.TrimSpace(headerOrToken)
	if s == "" {
		return ""
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "Bearer ") {
		return strings.TrimSpace(s[7:])
	}
	// Reject other auth schemes (e.g. "Basic xyz") that contain whitespace.
	if strings.ContainsAny(s, " \t") {
		return ""
	}
	return s
}

// WriteDaemonInfo atomically writes {dataDir}/daemon.json with 0600 permissions.
func WriteDaemonInfo(dataDir string, info DaemonInfo) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("empty dataDir")
	}
	info = normalizeDaemonInfo(dataDir, info)
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal daemon info: %w", err)
	}
	raw = append(raw, '\n')
	return WriteFileAtomic(filepath.Join(dataDir, InfoFileName), raw, 0o600)
}

// ReadDaemonInfo reads and parses {dataDir}/daemon.json.
func ReadDaemonInfo(dataDir string) (DaemonInfo, error) {
	if strings.TrimSpace(dataDir) == "" {
		return DaemonInfo{}, errors.New("empty dataDir")
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, InfoFileName))
	if err != nil {
		return DaemonInfo{}, err
	}
	var info DaemonInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return DaemonInfo{}, fmt.Errorf("decode daemon info: %w", err)
	}
	return normalizeDaemonInfo(dataDir, info), nil
}

// RemoveDaemonInfo removes {dataDir}/daemon.json if present.
func RemoveDaemonInfo(dataDir string) error {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	err := os.Remove(filepath.Join(dataDir, InfoFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func normalizeDaemonInfo(dataDir string, info DaemonInfo) DaemonInfo {
	if info.DataDir == "" {
		info.DataDir = dataDir
	}
	if info.ProtocolVersion == 0 {
		info.ProtocolVersion = protocol.ProtocolVersion
	}
	if info.StartedAt.IsZero() {
		info.StartedAt = time.Now().UTC()
	}
	if info.Port == 0 && info.HTTPURL != "" {
		if u, err := url.Parse(info.HTTPURL); err == nil {
			if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
				info.Port = p
			}
		}
	}
	if info.Port > 0 {
		if info.HTTPURL == "" {
			info.HTTPURL = fmt.Sprintf("http://127.0.0.1:%d", info.Port)
		}
		if info.WSURL == "" {
			info.WSURL = fmt.Sprintf("ws://127.0.0.1:%d/ws", info.Port)
		}
	}
	return info
}
