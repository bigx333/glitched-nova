package git

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// GitHubCredentialHelper is an inline git credential helper. It answers `get`
// for https://github.com with x-access-token and $GH_TOKEN from the process
// environment, so the token never touches a git config file or the disk.
const GitHubCredentialHelper = `!f() { test "$1" = get || exit 0; protocol=; host=; while IFS= read -r line && test -n "$line"; do case "$line" in protocol=*) protocol=${line#protocol=} ;; host=*) host=${line#host=} ;; esac; done; if test "$protocol" = https && test "$host" = github.com && test -n "$GH_TOKEN"; then printf "username=x-access-token\npassword=%s\n" "$GH_TOKEN"; fi; }; f`

// SandboxGitHubConfigEnv returns GIT_CONFIG_* env vars that scope
// GitHubCredentialHelper to https://github.com (leaving helpers for other
// hosts intact) and rewrite github.com SSH remotes to HTTPS.
func SandboxGitHubConfigEnv() map[string]string {
	pairs := [][2]string{
		{"credential.https://github.com.helper", ""},
		{"credential.https://github.com.helper", GitHubCredentialHelper},
		{"url.https://github.com/.insteadOf", "git@github.com:"},
		{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
	}
	env := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(pairs))}
	for i, kv := range pairs {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] = kv[0]
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = kv[1]
	}
	return env
}

const (
	sandboxCredsTTL      = 60 * time.Second
	sandboxCredsEmptyTTL = 5 * time.Second
)

// noEnterpriseEnv keeps GitHub Enterprise tokens out of github.com lookups.
var noEnterpriseEnv = map[string]string{"GH_ENTERPRISE_TOKEN": "", "GITHUB_ENTERPRISE_TOKEN": ""}

// SandboxGitCredentials returns the process env a managed sandbox needs for
// GitHub git and gh: GH_TOKEN, SandboxGitHubConfigEnv, and the hub's git
// identity as GIT_AUTHOR_* and GIT_COMMITTER_*. It returns nil when no
// github.com token is available. A nil client uses GH_TOKEN or GITHUB_TOKEN.
func (c *PullsClient) SandboxGitCredentials(ctx context.Context) map[string]string {
	if c == nil {
		return sandboxGitEnv(envGitHubToken(), "", "")
	}
	c.sandboxCredsMu.Lock()
	defer c.sandboxCredsMu.Unlock()
	ttl := sandboxCredsTTL
	if len(c.sandboxCreds) == 0 {
		ttl = sandboxCredsEmptyTTL
	}
	if !c.sandboxCredsAt.IsZero() && time.Since(c.sandboxCredsAt) < ttl {
		return maps.Clone(c.sandboxCreds)
	}
	tok := c.githubToken(ctx)
	var name, email string
	if tok != "" {
		name, email = c.githubIdentity(ctx)
	}
	c.sandboxCreds = sandboxGitEnv(tok, name, email)
	c.sandboxCredsAt = time.Now()
	return maps.Clone(c.sandboxCreds)
}

func sandboxGitEnv(tok, name, email string) map[string]string {
	if tok == "" {
		return nil
	}
	env := SandboxGitHubConfigEnv()
	env["GH_TOKEN"] = tok
	if name != "" {
		env["GIT_AUTHOR_NAME"] = name
		env["GIT_COMMITTER_NAME"] = name
	}
	if email != "" {
		env["GIT_AUTHOR_EMAIL"] = email
		env["GIT_COMMITTER_EMAIL"] = email
	}
	return env
}

func validToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if strings.ContainsAny(tok, " \t\r\n\x00") {
		return ""
	}
	return tok
}

func envGitHubToken() string {
	if tok := validToken(os.Getenv("GH_TOKEN")); tok != "" {
		return tok
	}
	return validToken(os.Getenv("GITHUB_TOKEN"))
}

func (c *PullsClient) githubToken(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if out, err := c.runGHWithEnv(ctx, "", noEnterpriseEnv, "auth", "token", "--hostname", "github.com"); err == nil {
		if tok := validToken(string(out)); tok != "" {
			return tok
		}
	}
	return envGitHubToken()
}

// githubIdentity returns the github.com account name and commit email,
// falling back to the hub's git config user.name and user.email.
func (c *PullsClient) githubIdentity(ctx context.Context) (name, email string) {
	apiCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if out, err := c.runGHWithEnv(apiCtx, "", noEnterpriseEnv, "api", "--hostname", "github.com", "user"); err == nil {
		var u struct {
			Login string  `json:"login"`
			ID    int64   `json:"id"`
			Email *string `json:"email"`
		}
		if json.Unmarshal(out, &u) == nil {
			name = identityValue(u.Login)
			if u.Email != nil {
				email = identityValue(*u.Email)
			}
			if email == "" && u.ID > 0 && name != "" {
				email = fmt.Sprintf("%d+%s@users.noreply.github.com", u.ID, name)
			}
		}
	}
	if c.runner != nil {
		if name == "" {
			name = c.gitConfigValue(ctx, "user.name")
		}
		if email == "" {
			email = c.gitConfigValue(ctx, "user.email")
		}
	}
	return name, email
}

