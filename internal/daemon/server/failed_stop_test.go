package server_test

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// The stop ends the hub's tries to connect again. If it fails, the sandbox runs on and
// the hub has to come back to it by itself.
func TestStopThatFailsDuringAReconnect(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderDocker, protocol.SandboxProviderBoat} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			link := newSilentLink(t)
			h := newSleepyHubVia(t, providerID, link)
			online := func() bool {
				host, err := h.cli.HostGet(t.Context(), protocol.HostGetParams{ID: h.hostID})
				return err == nil && host.Status == protocol.HostStatusOnline
			}
			waitUntil(t, "the connection", online)
			link.down.Store(true)
			link.breakAll()
			waitUntil(t, "the lost connection", func() bool { return !online() })
			h.box.failStop.Store(true)
			if err := h.cli.Call(t.Context(), protocol.MethodSandboxStop, protocol.SandboxActionParams{HostID: h.hostID}, nil); err == nil {
				t.Fatal("the failed stop says nothing")
			}
			link.down.Store(false)
			waitUntil(t, "the new connection", online)
			if len(h.box.starting) != 0 {
				t.Error("the sandbox was started, which ran")
			}
		})
	}
}
