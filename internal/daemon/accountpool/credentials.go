package accountpool

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	claudeKeychainService = "Claude Code-credentials"
	chatGPTAuthClaim      = "https://api.openai.com/auth"
	chatGPTProfileClaim   = "https://api.openai.com/profile"
)

// ImportedClaudeCredentials is a Claude Code login read from this machine.
type ImportedClaudeCredentials struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAt        *int64
	SubscriptionType string
	RateLimitTier    string
	Email            string
	AccountUUID      string
}

// ImportedCodexCredentials is a Codex CLI login read from this machine.
type ImportedCodexCredentials struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string
	Email        string
	ExpiresAt    *int64
}

var hexOnly = regexp.MustCompile(`^(?:[0-9a-fA-F]{2})+$`)

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func claudeConfigDir() string {
	if d := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

func claudeIdentityPath() string {
	if d := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	return filepath.Join(homeDir(), ".claude.json")
}

func codexHome() string {
	if d := strings.TrimSpace(os.Getenv("CODEX_HOME")); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".codex")
}

type claudeCredentialsFile struct {
	ClaudeAiOauth *struct {
		AccessToken      string   `json:"accessToken"`
		RefreshToken     string   `json:"refreshToken"`
		ExpiresAt        *float64 `json:"expiresAt"`
		SubscriptionType *string  `json:"subscriptionType"`
		RateLimitTier    *string  `json:"rateLimitTier"`
	} `json:"claudeAiOauth"`
}

func parseClaudeCredentials(raw string) (ImportedClaudeCredentials, bool) {
	trimmed := strings.TrimSpace(raw)
	candidates := []string{trimmed}
	if hexOnly.MatchString(trimmed) {
		if b, err := hex.DecodeString(trimmed); err == nil {
			candidates = append(candidates, string(b))
		}
	}
	for _, c := range candidates {
		var f claudeCredentialsFile
		if json.Unmarshal([]byte(c), &f) != nil || f.ClaudeAiOauth == nil ||
			f.ClaudeAiOauth.AccessToken == "" || f.ClaudeAiOauth.RefreshToken == "" {
			continue
		}
		o := f.ClaudeAiOauth
		out := ImportedClaudeCredentials{AccessToken: o.AccessToken, RefreshToken: o.RefreshToken}
		if o.ExpiresAt != nil {
			out.ExpiresAt = i64(int64(math.Round(*o.ExpiresAt)))
		}
		if o.SubscriptionType != nil {
			out.SubscriptionType = *o.SubscriptionType
		}
		if o.RateLimitTier != nil {
			out.RateLimitTier = *o.RateLimitTier
		}
		return out, true
	}
	return ImportedClaudeCredentials{}, false
}

