package server_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A cleanup hangs, and the user deletes the same sandbox meanwhile. The cleanup
// then can't reach the provider, and must not list the sandbox with an error.
func TestLateCleanupDoesNotListADeletedSandbox(t *testing.T) {
	t.Parallel()
	for name, inTime := range map[string]bool{"block ran out": false, "delete fails": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
			host, err := h.hub.Store().GetHost(h.ctx, h.hostID)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
				t.Fatal(err)
			}
			h.adapter.failGet.Store(true)
			h.adapter.failDelete.Store(true)
			if err := h.hub.CleanUpLate(h.ctx, host, inTime); err == nil {
				t.Fatal("the cleanup should have failed")
			}
			if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the sandbox is back: %+v, %v", sb, err)
			}
			if got, err := h.hub.Store().GetHost(h.ctx, h.hostID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("its host is back: %+v, %v", got, err)
			}
		})
	}
}

// dockerWithNames has a container that Docker also finds by a name and a short ID.
func dockerWithNames(t *testing.T, full string) *sandboxHub {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	h.adapter.mu.Lock()
	defer h.adapter.mu.Unlock()
	box, ok := h.adapter.sandboxes[full]
	if !ok {
		box = protocol.SandboxInstance{ID: full, ProviderID: protocol.SandboxProviderDocker, Name: "web", State: sandbox.StateStopped}
		h.adapter.sandboxes[full] = box
	}
	h.adapter.sandboxes["web"], h.adapter.sandboxes["c0ffee"] = box, box
	return h
}

func TestStartsOfOneContainerWaitForEachOther(t *testing.T) {
	t.Parallel()
	const full = "c0ffee0123456789"
	h := dockerWithNames(t, full)
	unlock := sync.OnceFunc(h.hub.LockLifecycle(full))
	t.Cleanup(unlock)
	names := []string{"web", "c0ffee", full}
	errs := make(chan error, len(names))
	for _, name := range names {
		go func() {
			sb, err := h.cli.SandboxStart(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: name})
			if err == nil && (sb.ID != full || sb.HostID != "sbx_docker_"+full) {
				err = fmt.Errorf("started %s as %s on %s", name, sb.ID, sb.HostID)
			}
			errs <- err
		}()
	}
	eventually(t, 20*time.Second, func() bool { return h.hub.WaitingForLifecycle(full) == len(names) }, "the starts don't wait for each other")
	if n := h.adapter.startCalls.Load(); n != 0 {
		t.Errorf("%d starts didn't wait", n)
	}
	unlock()
	for range names {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestNameOfAKnownContainerMeansItsRecord(t *testing.T) {
	t.Parallel()
	h := dockerWithNames(t, "sbx-1") // The one that the hub made.
	p := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: "web"}

	h.adapter.failGet.Store(true)
	if _, err := h.cli.SandboxStart(h.ctx, p); err == nil || h.adapter.startCalls.Load() != 0 {
		t.Errorf("started a container that Docker didn't name: %v", err)
	}
	h.adapter.failGet.Store(false)

	if _, err := h.cli.SandboxStop(h.ctx, p); err != nil {
		t.Fatal(err)
	}
	if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err != nil || sb.HostID != h.hostID || sb.State != sandbox.StateStopped {
		t.Errorf("after a stop by name: %+v, %v", sb, err)
	}
	other := p
	other.HostID = "sbx_docker_other"
	if _, err := h.cli.SandboxStart(h.ctx, other); err == nil {
		t.Error("started it for another host")
	}
	byName := map[string]any{"providerId": p.ProviderID, "sandboxId": p.SandboxID, "confirm": true, "allowHistoryLoss": true}
	if err := h.cli.Call(h.ctx, protocol.MethodSandboxDelete, byName, nil); err != nil {
		t.Fatal(err)
	}
	if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("still listed after a delete by name: %+v, %v", sb, err)
	}
}
