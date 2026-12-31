package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

// Claim is what a daemon needs before it may touch its data directory: its port
// and then the directory's lock. It keeps both until it ends. The lock alone
// doesn't do: a sandbox provider can put another file in the place of the one
// that a running daemon has locked, and then both hold "the" lock.
type Claim struct {
	Listener net.Listener
	Lock     *InstanceLock
}

// ClaimDataDir gets addr and then the lock of dataDir, and changes nothing but
// daemon.lock. A daemon that already serves dataDir is ErrLockAlreadyHeld. With
// fallback, another program on the port means any free port of this machine.
func ClaimDataDir(ctx context.Context, dataDir, addr string, fallback bool) (*Claim, error) {
	ln, err := net.Listen("tcp", addr)
	for i := 1; errors.Is(err, syscall.EADDRINUSE); i++ {
		held, pid, lockErr := IsLockHeld(dataDir)
		if lockErr == nil && held && i < DefaultLockRetryAttempts { // It may be about to end.
			if err := sleepContext(ctx, DefaultLockRetryInterval); err != nil {
				return nil, err
			}
			ln, err = net.Listen("tcp", addr)
			continue
		}
		if lockErr == nil && held {
			return nil, fmt.Errorf("%w (pid %d)", ErrLockAlreadyHeld, pid)
		}
		if hostID, idErr := ReadHostID(dataDir); idErr == nil {
			if health, ok := AskHealth(ctx, addr, 2*time.Second); ok && health.HostID == hostID {
				return nil, fmt.Errorf("%w: the daemon on %s (pid %d) serves %s, but its lock can't be seen", ErrLockAlreadyHeld, addr, health.PID, dataDir)
			}
		}
		if fallback {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
		break
	}
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	lock, err := AcquireLock(dataDir)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &Claim{Listener: ln, Lock: lock}, nil
}

// Release gives up both. It can be called more than once.
func (c *Claim) Release() {
	if c != nil {
		_ = c.Listener.Close()
		_ = c.Lock.Unlock()
	}
}

// AskHealth asks for /healthz on the port of addr on this machine, without a
// proxy and without a login, since any program can have the port.
func AskHealth(ctx context.Context, addr string, limit time.Duration) (health protocol.HealthStatus, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	_, port, _ := net.SplitHostPort(addr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return health, false
	}
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return health, false
	}
	defer resp.Body.Close()
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health)
	return health, err == nil
}
