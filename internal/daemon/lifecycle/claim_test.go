package lifecycle

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClaimDataDir(t *testing.T) {
	for _, tc := range []struct {
		name     string
		taken    bool // the port
		locked   bool
		fallback bool
		held     bool // the error says that a daemon already runs
		inUse    bool
	}{
		{name: "free"},
		{name: "free, but the lock isn't", locked: true, held: true},
		{name: "a daemon has both", taken: true, locked: true, held: true, inUse: true},
		{name: "a daemon has both, with fallback", taken: true, locked: true, fallback: true, held: true, inUse: true},
		{name: "another program has the port", taken: true, inUse: true},
		{name: "another program has the port, with fallback", taken: true, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := t.TempDir(), "127.0.0.1:0"
			if tc.taken {
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				addr = ln.Addr().String()
			}
			if tc.locked { // by another process
				if err := os.WriteFile(filepath.Join(dir, LockFileName), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				defer holdLock(t, dir)()
			}
			claim, err := ClaimDataDir(t.Context(), dir, addr, tc.fallback, 50*time.Millisecond)
			defer claim.Release()
			if errors.Is(err, ErrLockAlreadyHeld) != tc.held || errors.Is(err, syscall.EADDRINUSE) != tc.inUse || (err == nil) != (claim != nil) {
				t.Fatalf("claim %v, error %v", claim, err)
			}
			if entries, _ := os.ReadDir(dir); claim == nil && !tc.locked && len(entries) != 0 {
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
	if _, err := ClaimDataDir(t.Context(), dir, ln.Addr().String(), false, 0); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("error %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the data directory: %v", err)
	}
}

// holdLock has a process of its own hold the lock of dir until release is called.
func holdLock(t *testing.T, dir string) (release func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHoldLock$")
	cmd.Env = append(os.Environ(), "NOVA_TEST_HOLD_LOCK="+dir)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err == nil {
		_, err = out.Read(make([]byte, 1))
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
}

// TestHoldLock isn't a test: it is the process of holdLock.
func TestHoldLock(t *testing.T) {
	dir := os.Getenv("NOVA_TEST_HOLD_LOCK")
	if dir == "" {
		t.Skip("only runs for holdLock")
	}
	if _, err := AcquireLock(dir); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("held")
	select {}
}
