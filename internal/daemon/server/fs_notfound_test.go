package server

import (
	"context"
	"testing"

	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/protocol"
)

// fs.read of a missing file must report not_found (not internal), so clients
// can tell "file isn't here" apart from other read failures.
func TestMapRPCError_MissingWorkspaceFileIsNotFound(t *testing.T) {
	t.Parallel()
	_, err := workspace.NewFS().ReadFile(context.Background(), t.TempDir(), "docs/missing.md", 0)
	if err == nil {
		t.Fatal("expected an error reading a missing file")
	}
	if got := mapRPCError(err); got.Code != protocol.ErrCodeNotFound {
		t.Fatalf("missing file mapped to %q (%v), want %q", got.Code, got, protocol.ErrCodeNotFound)
	}
}
