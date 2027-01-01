package server_test

import (
	"context"
	"testing"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// Docker's stop has two steps: novad finishes, then the container ends. A caller
// who gives up in between must not leave a container without its novad.
func TestSandboxStopFinishesWithoutItsCaller(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	begun, goOn := make(chan struct{}), make(chan struct{})
	hold := func() { close(begun); <-goOn }
	h.adapter.onStop.Store(&hold)

	ctx, giveUp := context.WithCancel(h.ctx)
	defer giveUp()
	answer := make(chan error, 1)
	go func() {
		_, err := h.cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: h.sbID})
		answer <- err
	}()
	select {
	case <-begun:
	case err := <-answer:
		t.Fatalf("the stop didn't begin: %v", err)
	}
	giveUp()
	err := <-answer
	_, listErr := h.cli.HostList(h.ctx, protocol.HostListParams{}) // The hub has read the cancellation by then.
	close(goOn)
	if err == nil || listErr != nil {
		t.Fatalf("the caller gave up: %v; the hub's hosts: %v", err, listErr)
	}

	waitFor(t, func() bool {
		host, err := h.cli.HostGet(h.ctx, protocol.HostGetParams{ID: h.hostID})
		return err == nil && host.Sandbox != nil && host.Sandbox.SandboxState == sandbox.StateStopped && host.Status != protocol.HostStatusOnline
	}, "the hub didn't store the sandbox as stopped")
	h.adapter.mu.Lock()
	defer h.adapter.mu.Unlock()
	if state := h.adapter.sandboxes[h.sbID].State; state != sandbox.StateStopped {
		t.Errorf("the container is %s", state)
	}
}
