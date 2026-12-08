package accountpool

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func fakeJWT(claims map[string]any) string {
	raw, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".sig"
}

func TestImportCodexCredentialsDecodesJWTClaims(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	access := fakeJWT(map[string]any{"exp": 1_800_000_000, chatGPTAuthClaim: map[string]any{"chatgpt_account_id": "acct-1"}})
	id := fakeJWT(map[string]any{chatGPTProfileClaim: map[string]any{"email": "c@example.com"}})
	raw, _ := json.Marshal(map[string]any{"tokens": map[string]any{"access_token": access, "refresh_token": "r", "id_token": id}})
	if err := os.WriteFile(filepath.Join(home, "auth.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ImportCodexCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccountID != "acct-1" || c.Email != "c@example.com" || c.ExpiresAt == nil || *c.ExpiresAt != 1_800_000_000_000 || c.IDToken != id {
		t.Fatalf("creds = %+v", c)
	}

	raw, _ = json.Marshal(map[string]any{"tokens": map[string]any{"access_token": "opaque", "refresh_token": "r"}})
	_ = os.WriteFile(filepath.Join(home, "auth.json"), raw, 0o600)
	if _, err := ImportCodexCredentials(context.Background()); err != errNoChatGPTAccount {
		t.Fatalf("missing account id err = %v", err)
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	if _, err := ImportCodexCredentials(context.Background()); err == nil {
		t.Fatal("missing auth.json must fail")
	}
}

func TestImportClaudeCredentialsFromConfigDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("NOVA_DISABLE_KEYCHAIN", "1")
	if _, err := ImportClaudeCredentials(context.Background()); err == nil {
		t.Fatal("no credentials must fail")
	}
	creds, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "a", "refreshToken": "r", "expiresAt": 1_800_000_000_000, "subscriptionType": "max", "rateLimitTier": "tier",
	}})
	// Keychain values can arrive hex-encoded; the file form accepts both.
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(hex.EncodeToString(creds)), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, _ := json.Marshal(map[string]any{"oauthAccount": map[string]any{"emailAddress": "e@example.com", "accountUuid": origUUID}})
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ImportClaudeCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessToken != "a" || *c.ExpiresAt != 1_800_000_000_000 || c.SubscriptionType != "max" || c.Email != "e@example.com" || c.AccountUUID != origUUID {
		t.Fatalf("creds = %+v", c)
	}
}
