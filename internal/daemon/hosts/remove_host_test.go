package hosts_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
	db, err := store.Open(ctx, store.Options{DataDir: hosts.DataDirForTest(t)})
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
	db, err := store.Open(ctx, store.Options{DataDir: hosts.DataDirForTest(t)})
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

// A machine can be paired under the same ID while the last one is cleaned up.
// Its host and its token stay.
func TestPairingWaitsForForgetHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "h", ProtocolVersion: protocol.ProtocolVersion})
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{HostID: "h", Name: "next", Token: "new", ProtocolVersion: protocol.ProtocolVersion})
	}))
	defer srv.Close()
	db, err := store.Open(ctx, store.Options{DataDir: hosts.DataDirForTest(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var mgr *hosts.Manager
	saved, paired := make(chan struct{}), make(chan error, 1)
	mgr, err = hosts.NewManager(hosts.Config{
		Store:      db,
		SecretSave: func(string, string, map[string]string, string) error { close(saved); return nil },
		Logins:      func(string) (string, string, bool, error) { return "", "", false, nil },
		LoginProven: func(string, string) error { return nil },
		SecretSaveToken: func(string, string) (func() (bool, error), error) {
			return nil, errors.New("not used")
		},
		SecretDelete: func(string) error {
			go func() {
				_, _, err := mgr.PairRedeem(ctx, srv.URL, "NOVA-ABCD-EFGH", "next")
				paired <- err
			}()
			select {
			case <-saved:
				t.Error("the token was saved while the old one was being deleted")
			case <-time.After(200 * time.Millisecond): // It has to wait.
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if !mgr.ForgetHost(ctx, "h") {
		t.Fatal("the host has no record, but was left alone")
	}
	if err := <-paired; err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetHost(ctx, "h"); err != nil {
		t.Errorf("the paired host: %v", err)
	}
}

func TestForgetHostDeletesNoRecord(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{DataDir: hosts.DataDirForTest(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// ForgetHost reports the disconnect after it found no record.
	mgr, err := hosts.NewManager(hosts.Config{Store: db, EventSink: func(protocol.RealtimeEvent) {
		if _, err := db.UpsertHost(ctx, protocol.Host{ID: "h", Name: "next"}); err != nil {
			t.Error(err)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if !mgr.ForgetHost(ctx, "h") {
		t.Error("the next machine came too early for this test")
	}
	if _, err := db.GetHost(ctx, "h"); err != nil {
		t.Errorf("the next machine: %v", err)
	}
}