func (c *PullsClient) gitConfigValue(ctx context.Context, key string) string {
	out, _, err := c.runner.Run(ctx, "", PriorityInteractive, nil, "config", "--get", key)
	if err != nil {
		return ""
	}
	return identityValue(string(out))
}

func identityValue(s string) string {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	return s
}

func isPlaceholderHTTPUser(u string) bool {
	switch strings.ToLower(u) {
	case "", "git", "x-access-token", "oauth2":
		return true
	}
	return false
}

// RedactURL returns rawURL with any embedded HTTP/HTTPS credentials replaced.
// It redacts user:pass@host, token:@host, token:x-oauth-basic@host, and
// token@host forms while preserving ssh://git@host and git@host:path URLs.
func RedactURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		if scheme, user, pass, rest, ok := cutUserinfo(rawURL); ok {
			redacted := "xxxxx"
			if isPlaceholderHTTPUser(user) || !strings.HasPrefix(scheme, "http") {
				redacted = user
			}
			if pass != "" {
				redacted += ":xxxxx"
			}
			return scheme + "://" + redacted + "@" + rest
		}
		return rawURL
	}
	if u.User == nil {
		return rawURL
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		redacted := *u
		user := u.User.Username()
		if !isPlaceholderHTTPUser(user) {
			user = "xxxxx"
		}
		if _, hasPass := u.User.Password(); hasPass {
			redacted.User = url.UserPassword(user, "xxxxx")
		} else if user != u.User.Username() {
			redacted.User = url.User(user)
		} else {
			return rawURL
		}
		return redacted.String()
	}
	if _, hasPass := u.User.Password(); hasPass {
		return u.Redacted()
	}
	return rawURL
}

// cutUserinfo splits an address that Go can't parse, such as one with a "^" or
// a lone "%" in its password: what stands before the last "@" of the authority
// are the credentials. A password with a "/" ends the authority early, so
// without an "@" there, the last one of the address counts.
func cutUserinfo(rawURL string) (scheme, user, pass, rest string, ok bool) {
	scheme, after, ok := strings.Cut(strings.TrimSpace(rawURL), "://")
	if !ok {
		return "", "", "", "", false
	}
	authority := after
	if i := strings.IndexAny(after, "/?#"); i >= 0 {
		authority = after[:i]
	}
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		at = strings.LastIndex(after, "@")
	}
	if at < 0 {
		return "", "", "", "", false
	}
	user, pass, _ = strings.Cut(after[:at], ":")
	return strings.ToLower(scheme), user, pass, after[at+1:], true
}

// URLSecrets extracts embedded credentials (decoded and raw percent-encoded
// forms of passwords and HTTP/HTTPS username-slot tokens, including
// token:@host and token:x-oauth-basic@host) from rawURL so callers can scrub
// them from errors.
func URLSecrets(rawURL string) []string {
	s := strings.TrimSpace(rawURL)
	u, err := url.Parse(s)
	if err != nil {
		var out []string
		scheme, user, pass, _, _ := cutUserinfo(s)
		if pass != "" && !strings.EqualFold(pass, "x-oauth-basic") {
			out = append(out, pass)
		}
		if strings.HasPrefix(scheme, "http") && !isPlaceholderHTTPUser(user) {
			out = append(out, user)
		}
		return out
	}
	if u.User == nil {
		return nil
	}
	var out []string
	add := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	rawUser, rawPass := "", ""
	if idx := strings.Index(s, "://"); idx >= 0 {
		authority := s[idx+3:]
		if slash := strings.IndexAny(authority, "/?#"); slash >= 0 {
			authority = authority[:slash]
		}
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			userinfo := authority[:at]
			if colon := strings.Index(userinfo, ":"); colon >= 0 {
				rawUser = userinfo[:colon]
				rawPass = userinfo[colon+1:]
			} else {
				rawUser = userinfo
			}
		}
	}
	if pass, hasPass := u.User.Password(); hasPass && pass != "" && !strings.EqualFold(pass, "x-oauth-basic") {
		add(pass)
		add(rawPass)
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		user := u.User.Username()
		if !isPlaceholderHTTPUser(user) {
			add(user)
			add(rawUser)
		}
	}
	return out
}

// ScrubSecrets replaces every non-empty secret in s with "[REDACTED]".
func ScrubSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}
