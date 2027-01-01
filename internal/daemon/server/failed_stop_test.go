package server_test

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The stop ends the hub's tries to connect again. If it fails, the sandbox runs on and
// the hub has to come back to it by itself, unless the user disconnects it.
func TestStopThatFailsDuringAReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		provider   protocol.SandboxProviderID
		disconnect bool
	}{
		{"docker", protocol.SandboxProviderDocker, false},
		{"boat", protocol.SandboxProviderBoat, false},
		{"disconnected", protocol.SandboxProviderDocker, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			link := newSilentLink(t)
			h := newSleepyHubVia(t, tc.provider, link)
			host := func() protocol.Host {
				host, err := h.cli.HostGet(t.Context(), protocol.HostGetParams{ID: h.hostID})
				if err != nil {
					t.Fatal(err)
				}
				return *host
			}
			online := func() bool { return host().Status == protocol.HostStatusOnline }
			waitUntil(t, "the connection", online)
			link.down.Store(true)
			link.breakAll()
			waitUntil(t, "the lost connection", func() bool { return !online() })
			h.box.failStop.Store(true)
			if err := h.cli.Call(t.Context(), protocol.MethodSandboxStop, protocol.SandboxActionParams{HostID: h.hostID}, nil); err == nil {
				t.Fatal("the failed stop says nothing")
			}
			waitUntil(t, "the first try", func() bool { return host().LastError != "" })
			if tc.disconnect {
				if _, err := h.cli.HostDisconnect(t.Context(), h.hostID); err != nil {
					t.Fatal(err)
				}
			}
			link.down.Store(false)
			if tc.disconnect {
				time.Sleep(3 * time.Second) // The next try would be after two.
				if online() {
					t.Error("the hub connected to a machine that the user disconnected")
				}
				return
			}
			waitUntil(t, "the new connection", online)
			if len(h.box.starting) != 0 {
				t.Error("the sandbox was started, which ran")
			}
		})
	}
}
