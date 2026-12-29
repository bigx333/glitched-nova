package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// CheckModel reports an error when modelID clearly belongs to another provider
// than providerID. A model that the provider lists, as one behind a custom
// gateway, is fine under any name.
func (r *Registry) CheckModel(ctx context.Context, providerID, modelID string) error {
	providerID = strings.TrimSpace(providerID)
	if !protocol.IsOtherProvidersModel(providerID, modelID) {
		return nil
	}
	models, _ := r.Models(ctx, providerID)
	if slices.ContainsFunc(models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
		return nil
	}
	return fmt.Errorf("model %q belongs to provider %q, not %q: pick a %s model, or leave the model out to use its default",
		modelID, protocol.ModelOwner(modelID), providerID, providerID)
}
