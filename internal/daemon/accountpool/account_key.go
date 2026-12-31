package accountpool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"glitched-nova/internal/protocol"
)

// The pool names the account that answered a request, and the conversation it
// belongs to, in these response headers. A daemon that borrows another's pool
// learns from them whose usage its sessions report.
const (
	accountKeyHeader     = "X-Nova-Account-Pool-Account"
	accountSessionHeader = "X-Nova-Account-Pool-Session"

	organizationHeader = "Anthropic-Organization-Id"
)

// maxServedSessions bounds Hub.served.
const maxServedSessions = 4096

// accountKey hashes what identifies one provider account, so daemons can tell
// that they use the same one without sending its ID or email. It is empty,
// meaning unknown, when any part is missing.
func accountKey(provider protocol.PoolProvider, parts ...string) string {
	all := []string{"nova-account", string(provider)}
	for _, part := range parts {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			return ""
		}
		all = append(all, part)
	}
	sum := sha256.Sum256([]byte(strings.Join(all, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// Members of a ChatGPT workspace share its account ID but not their limits.
func codexAccountKey(accountID, email string) string {
	return accountKey(protocol.PoolProviderCodex, accountID, email)
}

// One Claude user has separate limits in each organization.
func claudeAccountKey(accountUUID, organizationUUID string) string {
	return accountKey(protocol.PoolProviderClaude, accountUUID, organizationUUID)
}

// knownAccountKey is a's key as its CLI's own login would have it, or empty if
// what identifies it isn't known yet. organization is Claude's.
func knownAccountKey(a protocol.PoolAccount, organization string) string {
	switch {
	case a.Kind != protocol.PoolAccountKindOAuth:
		return accountKey(a.Provider, "pool", a.ID)
	case a.Provider == protocol.PoolProviderCodex:
		return codexAccountKey(a.CodexAccountID, a.Email)
	}
	return claudeAccountKey(a.AccountUUID, organization)
}

// pooledAccountKey identifies the pooled account that answered with h. An
// account without a known provider identity is known by its ID in the pool.
func pooledAccountKey(a protocol.PoolAccount, h http.Header) string {
	if key := knownAccountKey(a, h.Get(organizationHeader)); key != "" {
		return key
	}
	return accountKey(a.Provider, "pool", a.ID)
}

// CodexLoginKey identifies the ChatGPT account in the CLI's auth.json.
func CodexLoginKey(authJSON []byte) string {
	var auth struct {
		Tokens struct {
			IDToken   string `json:"id_token"`
			AccountID string `json:"account_id"`
		} `json:"tokens"`
	}
	if json.Unmarshal(authJSON, &auth) != nil {
		return ""
	}
	claims := unverifiedJWTClaims(auth.Tokens.IDToken)
	accountID := orStr(auth.Tokens.AccountID, codexClaimsAccountID(claims))
	return codexAccountKey(accountID, codexClaimsEmail(claims))
}

// ClaudeLoginKey identifies the claude.ai account in the CLI's .claude.json.
func ClaudeLoginKey(claudeJSON []byte) string {
	var cfg struct {
		OAuthAccount struct {
			AccountUUID      string `json:"accountUuid"`
			OrganizationUUID string `json:"organizationUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(claudeJSON, &cfg) != nil {
		return ""
	}
	return claudeAccountKey(cfg.OAuthAccount.AccountUUID, cfg.OAuthAccount.OrganizationUUID)
}

func codexClaimsAccountID(claims map[string]any) string {
	if id := nestedClaim(claims, chatGPTAuthClaim, "chatgpt_account_id"); id != "" {
		return id
	}
	id, _ := claims["chatgpt_account_id"].(string)
	return id
}

func codexClaimsEmail(claims map[string]any) string {
	if email, _ := claims["email"].(string); email != "" {
		return email
	}
	return nestedClaim(claims, chatGPTProfileClaim, "email")
}

// nameAccount tells the client and this hub that a, which answered with
// header, is the account behind the session's usage.
func (h *Hub) nameAccount(header http.Header, a protocol.PoolAccount, affinityID string, status int) {
	if a.Provider == protocol.PoolProviderClaude && a.Kind == protocol.PoolAccountKindOAuth {
		h.noteOrganization(a.ID, header.Get(organizationHeader))
	}
	header.Set(accountKeyHeader, pooledAccountKey(a, header))
	header.Set(accountSessionHeader, affinityID)
	h.noteServed(a.Provider, header, status, false)
}

// noteServed remembers the account named in the pool's response headers for
// the conversation they name. A refusal can identify whose usage it reports,
// but only an answer that lets the run continue counts as a pool switch.
func (h *Hub) noteServed(provider protocol.PoolProvider, header http.Header, status int, shared bool) {
	session := header.Get(accountSessionHeader)
	id, ok := strings.CutPrefix(session, "session:")
	if !ok || id == "" {
		return
	}
	h.mu.Lock()
	if len(h.served) >= maxServedSessions {
		clear(h.served)
	}
	h.served[string(provider)+"|"+session] = header.Get(accountKeyHeader)
	h.mu.Unlock()

	if status/100 == 2 && h.onServed != nil {
		h.onServed(string(provider), id, shared)
	}
}

// ServedAccountKey identifies the account that last answered the provider
// session through the pool, or is empty when that is unknown.
func (s *Service) ServedAccountKey(providerID, sessionID string) string {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.hub.served[providerID+"|session:"+sessionID]
}
