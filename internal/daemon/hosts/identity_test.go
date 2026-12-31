package hosts_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// Nobody who still heard of the old novad brings it back, however late.
func TestAReplacedIdentityStays(t *testing.T) {
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	asked, release := make(chan struct{}), make(chan struct{})
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "old"})
	}))
	t.Cleanup(old.Close)
	box, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect, HTTPURL: old.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.CheckIdentity(box, "old"); err != nil {
		t.Fatal(err)
	}
	tested := make(chan error, 1)
	go func() {
		_, err := mgr.TestHost(t.Context(), protocol.HostTestParams{ID: "box"})
		tested <- err
	}()
	<-asked
	mgr.ReplaceIdentity(box, "new")
	close(release)
	if err := <-tested; !errors.Is(err, hosts.ErrHostIdentityMismatch) {
		t.Errorf("the old one answered: %v", err)
	}
	if err := mgr.CheckIdentity(box, "new"); err != nil {
		t.Error(err)
	}
	// The same at any moment of a check, with many of them.
	for range 30000 {
		mgr.ReplaceIdentity(box, "old")
		var checks sync.WaitGroup
		started := make(chan struct{})
		for range 8 {
			checks.Go(func() {
				<-started
				for range 3 {
					_ = mgr.CheckIdentity(box, "old")
				}
			})
		}
		close(started)
		mgr.ReplaceIdentity(box, "new")
		checks.Wait()
		if err := mgr.CheckIdentity(box, "new"); err != nil {
			t.Fatal(err)
		}
	}
}
