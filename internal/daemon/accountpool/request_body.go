package accountpool

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"glitched-nova/internal/protocol"
)

// ParsedRequest is what routing needs from one inbound request body.
type ParsedRequest struct {
	Family protocol.PoolModelFamily
	// AffinityID pins a conversation to an account ("session:<id>" or
	// "cache:<key>"); empty when the request carries none.
	AffinityID       string
	ParentAffinityID string
	// ForAccount returns the body to send upstream for an account with the
	// given Anthropic account UUID.
	ForAccount func(accountUUID string) []byte
}

const uuidPattern = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`

var (
	uuidRE             = regexp.MustCompile(`^` + uuidPattern + `$`)
	accountComponentRE = regexp.MustCompile(`(?i)(^|_)account_(` + uuidPattern + `)(_|$)`)
	sessionComponentRE = regexp.MustCompile(`(?i)(?:^|_)session_(` + uuidPattern + `)$`)
)

// affinityIdentifier accepts a short printable string and rejects the rest.
func affinityIdentifier(v any) string {
	s, ok := v.(string)
	if !ok || len(s) > 512 || strings.TrimSpace(s) == "" {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return s
}

func unchanged(body []byte) func(string) []byte {
	return func(string) []byte { return body }
}

type claudeUser struct {
	sessionID       string
	parentSessionID string
	forAccount      func(accountUUID string) (string, bool)
}

func parseClaudeUserID(userID string) claudeUser {
	var encoded map[string]any
	if err := json.Unmarshal([]byte(userID), &encoded); err == nil && encoded != nil {
		session := affinityIdentifier(encoded["session_id"])
		parent := affinityIdentifier(encoded["parent_session_id"])
		if session == "" || parent == session {
			parent = ""
		}
		original, present := encoded["account_uuid"]
		origStr, isStr := original.(string)
		rewritable := present && (original == nil || (isStr && uuidRE.MatchString(origStr)))
		return claudeUser{
			sessionID:       session,
			parentSessionID: parent,
			forAccount: func(accountUUID string) (string, bool) {
				if !rewritable || (isStr && origStr == accountUUID) {
					return "", false
				}
				next := make(map[string]any, len(encoded))
				for k, v := range encoded {
					next[k] = v
				}
				next["account_uuid"] = accountUUID
				raw, err := json.Marshal(next)
				if err != nil {
					return "", false
				}
				return string(raw), true
			},
		}
	}
	var session string
	if m := sessionComponentRE.FindStringSubmatch(userID); m != nil {
		session = affinityIdentifier(m[1])
	}
	return claudeUser{
		sessionID: session,
		forAccount: func(accountUUID string) (string, bool) {
			loc := accountComponentRE.FindStringSubmatchIndex(userID)
			if loc == nil {
				return "", false
			}
			// Replace only the uuid group of the first match.
			rewritten := userID[:loc[4]] + accountUUID + userID[loc[5]:]
			return rewritten, rewritten != userID
		},
	}
}

// ParseClaudeRequestBody extracts the model family and session affinity from
// an Anthropic Messages body.
func ParseClaudeRequestBody(body []byte) ParsedRequest {
	out := ParsedRequest{Family: protocol.PoolFamilyOther, ForAccount: unchanged(body)}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return out
	}
	var model string
	_ = json.Unmarshal(req["model"], &model)
	out.Family = ModelFamily(model)

	var metadata map[string]json.RawMessage
	if raw, ok := req["metadata"]; ok {
		_ = json.Unmarshal(raw, &metadata)
	}
	var userID string
	if metadata == nil || json.Unmarshal(metadata["user_id"], &userID) != nil || metadata["user_id"] == nil {
		return out
	}
	user := parseClaudeUserID(userID)
	if user.sessionID != "" {
		out.AffinityID = "session:" + user.sessionID
	}
	if user.parentSessionID != "" {
		out.ParentAffinityID = "session:" + user.parentSessionID
	}
	out.ForAccount = func(accountUUID string) []byte {
		if accountUUID == "" {
			return body
		}
		rewritten, ok := user.forAccount(accountUUID)
		if !ok {
			return body
		}
		meta := make(map[string]json.RawMessage, len(metadata))
		for k, v := range metadata {
			meta[k] = v
		}
		meta["user_id"], _ = json.Marshal(rewritten)
		next := make(map[string]json.RawMessage, len(req))
		for k, v := range req {
			next[k] = v
		}
		next["metadata"], _ = json.Marshal(meta)
		raw, err := json.Marshal(next)
		if err != nil {
			return body
		}
		return raw
	}
	return out
}

func parseJSONObject(s string) map[string]any {
	if s == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func firstIdentifier(vals ...any) string {
	for _, v := range vals {
		if id := affinityIdentifier(v); id != "" {
			return id
		}
	}
	return ""
}

// ParseCodexRequestBody extracts session affinity from a Responses request.
// Codex models share one quota, so the family is always other.
func ParseCodexRequestBody(body []byte, h http.Header) ParsedRequest {
	out := ParsedRequest{Family: protocol.PoolFamilyOther, ForAccount: unchanged(body)}
	request := parseJSONObject(string(body))
	client, _ := request["client_metadata"].(map[string]any)
	headerTurn := parseJSONObject(h.Get("x-codex-turn-metadata"))
	bodyTurnRaw, _ := client["x-codex-turn-metadata"].(string)
	bodyTurn := parseJSONObject(bodyTurnRaw)

	hv := func(name string) any {
		if v, ok := headerValue(h, name); ok {
			return v
		}
		return nil
	}
	session := firstIdentifier(
		hv("thread-id"), headerTurn["thread_id"], client["thread_id"], bodyTurn["thread_id"],
		hv("session-id"), hv("session_id"), headerTurn["session_id"], client["session_id"], bodyTurn["session_id"],
	)
	cacheKey := affinityIdentifier(request["prompt_cache_key"])
	switch {
	case session != "":
		out.AffinityID = "session:" + session
	case cacheKey != "":
		out.AffinityID = "cache:" + cacheKey
	}
	if session == "" {
		return out
	}
	for _, v := range []any{
		headerTurn["forked_from_thread_id"], bodyTurn["forked_from_thread_id"], hv("x-codex-parent-thread-id"),
		headerTurn["parent_thread_id"], client["x-codex-parent-thread-id"], bodyTurn["parent_thread_id"],
	} {
		if id := affinityIdentifier(v); id != "" && id != session {
			out.ParentAffinityID = "session:" + id
			break
		}
	}
	return out
}
