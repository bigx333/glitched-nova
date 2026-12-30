package lifecycle

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

// TokenByteLen is the raw CSPRNG byte length of each IPC bearer token (32 bytes = 64 hex chars).
const TokenByteLen = 32

// DefaultPairingCodeTTL is the default validity window for generated pairing codes.
const DefaultPairingCodeTTL = 10 * time.Minute

// pairingAlphabet omits visually ambiguous characters (0, O, 1, I).
const pairingAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// PairingCode holds a human-friendly short-lived CSPRNG pairing code and its TTL window.
type PairingCode struct {
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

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
	return syncDir(dir)
}

// syncDir makes a rename in dir survive a power loss. Windows can't do that,
// and neither can some file systems, which answer EINVAL. There, a power loss
// right after a write can bring back the file from before.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open directory %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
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

	pair := TokenPair{Full: fullTok, Agent: agentTok}
	if err := WriteTokens(dataDir, pair); err != nil {
		return TokenPair{}, err
	}
	return pair, nil
}

// WriteTokens stores both tokens in dataDir with 0600 permissions. Only the
// daemon that holds the folder's lock may do so.
func WriteTokens(dataDir string, pair TokenPair) error {
	if err := WriteToken(filepath.Join(dataDir, TokenFileName), pair.Full); err != nil {
		return fmt.Errorf("write %s: %w", TokenFileName, err)
	}
	if err := WriteToken(filepath.Join(dataDir, AgentTokenFileName), pair.Agent); err != nil {
		return fmt.Errorf("write %s: %w", AgentTokenFileName, err)
	}
	return nil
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

// AgentThreadHeader carries an AgentThreadProof next to the agents' token.
const AgentThreadHeader = "X-Nova-Agent-Thread"

// AgentThreadProof names the thread that a helper process works for. All
// agents share one token; the full token, which agents are not given, keys the
// signature. An agent that may run any command can read that token too, so
// this stops only agents confined to their tools.
func AgentThreadProof(threadID, fullToken string) string {
	threadID = strings.TrimSpace(threadID)
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(fullToken)))
	mac.Write([]byte("nova agent thread:" + threadID))
	return threadID + ":" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyAgentThreadProof returns the thread that proof names, or "" if the
// proof was not made with fullToken.
func VerifyAgentThreadProof(proof, fullToken string) string {
	proof = strings.TrimSpace(proof)
	i := strings.LastIndexByte(proof, ':')
	if i <= 0 || strings.TrimSpace(fullToken) == "" {
		return ""
	}
	threadID := proof[:i]
	if !hmac.Equal([]byte(proof), []byte(AgentThreadProof(threadID, fullToken))) {
		return ""
	}
	return threadID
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

// WriteRemoteToken atomically writes a remote daemon bearer token to path with 0600 permissions.
func WriteRemoteToken(path, token string) error {
	return WriteToken(path, token)
}

// ReadRemoteToken resolves a remote daemon bearer token from filePath when provided,
// or falls back to the NOVA_REMOTE_TOKEN environment variable when filePath is empty.
func ReadRemoteToken(filePath string) (string, error) {
	return ReadRemoteTokenWithEnv(filePath, EnvRemoteToken)
}

// ReadRemoteTokenWithEnv resolves a remote daemon bearer token from filePath when
// non-empty, or otherwise from the named environment variable (defaulting to NOVA_REMOTE_TOKEN).
func ReadRemoteTokenWithEnv(filePath, envVar string) (string, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath != "" {
		return ReadToken(filePath)
	}
	envVar = strings.TrimSpace(envVar)
	if envVar == "" {
		envVar = EnvRemoteToken
	}
	tok := strings.TrimSpace(os.Getenv(envVar))
	if tok == "" {
		return "", fmt.Errorf("remote token not configured (set --remote-token-file or %s): %w", envVar, os.ErrNotExist)
	}
	return tok, nil
}

// ValidateRemoteToken checks an Authorization header ("Bearer <tok>") or raw token
// against expected in constant time.
func ValidateRemoteToken(headerOrToken, expected string) bool {
	return ValidateBearer(headerOrToken, expected)
}

// HashToken returns the lowercase SHA-256 hex digest of a trimmed token string.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// GeneratePairingCode creates a human-friendly CSPRNG pairing code formatted as
// "NOVA-XXXX-XXXX" (using an unambiguous 32-character alphabet) with the given TTL.
// If ttl <= 0, DefaultPairingCodeTTL (10 minutes) is used.
func GeneratePairingCode(ttl time.Duration) (PairingCode, error) {
	if ttl <= 0 {
		ttl = DefaultPairingCodeTTL
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return PairingCode{}, fmt.Errorf("generate pairing code entropy: %w", err)
	}
	chars := make([]byte, 8)
	// len(pairingAlphabet) == 32, so masking with 0x1f is uniform with zero modulo bias.
	for i, b := range raw {
		chars[i] = pairingAlphabet[b&0x1f]
	}
	now := time.Now().UTC()
	return PairingCode{
		Code:      fmt.Sprintf("NOVA-%s-%s", string(chars[:4]), string(chars[4:])),
		CreatedAt: now,
		ExpiresAt: now.Add(ttl),
	}, nil
}

// NormalizePairingCode canonicalizes user-entered pairing codes by trimming whitespace
// and uppercasing characters.
func NormalizePairingCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// IsLoopbackListenAddr reports whether addr (in "host:port" form) binds strictly
// to a loopback address (127.0.0.1, ::1, or localhost).
func IsLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
