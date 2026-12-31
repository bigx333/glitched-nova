package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

// ClaimWait is how long a start waits for a daemon that may be about to end.
const ClaimWait = DefaultLockRetryAttempts * DefaultLockRetryInterval

// Claim is what a daemon needs before it may touch its data directory: its port,
// the directory's lock, and that no other daemon uses the directory. It keeps
// port and lock until it ends. The lock alone doesn't do: a sandbox provider can
// put another file in the place of the one that a running daemon has locked, and
// then both hold "the" lock.
type Claim struct {
	Listener net.Listener
	Lock     *InstanceLock
}

// ClaimDataDir gets addr and then dataDir, and changes nothing but daemon.lock.
// If another daemon still uses dataDir after limit, that is ErrLockAlreadyHeld,
// and syscall.EADDRINUSE too if addr isn't free either. With fallback, another
// program on the port means any free port of this machine.
func ClaimDataDir(ctx context.Context, dataDir, addr string, fallback bool, limit time.Duration) (*Claim, error) {
	deadline := time.Now().Add(limit)
	// again pauses, unless the time is up.
	again := func() bool {
		return time.Now().Before(deadline) && sleepContext(ctx, DefaultLockRetryInterval) == nil
	}
	var ln net.Listener
	for {
		var err error
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		err = fmt.Errorf("listen %s: %w", addr, err)
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, err
		}
		users, uerr := DataDirUsers(dataDir)
		if uerr != nil {
			if again() {
				continue
			}
			return nil, errors.Join(err, uerr)
		}
		if len(users) > 0 {
			if again() {
				continue
			}
			return nil, fmt.Errorf("%w (pid %d): %w", ErrLockAlreadyHeld, users[0], err)
		}
		if !fallback {
			return nil, err
		}
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
		break
	}
	// unseen waits for those whose lock doesn't keep this one waiting.
	unseen := func() error {
		for {
			users, err := DataDirUsers(dataDir)
			if err != nil && again() {
				continue
			}
			if err != nil || len(users) == 0 {
				return err
			}
			if held, holder, _ := IsLockHeld(dataDir); held && holder != os.Getpid() {
				return nil
			}
			if !again() {
				return fmt.Errorf("%w: process %d uses it with a lock that isn't seen", ErrLockAlreadyHeld, users[0])
			}
		}
	}
	// Before the lock, as that writes to its file, and after it for good.
	err := unseen()
	var lock *InstanceLock
	if err == nil {
		tries := 1 + int(max(0, time.Until(deadline))/DefaultLockRetryInterval)
		lock, err = AcquireLockWithRetry(dataDir, tries, DefaultLockRetryInterval)
	}
	if err == nil {
		err = unseen()
	}
	if err != nil {
		_ = ln.Close()
		_ = lock.Unlock()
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
