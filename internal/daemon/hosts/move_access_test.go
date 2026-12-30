package hosts_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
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
}
