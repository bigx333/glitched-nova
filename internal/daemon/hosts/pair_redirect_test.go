package hosts_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// The hub pairs with the address it was given, and with no other one that the
// machine there names, be it in a redirect or in its reply.
func TestPairingStaysAtItsAddress(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		http.NotFound(w, r)
	}))
	defer other.Close()
	var redirects atomic.Bool
	redirects.Store(true)
	machine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "peer"})
		case redirects.Load():
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
		default:
			_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{
				HostID: "peer", Token: "minted", HTTPURL: other.URL, WSURL: "ws" + strings.TrimPrefix(other.URL, "http") + "/ws",
			})
		}
	}))
	defer machine.Close()
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	_, _, err = mgr.PairRedeem(t.Context(), machine.URL, "NOVA-1234-5678", "Peer")
	if _, ok := errors.AsType[*client.HubRedirectError](err); !ok {
		t.Errorf("a redirect: %v", err)
	}
	redirects.Store(false)
	h, _, err := mgr.PairRedeem(t.Context(), machine.URL, "NOVA-1234-5678", "Peer")
	if err != nil || h.HTTPURL != machine.URL || h.WSURL != "ws"+strings.TrimPrefix(machine.URL, "http")+"/ws" {
		t.Errorf("saved %q and %q, %v; want %q", h.HTTPURL, h.WSURL, err, machine.URL)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the other address got %d requests", n)
	}
}
