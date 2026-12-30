package hosts

import (
	"cmp"
	"context"
	"strings"

	"glitched-nova/internal/protocol"
)

// AccessOf is what t runs with on its machine, whose preferences prefs reads.
// Only that machine knows what a blank access means, so whatever sends a thread
// or a draft to another one sends this with it.
func AccessOf(ctx context.Context, t protocol.Thread, prefs func(context.Context) (protocol.AppPreferences, error)) (protocol.PermissionMode, error) {
	if t.Subagent != nil && t.Subagent.Placement == protocol.SubagentPlacementShared {
		return protocol.PermissionPlan, nil
	}
	if strings.TrimSpace(string(t.PermissionMode)) != "" {
		return t.PermissionMode, nil
	}
	p, err := prefs(ctx)
	if err != nil {
		return "", err
	}
	return cmp.Or(p.DefaultPermissions, protocol.PermissionSupervised), nil
}
