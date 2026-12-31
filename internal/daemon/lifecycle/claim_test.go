package lifecycle

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestClaimDataDir(t *testing.T) {
	serves := func(t *testing.T, health protocol.HealthStatus) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(health) }))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	for _, tc := range []struct {
		name     string
		hostID   string // of the daemon that has the port, if any does
		locked   bool   // by one that is seen
		fallback bool
		held     bool // the error says that a daemon already runs
		inUse    bool
	}{
		{name: "free"},
		{name: "free, but the lock isn't", locked: true, held: true},
		{name: "its daemon has the port and a lock that isn't seen", hostID: "own", held: true},
		{name: "its daemon has the port and a lock that isn't seen, with fallback", hostID: "own", fallback: true, held: true},
		{name: "its daemon has both", hostID: "own", locked: true, fallback: true, held: true},
		{name: "another program has the port", hostID: "another", inUse: true},
		{name: "another program has the port, with fallback", hostID: "another", fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			own, err := EnsureHostID(dir)
			if err != nil {
				t.Fatal(err)
			}
			addr := "127.0.0.1:0"
			switch tc.hostID {
			case "own":
				addr = serves(t, protocol.HealthStatus{HostID: own, PID: 7})
			case "another":
				addr = serves(t, protocol.HealthStatus{HostID: tc.hostID, PID: 7})
			}
			if tc.locked {
				lock, err := AcquireLock(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Unlock()
			}
			claim, err := ClaimDataDir(t.Context(), dir, addr, tc.fallback)
			defer claim.Release()
			if errors.Is(err, ErrLockAlreadyHeld) != tc.held || errors.Is(err, syscall.EADDRINUSE) != tc.inUse || (err == nil) != (claim != nil) {
				t.Fatalf("claim %v, error %v", claim, err)
			}
			if entries, _ := os.ReadDir(dir); claim == nil && !tc.locked && len(entries) != 1 {
				t.Errorf("it left %v", entries)
			}
			if claim == nil {
				return
			}
			if held, pid, _ := IsLockHeld(dir); !held || pid != os.Getpid() {
				t.Error("it doesn't have the lock")
			}
			at := claim.Listener.Addr().String()
			if ln, err := net.Listen("tcp", at); err == nil {
				_ = ln.Close()
				t.Error("it doesn't have the port")
			}
			claim.Release()
			if ln, err := net.Listen("tcp", at); err != nil {
				t.Errorf("the port isn't free after the release: %v", err)
			} else {
				_ = ln.Close()
			}
			if held, _, _ := IsLockHeld(dir); held {
				t.Error("the lock isn't free after the release")
			}
		})
	}
}

// A daemon without its port must not even make the data directory.
func TestClaimWithoutThePortMakesNoDataDir(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := ClaimDataDir(t.Context(), dir, ln.Addr().String(), false); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("error %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the data directory: %v", err)
	}
}
