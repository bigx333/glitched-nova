package panes_test

import (
	"context"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

type olderHub struct {
	state.Backend
	calls []string
}

func (h *olderHub) Call(_ context.Context, method string, _, _ any) error {
	h.calls = append(h.calls, method)
	return protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method "+method, false)
}

// An older Nova would open the pull request without a push.
func TestAnOlderNovaIsNotAskedForAPullRequest(t *testing.T) {
	hub := &olderHub{}
	err := panes.PushAndCreatePR(t.Context(), hub, protocol.PRCreateParams{Title: "x"}, &protocol.PRCreateResult{})
	if err == nil || !strings.Contains(err.Error(), "too old") || len(hub.calls) != 1 || hub.calls[0] == protocol.MethodPRCreate {
		t.Fatalf("got %v after %v", err, hub.calls)
	}
}
