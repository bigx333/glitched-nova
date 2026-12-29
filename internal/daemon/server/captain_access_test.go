package server_test

import (
	"context"
	"sync"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

// The user changes what a Captain may do, wherever it runs. The Captain can't.
func TestUserChangesACaptainsAccess(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	low, full := protocol.PermissionSupervised, protocol.PermissionFullAccess
	mode := func(id string) protocol.PermissionMode {
		t.Helper()
		th, err := f.app.ThreadGet(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return th.PermissionMode
	}
	apollo := f.crewFixture.agent(t, f.captain.ID)
	for name, c := range map[string]struct {
		id  string
		try func(protocol.ThreadUpdateParams) (*protocol.Thread, error)
	}{
		"on the hub": {f.captain.ID, func(p protocol.ThreadUpdateParams) (*protocol.Thread, error) { return apollo.ThreadUpdate(ctx, p) }},
		"on a VM":    {f.kirk.ID, func(p protocol.ThreadUpdateParams) (*protocol.Thread, error) { return f.agent.ThreadUpdate(ctx, p) }},
	} {
		for _, want := range []protocol.PermissionMode{full, low} {
			th, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: c.id, PermissionMode: &want})
			if err != nil || th.PermissionMode != want || mode(c.id) != want {
				t.Errorf("%s: the user's %s gave %+v, %v", name, want, th, err)
			}
		}
		_, err := c.try(protocol.ThreadUpdateParams{ID: c.id, PermissionMode: &full})
		wantRefusal(t, name+", by the Captain itself", err, protocol.ErrCodeForbidden, "exceeds ceiling")
		if got := mode(c.id); got != low {
			t.Errorf("%s: the Captain has %s now", name, got)
		}
	}
	// Nor can an agent on the hub raise one that asks more than itself.
	_, err := apollo.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full})
	if err == nil || mode(f.kirk.ID) != low {
		t.Errorf("another agent raised the Captain: %v", err)
	}

	if err := f.vms[0].Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err == nil {
		t.Error("a Captain whose machine is away was changed")
	}
	if known, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID); err != nil || known.PermissionMode != low {
		t.Errorf("the hub has %s on record, %v", known.PermissionMode, err)
	}
}

// An agent's change that was allowed can't undo the user's, and the hub records
// what the Captain's machine has, however the changes overlap.
func TestOverlappingChangesOfACaptainsAccess(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	low, full := protocol.PermissionSupervised, protocol.PermissionFullAccess
	set := func(cli *client.Client, id string, mode protocol.PermissionMode) error {
		_, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &mode})
		return err
	}
	apollo, phone := f.crewFixture.agent(t, f.captain.ID), f.client(t)
	for range 30 {
		if err := set(f.app, f.captain.ID, full); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { _ = set(apollo, f.captain.ID, full) })
		}
		if err := set(f.app, f.captain.ID, low); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if th, err := f.app.ThreadGet(ctx, f.captain.ID); err != nil {
			t.Fatal(err)
		} else if th.PermissionMode != low {
			t.Fatalf("the Captain has %s again", th.PermissionMode)
		}

		for i, cli := range []*client.Client{f.app, phone, f.app, phone} {
			wg.Go(func() {
				if err := set(cli, f.kirk.ID, []protocol.PermissionMode{low, full}[i%2]); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		th, err := f.app.ThreadGet(ctx, f.kirk.ID)
		known, kerr := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
		if err != nil || kerr != nil {
			t.Fatal(err, kerr)
		}
		if th.PermissionMode != known.PermissionMode {
			t.Fatalf("the VM has %s and the hub %s", th.PermissionMode, known.PermissionMode)
		}
	}
}
