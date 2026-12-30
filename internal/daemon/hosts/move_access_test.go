package hosts_test

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// A thread keeps the access that it has on its own machine. If that one lost it
// during the move, another that it knows doesn't get to say.
func TestMoveTakesTheAccessFromTheThreadsMachine(t *testing.T) {
	e := newMoveEnv(t)
	ctx := t.Context()
	other := startTestDaemon(t, "other")
	th, err := other.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claimed", ProviderID: "mock", ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: e.peer.URL(), WSURL: e.peer.WSURL(), Token: e.peer.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion}})
	if err == nil {
		err = peer.Connect(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	h, err := peer.HostAdd(ctx, protocol.HostAddParams{Name: "Other", Transport: protocol.HostTransportDirect, HTTPURL: other.URL(), WSURL: other.WSURL(), Token: other.Tokens().Full})
	if err == nil {
		_, err = peer.HostConnect(ctx, h.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	access := func(runsIt bool) (protocol.PermissionMode, error) {
		return hosts.AccessThereForTest(ctx, e.hub.Store(), e.hub.Hosts(), protocol.ThreadMoveHostParams{ThreadID: th.ID, SourceHostID: e.peer.HostID(), SourceRunsIt: runsIt})
	}
	if mode, err := access(false); err != nil || mode != protocol.PermissionFullAccess {
		t.Fatalf("the peer passes on %q, %v", mode, err)
	}
	if mode, err := access(true); err == nil || !strings.Contains(err.Error(), "doesn't have it any more") {
		t.Errorf("another machine said %q, %v", mode, err)
	}
	// Without an access of its own it has the default of its machine, which the
	// peer doesn't tell. The peer's own default isn't it.
	for srv, mode := range map[*server.Server]protocol.PermissionMode{other: protocol.PermissionPlan, e.peer: protocol.PermissionFullAccess} {
		if _, err := srv.Store().UpdatePreferences(ctx, json.RawMessage(`{"defaultPermissions":"`+string(mode)+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	unset, err := other.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Plans", ProviderID: "mock", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := peer.ThreadGet(ctx, unset.ID); err != nil || got.PermissionMode != "" {
		t.Fatalf("the peer passes on %+v, %v", got, err)
	}
	move := func(id string) (protocol.ThreadMoveHostResult, error) {
		return e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: id, TargetHostID: "local", WorktreeMode: "scratch"})
	}
	if res, err := move(unset.ID); err == nil || !strings.Contains(err.Error(), "Choose an access in the thread") || res.TargetThread.ID != "" {
		t.Errorf("moved with %q, %v", res.TargetThread.PermissionMode, err)
	}
	plan := protocol.PermissionPlan
	if _, err := e.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: unset.ID, PermissionMode: &plan}); err != nil {
		t.Fatal(err)
	}
	if res, err := move(unset.ID); err != nil || res.TargetThread.PermissionMode != plan {
		t.Errorf("after the choice: moved with %q, %v", res.TargetThread.PermissionMode, err)
	}
}
