package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// modelOwner is the built-in provider that names its models like modelID, or
// "" when the name does not tell. Names are used because a provider's own list
// is empty while its CLI has no login, as with accounts from the pool.
func modelOwner(modelID string) string {
	m := strings.ToLower(normalizeWireModel(modelID))
	switch {
	case strings.HasPrefix(m, "claude-"), m != "" && isClaudeAlias(m):
		return ClaudeDriverID
	case strings.HasPrefix(m, "gpt-"):
		return CodexDriverID
	case strings.HasPrefix(m, "gemini-"):
		return AntigravityDriverID
	}
	return ""
}

// CheckModel reports an error when modelID clearly belongs to another provider
// than providerID. Only Claude and Codex are held to their own names: the
// others offer models of several makers. A model that the provider lists, as
// one behind a custom gateway, is fine under any name.
func (r *Registry) CheckModel(ctx context.Context, providerID, modelID string) error {
	providerID = strings.TrimSpace(providerID)
	owner := modelOwner(modelID)
	if owner == "" || owner == providerID || (providerID != ClaudeDriverID && providerID != CodexDriverID) {
		return nil
	}
	models, _ := r.Models(ctx, providerID)
	if slices.ContainsFunc(models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
		return nil
	}
	return fmt.Errorf("model %q belongs to provider %q, not %q: pick a %s model, or leave the model out to use its default",
		modelID, owner, providerID, providerID)
}
