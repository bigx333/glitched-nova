package hosts_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A connection that starts while its host is being removed must not save the
// host again.
func TestConnectDuringRemoveHostDoesNotBringItBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	peer := startTestDaemon(t, "peer")
	token := peer.Tokens().Full

	var mgr *hosts.Manager
	var hostID string
	removing, removed := make(chan struct{}), make(chan struct{})
	loaded, connected := make(chan struct{}), make(chan struct{})
	mgr, err := hosts.NewManager(hosts.Config{
		// RemoveHost calls this after disconnecting and before deleting the host.
		SecretDelete: func(string) error {
			close(removing)
			go func() {
				defer close(connected)
				_, _ = mgr.Connect(ctx, hostID)
			}()
			select {
			case <-loaded: // The connection got in and has read the host.
			case <-time.After(200 * time.Millisecond): // It has to wait.
			}
			return nil
		},
		// Connect calls this after reading the host and before saving it.
		SecretLookup: func(string) (string, map[string]string, string, error) {
			select {
			case <-removing:
				close(loaded)
				<-removed
			default:
			}
			return token, nil, "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	host, err := mgr.AddHost(ctx, protocol.HostAddParams{
		ID: peer.HostID(), Name: "peer", Transport: protocol.HostTransportDirect,
		HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostID = host.ID

	err = mgr.RemoveHost(ctx, hostID)
	close(removed)
	if err != nil {
		t.Fatal(err)
	}
	<-connected
	if h, err := mgr.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err == nil {
		t.Fatalf("host came back after RemoveHost: %+v", h)
	}
}

// Deleting a sandbox removes its host without the lock of the connection.
func TestConnectToASandboxThatIsDeletedMeanwhile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	peer := startTestDaemon(t, "peer")
	db, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mgr, err := hosts.NewManager(hosts.Config{
		Store: db,
		// Connect calls this after reading the host and before saving it.
		SecretLookup: func(string) (string, map[string]string, string, error) {
			_ = db.DeleteSandbox(ctx, protocol.Host{ID: peer.HostID(), Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "sb"}})
			return peer.Tokens().Full, nil, "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	host, err := db.UpsertHost(ctx, protocol.Host{
		ID: peer.HostID(), Name: "peer", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportSandbox, Enabled: true,
		HTTPURL: peer.URL(), WSURL: peer.WSURL(), Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "sb", SandboxState: "running"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(ctx, host.ID); !errors.Is(err, hosts.ErrHostNotFound) {
		t.Errorf("Connect = %v, want %v", err, hosts.ErrHostNotFound)
	}
	if mgr.ConnectedPeerClient(host.ID) != nil {
		t.Error("the hub stays connected to a deleted sandbox")
	}
}

func TestForgetHostLeavesTheNextMachineWithThatID(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	deleted := 0
	mgr, err := hosts.NewManager(hosts.Config{Store: db, SecretDelete: func(string) error { deleted++; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := db.UpsertHost(ctx, protocol.Host{ID: "h", Name: "next"}); err != nil {
		t.Fatal(err)
	}
	if mgr.ForgetHost(ctx, "h") || deleted != 0 {
		t.Errorf("took the secrets of another machine %d times", deleted)
	}
	if err := db.DeleteHost(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if !mgr.ForgetHost(ctx, "h") || deleted != 1 {
		t.Errorf("secrets deleted %d times, want once", deleted)
	}
}
