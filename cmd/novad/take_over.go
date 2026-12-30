package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
)

var (
	oldNovadStopTimeout = 15 * time.Second // novad gives its own shutdown 10
	otherStartTimeout   = 20 * time.Second // the hub waits for the result longer than for all three
	askNovadTimeout     = 10 * time.Second
)

// A start that takes longer than this hangs. A long one updates the database.
const novadStartTime = 5 * time.Minute

// takeOver decides what happens to the novad that already runs for dataDir when
// a hub sets up its sandbox again. One of this version that takes the hub's
// token is kept: takeOver returns no lock, and this novad must not start. Any
// other one is stopped, and then the token in newTokenFile becomes that of
// tokenFile. The lock is to be held until this novad listens: until then,
// another start waits. The hub reads the result beside newTokenFile: "kept",
// "replaced" or "failed: " and why.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string) (lock *lifecycle.InstanceLock, err error) {
	defer func() {
		result := "replaced"
		if err != nil {
			_ = lock.Unlock()
			lock, result = nil, "failed: "+err.Error()
		} else if lock == nil {
			result = "kept"
		}
		_ = os.Remove(newTokenFile)
		_ = lifecycle.WriteFileAtomic(newTokenFile+".result", []byte(result), 0o600) // The hub takes none for a failure.
	}()
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the new remote token: %w", err)
	}
	lock, err = lockStarts(filepath.Dir(newTokenFile), dataDir)
	if err != nil {
		return nil, fmt.Errorf("another start of novad is under way: %w", err)
	}
	old, err := novadsOf(dataDir)
	if err != nil {
		return lock, fmt.Errorf("look for a running novad: %w", err)
	}
	for _, p := range old {
		if runsThisVersion(p.Pid) && askNovad(ctx, listenAddr, token) {
			return nil, lock.Unlock()
		}
	}
	for _, p := range old {
		if err := stopNovad(p, dataDir); err != nil {
			return lock, err
		}
	}
	// Also a moment after its end, the old one can still hold this lock.
	data, err := lifecycle.AcquireLock(dataDir)
	if err != nil {
		return lock, fmt.Errorf("%s is in use: %w", dataDir, err)
	}
	_ = data.Unlock()
	if err := lifecycle.WriteRemoteToken(tokenFile, token); err != nil {
		return lock, err
	}
	dir, err := os.Open(filepath.Dir(tokenFile))
	if err != nil {
		return lock, err
	}
	defer dir.Close()
	return lock, dir.Sync() // or a loss of power could bring the old token back
}

// lockStarts lets one start at a time go on. It stops one that hangs.
func lockStarts(dir, dataDir string) (*lifecycle.InstanceLock, error) {
	lock, err := lifecycle.AcquireLockWithRetry(dir, int(otherStartTimeout/lifecycle.DefaultLockRetryInterval), lifecycle.DefaultLockRetryInterval)
	if !errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		return lock, err
	}
	info, statErr := os.Stat(filepath.Join(dir, lifecycle.LockFileName)) // written when it was locked
	_, pid, _ := lifecycle.IsLockHeld(dir)
	if statErr != nil || time.Since(info.ModTime()) < novadStartTime || pid <= 1 {
		return nil, err
	}
	p, _ := os.FindProcess(pid)
	if err := stopNovad(p, dataDir); err != nil {
		return nil, err
	}
	return lifecycle.AcquireLock(dir)
}

// stopNovad signals the process that p was opened for, not a later one with the
// same ID (where Linux has pidfds), if it is a novad for dataDir.
func stopNovad(p *os.Process, dataDir string) error {
	if ok, _ := isNovadOf(p.Pid, dataDir); ok {
		_ = p.Signal(syscall.SIGTERM) // If that fails, it doesn't stop in time.
	}
	for deadline := time.Now().Add(oldNovadStopTimeout); ; time.Sleep(20 * time.Millisecond) {
		if ok, _ := isNovadOf(p.Pid, dataDir); !ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the old novad (pid %d) did not stop within %v, so no new one was started", p.Pid, oldNovadStopTimeout)
		}
	}
}

// askNovad asks the novad at listenAddr for a ticket, from inside the machine
// and without a proxy: only novad itself can accept or refuse the token then.
func askNovad(ctx context.Context, listenAddr, token string) bool {
	_, port, _ := net.SplitHostPort(listenAddr)
	ctx, cancel := context.WithTimeout(ctx, askNovadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/api/ws-ticket", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// novadsOf returns the other novads that serve dataDir, without the ones that
// wait to take over: those don't have the data directory's lock.
func novadsOf(dataDir string) (found []*os.Process, err error) {
	_, holder, _ := lifecycle.IsLockHeld(dataDir)
	entries, err := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if ok, _ := isNovadOf(pid, dataDir); !ok {
			continue
		}
		p, _ := os.FindProcess(pid)
		if ok, takesOver := isNovadOf(pid, dataDir); ok && (!takesOver || pid == holder) { // now it is surely p
			found = append(found, p)
		}
	}
	return found, err
}

// isNovadOf reads the arguments as novad does. A process that has ended, but
// that nobody has waited for, has none.
func isNovadOf(pid int, dataDir string) (ok, takesOver bool) {
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)) // ends in " (deleted)" after an update
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")[1:]
	if !strings.HasPrefix(filepath.Base(exe), "novad") || len(args) == 0 {
		return false, false
	}
	if args[0] == "daemon" {
		args = args[1:]
	}
	df, err := parseDaemonFlags(args, io.Discard, io.Discard)
	return err == nil && df.dataDir != "" && filepath.Clean(df.dataDir) == filepath.Clean(dataDir), df.newTokenFile != ""
}

func runsThisVersion(pid int) bool {
	mine, _ := os.Stat("/proc/self/exe")
	other, _ := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	return os.SameFile(mine, other)
}
