package server

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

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
	if c, err := hub.closeForDelete(t.Context(), h); err != nil || c == nil || !c.legacy || calls.Load() != 1 {
		t.Fatalf("older daemon: %v, %v", c, err)
	}
	if _, err := hub.closeForDelete(t.Context(), h); err == nil {
		t.Fatal("treated a failed close as an old daemon")
	}
}

// A handler that cannot be interrupted must prevent both a successful close
// and a second runtime using its store, even after the caller stops waiting.
func TestSandboxCloseWaitLimit(t *testing.T) {
	box, _ := startInternalHub(t)
	box.hubManages.Store(true)
	box.calls.Add(1)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := box.changeClosure(ctx, protocol.Request{Params: []byte(`{"action":"close","token":"busy"}`)})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("close with a busy store: %v", err)
		}
	case <-time.After(3 * time.Second):
		box.calls.Done()
		t.Fatal("close ignored the deadline")
	}
	for _, action := range []string{"open", "submit"} {
		if _, err := box.changeClosure(t.Context(), protocol.Request{Params: []byte(`{"action":"` + action + `","token":"busy"}`)}); err == nil {
			t.Errorf("accepted %s before drain", action)
		}
	}
	box.calls.Done()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		box.closeMu.RLock()
		active := box.active
		box.closeMu.RUnlock()
		if active != nil && active != box {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("did not resume after the last handler left")
		}
	}
}
