package accountpool

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
)

const (
	chatGPTAuthClaim    = "https://api.openai.com/auth"
	chatGPTProfileClaim = "https://api.openai.com/profile"
)

func unverifiedJWTClaims(token string) map[string]any {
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

func codexAccessTokenExpiresAt(token string) *int64 {
	if exp, ok := unverifiedJWTClaims(token)["exp"].(float64); ok {
		return i64(int64(math.Round(exp * 1000)))
	}
	return nil
}
