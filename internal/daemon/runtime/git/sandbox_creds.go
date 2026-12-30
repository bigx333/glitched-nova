package git

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// noEnterpriseEnv keeps GitHub Enterprise tokens out of github.com lookups.
var noEnterpriseEnv = map[string]string{"GH_ENTERPRISE_TOKEN": "", "GITHUB_ENTERPRISE_TOKEN": ""}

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
// token@host forms while preserving ssh://git@host and git@host:path URLs. A
// query or fragment can hold a token too, so both are cut off.
func RedactURL(rawURL string) string {
	if helper, address := protocol.CutRemoteHelper(rawURL); helper != "" {
		return helper + RedactURL(address)
	}
	if scheme, after, ok := strings.Cut(rawURL, "://"); ok {
		if i := strings.IndexAny(after, "?#"); i >= 0 {
			if _, err := url.Parse(strings.TrimSpace(rawURL)); err != nil && strings.Contains(after[i:], "@") {
				return scheme + "://xxxxx" // This may be within a password.
			}
			rawURL = scheme + "://" + after[:i]
		}
	}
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

// URLSecrets returns what is secret in rawURL so callers can scrub it from
// errors: its credentials, its query and its fragment.
func URLSecrets(rawURL string) []string {
	_, rawURL = protocol.CutRemoteHelper(rawURL)
	out := userinfoSecrets(rawURL)
	_, after, ok := strings.Cut(strings.TrimSpace(rawURL), "://")
	i := strings.IndexAny(after, "?#")
	if !ok || i < 0 {
		return out
	}
	add := func(v string) {
		// Less is no token, and would tear up the rest of the text.
		if len(v) >= 6 && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if strings.Contains(after[i:], "@") {
		add(after) // The "?" or "#" may be within a password.
	}
	add(after[i+1:])
	for _, part := range strings.FieldsFunc(after[i:], func(r rune) bool { return strings.ContainsRune("?#&;", r) }) {
		if _, value, ok := strings.Cut(part, "="); ok {
			part = value
		}
		add(part)
		if decoded, err := url.QueryUnescape(part); err == nil {
			add(decoded)
		}
	}
	return out
}

// userinfoSecrets extracts embedded credentials (decoded and raw percent-encoded
// forms of passwords and HTTP/HTTPS username-slot tokens, including
// token:@host and token:x-oauth-basic@host) from rawURL.
func userinfoSecrets(rawURL string) []string {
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

// ScrubSecrets replaces every non-empty secret in s with "[REDACTED]". The
// longest go first, since one can be a part of another.
func ScrubSecrets(s string, secrets ...string) string {
	secrets = slices.Clone(secrets)
	slices.SortStableFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}
