package server_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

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

// The host ID that a caller gives with a container's name or ID must be its own.
func TestContainerIsNotTakenForAnotherHost(t *testing.T) {
	t.Parallel()
	const full = "c0ffee0123456789"
	h := dockerWithNames(t, full)
	call := func(method, id, hostID string) error {
		return h.cli.Call(h.ctx, method, map[string]any{"providerId": protocol.SandboxProviderDocker, "sandboxId": id, "hostId": hostID, "confirm": true, "allowHistoryLoss": true}, nil)
	}
	// The ID that Nova would give its host can be another machine's by now.
	taken := protocol.Host{ID: "sbx_docker_" + full, Name: "workshop", Kind: protocol.HostKindMachine}
	before, err := h.hub.Store().UpsertHost(h.ctx, taken)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"web", "c0ffee", full} {
		for _, hostID := range []string{h.hostID, "unknown", taken.ID, ""} {
			for _, method := range []string{protocol.MethodSandboxDelete, protocol.MethodSandboxStart, protocol.MethodSandboxStop} {
				if err := call(method, id, hostID); err == nil {
					t.Errorf("%s of %s for the host %s was accepted", method, id, hostID)
				}
			}
		}
	}
	if n := h.adapter.deleteCalls.Load() + h.adapter.startCalls.Load() + h.adapter.stopCalls.Load(); n != 0 {
		t.Errorf("%d calls reached the container", n)
	}
	if got, err := h.hub.Store().GetHost(h.ctx, taken.ID); err != nil || got.Kind != taken.Kind || got.Status != before.Status {
		t.Errorf("the other machine changed: %+v, %v", got, err)
	}
	if err := h.hub.Store().DeleteHost(h.ctx, taken.ID); err != nil {
		t.Fatal(err)
	}
	p := protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: "web", HostID: taken.ID}
	preview, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{ProviderID: p.ProviderID, SandboxID: p.SandboxID, HostID: p.HostID})
	if err != nil {
		t.Fatal(err)
	}
	p.Agreed = preview.AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, p); err != nil || !slices.Equal(h.adapter.deletedIDs, []string{full}) {
		t.Errorf("deleted %v for its own host: %v", h.adapter.deletedIDs, err)
	}
}

// A container can take a name right after Docker said that nobody has it.
func TestUnknownContainerNameIsAskedForOnce(t *testing.T) {
	t.Parallel()
	for _, method := range []string{protocol.MethodSandboxDelete, protocol.MethodSandboxDeletePreview, protocol.MethodSandboxStart, protocol.MethodSandboxStop} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
			late := func() {
				h.adapter.mu.Lock()
				defer h.adapter.mu.Unlock()
				h.adapter.sandboxes["late"] = protocol.SandboxInstance{ID: "c0ffee", ProviderID: protocol.SandboxProviderDocker, State: sandbox.StateStopped}
			}
			h.adapter.missed.Store(&late)
			err := h.cli.Call(h.ctx, method, map[string]any{"providerId": protocol.SandboxProviderDocker, "sandboxId": "late", "confirm": true, "allowHistoryLoss": true}, nil)
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("err = %v, want not found", err)
			}
			if h.adapter.missed.Load() != nil {
				t.Error("Docker wasn't asked")
			}
			if n := h.adapter.deleteCalls.Load() + h.adapter.startCalls.Load() + h.adapter.stopCalls.Load(); n != 0 {
				t.Errorf("%d calls reached the container", n)
			}
			if host, err := h.hub.Store().GetHost(h.ctx, "sbx_docker_late"); err == nil {
				t.Errorf("made a host for the name: %+v", host)
			}
		})
	}
}

// A container of which the hub has only the host keeps that host.
func TestContainerWithOnlyAHostStops(t *testing.T) {
	t.Parallel()
	h := dockerWithNames(t, "sbx-1")
	if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `DELETE FROM sandbox_instances`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: "web"}); err != nil {
		t.Fatal(err)
	}
	if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err != nil || sb.HostID != h.hostID {
		t.Errorf("after the stop: %+v, %v", sb, err)
	}
}

// What the hub still has of a container that is gone can be deleted by its ID.
func TestDeleteOfAGoneContainerWithOnlyAHost(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `DELETE FROM sandbox_instances`}}); err != nil {
		t.Fatal(err)
	}
	h.adapter.vanish(h.sbID)
	if err := h.cli.Call(h.ctx, protocol.MethodSandboxDelete, map[string]any{"providerId": protocol.SandboxProviderDocker, "sandboxId": h.sbID, "confirm": true, "allowHistoryLoss": true}, nil); err != nil {
		t.Fatal(err)
	}
	if host, err := h.hub.Store().GetHost(h.ctx, h.hostID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("its host is still there: %+v, %v", host, err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		t.Errorf("deleted a gone container %d times", n)
	}
}