func readClaudeKeychain(ctx context.Context) string {
	if runtime.GOOS != "darwin" || os.Getenv("NOVA_DISABLE_KEYCHAIN") == "1" {
		return ""
	}
	argSets := [][]string{{"find-generic-password", "-s", claudeKeychainService, "-w"}}
	if u, err := user.Current(); err == nil && u.Username != "" {
		argSets = append([][]string{{"find-generic-password", "-s", claudeKeychainService, "-a", u.Username, "-w"}}, argSets...)
	}
	for _, args := range argSets {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(cctx, "security", args...).Output()
		cancel()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

func readClaudeIdentity() (email, accountUUID string) {
	raw, err := os.ReadFile(claudeIdentityPath())
	if err != nil {
		return "", ""
	}
	var f struct {
		OAuthAccount *struct {
			EmailAddress *string `json:"emailAddress"`
			AccountUUID  *string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(raw, &f) != nil || f.OAuthAccount == nil {
		return "", ""
	}
	if f.OAuthAccount.EmailAddress != nil {
		email = *f.OAuthAccount.EmailAddress
	}
	if f.OAuthAccount.AccountUUID != nil && uuidRE.MatchString(*f.OAuthAccount.AccountUUID) {
		accountUUID = *f.OAuthAccount.AccountUUID
	}
	return email, accountUUID
}

// ImportClaudeCredentials reads the local Claude Code login: the macOS
// Keychain first, then .credentials.json in the Claude config dir.
func ImportClaudeCredentials(ctx context.Context) (ImportedClaudeCredentials, error) {
	creds, ok := parseClaudeCredentials(readClaudeKeychain(ctx))
	if !ok {
		if raw, err := os.ReadFile(filepath.Join(claudeConfigDir(), ".credentials.json")); err == nil {
			creds, ok = parseClaudeCredentials(string(raw))
		}
	}
	if !ok {
		return ImportedClaudeCredentials{}, errors.New("Claude Code OAuth credentials were not found. Run `claude /login` on this machine, then retry.")
	}
	creds.Email, creds.AccountUUID = readClaudeIdentity()
	return creds, nil
}

// jwtClaims decodes a JWT payload without verifying it; the token came from
// the local auth file or the issuer's token endpoint.
func jwtClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func nestedClaim(claims map[string]any, claim, field string) string {
	nested, _ := claims[claim].(map[string]any)
	s, _ := nested[field].(string)
	return s
}

// codexAccessTokenExpiresAt returns the JWT exp claim in milliseconds.
func codexAccessTokenExpiresAt(token string) *int64 {
	if exp, ok := jwtClaims(token)["exp"].(float64); ok {
		return i64(int64(math.Round(exp * 1000)))
	}
	return nil
}

var errNoChatGPTAccount = errors.New("Codex auth tokens do not include a ChatGPT account id.")

func parseCodexCredentials(raw []byte) (ImportedCodexCredentials, error) {
	var f struct {
		Tokens *struct {
			AccessToken  string  `json:"access_token"`
			RefreshToken string  `json:"refresh_token"`
			AccountID    *string `json:"account_id"`
			IDToken      *string `json:"id_token"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return ImportedCodexCredentials{}, err
	}
	if f.Tokens == nil || f.Tokens.AccessToken == "" || f.Tokens.RefreshToken == "" {
		return ImportedCodexCredentials{}, errors.New("codex auth.json has no OAuth tokens")
	}
	out := ImportedCodexCredentials{AccessToken: f.Tokens.AccessToken, RefreshToken: f.Tokens.RefreshToken}
	if f.Tokens.IDToken != nil {
		out.IDToken = *f.Tokens.IDToken
	}
	access, id := jwtClaims(out.AccessToken), jwtClaims(out.IDToken)
	if f.Tokens.AccountID != nil && *f.Tokens.AccountID != "" {
		out.AccountID = *f.Tokens.AccountID
	} else if v := nestedClaim(access, chatGPTAuthClaim, "chatgpt_account_id"); v != "" {
		out.AccountID = v
	} else {
		out.AccountID = nestedClaim(id, chatGPTAuthClaim, "chatgpt_account_id")
	}
	if out.AccountID == "" {
		return ImportedCodexCredentials{}, errNoChatGPTAccount
	}
	email, _ := id["email"].(string)
	if email == "" {
		email = nestedClaim(id, chatGPTProfileClaim, "email")
	}
	if email == "" {
		email, _ = access["email"].(string)
	}
	if email == "" {
		email = nestedClaim(access, chatGPTProfileClaim, "email")
	}
	out.Email = email
	out.ExpiresAt = codexAccessTokenExpiresAt(out.AccessToken)
	return out, nil
}

// ImportCodexCredentials reads $CODEX_HOME/auth.json (default ~/.codex).
func ImportCodexCredentials(context.Context) (ImportedCodexCredentials, error) {
	raw, err := os.ReadFile(filepath.Join(codexHome(), "auth.json"))
	if err == nil {
		creds, perr := parseCodexCredentials(raw)
		if perr == nil || errors.Is(perr, errNoChatGPTAccount) {
			return creds, perr
		}
	}
	return ImportedCodexCredentials{}, errors.New("Codex OAuth credentials were not found or usable. Run `codex login` on this machine, then retry.")
}
