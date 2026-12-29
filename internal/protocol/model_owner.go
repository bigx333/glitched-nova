package protocol

import "strings"

// ModelOwner is the built-in provider that names its models like modelID, or
// "" when the name does not tell. Names are used because a provider's own list
// is empty while its CLI has no login, as with accounts from the pool.
func ModelOwner(modelID string) string {
	m := strings.ToLower(strings.TrimSpace(modelID))
	switch strings.TrimSuffix(m, "[1m]") {
	case "opus", "sonnet", "haiku", "fable":
		return "claude"
	}
	switch {
	case strings.HasPrefix(m, "claude-"):
		return "claude"
	case strings.HasPrefix(m, "gpt-"):
		return "codex"
	case strings.HasPrefix(m, "gemini-"):
		return "antigravity"
	}
	return ""
}

// IsOtherProvidersModel reports whether modelID, by its name, clearly belongs
// to another provider than providerID. Only Claude and Codex are held to their
// own names: the others offer models of several makers. A model that the
// provider lists itself is fine under any name, which callers check.
func IsOtherProvidersModel(providerID, modelID string) bool {
	owner := ModelOwner(modelID)
	return owner != "" && owner != providerID && (providerID == "claude" || providerID == "codex")
}
