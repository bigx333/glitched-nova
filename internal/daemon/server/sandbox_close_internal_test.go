package server

import (
	"context"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestSandboxCloseFallsBackOnlyOnUnknownMethod(t *testing.T) {
	hub, cli := startInternalHub(t)
	var calls atomic.Int32
	url, token := startFakePeerWS(t, "worker", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method == methodSandboxClose {
			p, _ := decodeParams[closureRequest](req.Params)
			if p.Action == "close" {
				if calls.Add(1) == 1 {
					return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)
				}
				return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, "cannot read the final state", false)
			}
		}
		return protocol.OKResult{OK: true}, nil
	})
	h := protocol.Host{ID: connectFakePeer(t, cli, "worker", url, token), Sandbox: &protocol.HostSandboxMeta{SandboxID: "box"}}
	if c, err := hub.closeForDelete(t.Context(), h); err != nil || c != nil || calls.Load() != 1 {
		t.Fatalf("older daemon: %v, %v", c, err)
	}
	if _, err := hub.closeForDelete(t.Context(), h); err == nil {
		t.Fatal("treated a failed close as an old daemon")
	}
}
