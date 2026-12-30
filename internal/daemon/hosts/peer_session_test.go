package hosts_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// Callers racing Connect must not reach the peer before its session is ready:
// a turn started that early in a sandbox would miss the account pool.
func TestPeerClientWaitsForPeerSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	peer := startTestDaemon(t, "peer")
	started, release := make(chan struct{}), make(chan struct{})
	mgr, err := hosts.NewManager(hosts.Config{
		PeerSession: func(ctx context.Context, _ protocol.Host, _ *client.Client, ready func(), _ func(string)) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			ready()
			<-ctx.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	host, err := mgr.AddHost(ctx, protocol.HostAddParams{
		ID: peer.HostID(), Name: "peer", Transport: protocol.HostTransportDirect,
		HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = mgr.Connect(ctx, host.ID) }()
	<-started

	got := make(chan error, 1)
	go func() {
		_, err := mgr.PeerClient(ctx, host.ID)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("PeerClient returned before the peer session was ready (err=%v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}
