package hosts

import (
	"cmp"
	"context"
	"errors"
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

// AtSend makes the parameters of a call to another machine once that is
// connected, directly before the call. What creates or starts something reads
// the access here: getting there can take a while, and the user may lower it
// meanwhile. If it fails, nothing is sent and the error is ErrNotSent.
type AtSend func(context.Context) (any, error)

// ErrNotSent says that a call never went out.
var ErrNotSent = errors.New("nothing was sent")

type notSentError struct{ error }

func (e notSentError) Unwrap() error        { return e.error }
func (e notSentError) Is(target error) bool { return target == ErrNotSent }

// Params makes them, for a call that stays here.
func (at AtSend) Params(ctx context.Context) (any, error) {
	p, err := at(ctx)
	if err != nil {
		return nil, notSentError{err}
	}
	return p, nil
}
