package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
)

// The hub waits for the result longer than for all three.
var (
	otherStartTimeout   = 20 * time.Second
	askNovadTimeout     = 10 * time.Second
	oldNovadStopTimeout = 15 * time.Second // novad gives its own shutdown 10
)

// takeOverAndServe tells the hub how it went: "kept", "replaced" or "failed: "
// and why. Until this novad listens, the lock makes other starts wait.
func takeOverAndServe(df daemonFlags, stdout, stderr io.Writer) error {
	reported := false
	report := func(result string) {
		reported = true
		_ = os.Remove(df.newTokenFile)
		_ = lifecycle.WriteFileAtomic(df.newTokenFile+".result", []byte(result), 0o600) // None is a failure for the hub.
	}
	kept, lock, err := takeOver(context.Background(), df.dataDir, df.listen, df.newTokenFile, df.remoteTokenFile)
	defer lock.Unlock()
	if kept {
		report("kept")
		return nil
	}
	if err == nil {
		if log, ok := stdout.(*os.File); ok {
			_ = log.Truncate(0) // The log is that of one run.
		}
		err = serve(df, stdout, stderr, func() { report("replaced"); _ = lock.Unlock() })
	}
	if err != nil && !reported {
		report("failed: " + err.Error())
	}
	return err
}

// takeOver decides what happens to the novad that already runs for dataDir when
// a hub sets up its sandbox again. One of this version that takes the hub's
// token is kept, and this novad must not start. One that refuses it, or is of
// another version, is stopped, and then the token in newTokenFile becomes that
// of tokenFile. If its answer isn't clear, nothing changes: it may be busy with
// the user's work.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string) (kept bool, lock *lifecycle.InstanceLock, err error) {
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return false, nil, fmt.Errorf("read the new remote token: %w", err)
	}
	lock, err = lockWithin(otherStartTimeout, filepath.Dir(newTokenFile))
	if err != nil {
		return false, nil, fmt.Errorf("Nova on this sandbox is still starting. Try again later, or stop and start the sandbox if that doesn't help: %w", err)
	}
	old, err := novadsOf(dataDir)
	if err != nil {
		return false, lock, fmt.Errorf("look for a running novad: %w", err)
	}
	for _, p := range old {
		if !runsThisVersion(p.Pid) {
			continue
		}
		status := 0
		// Another program could answer at an address that isn't this novad's.
		if df, _ := isNovadOf(p.Pid, dataDir); answersAt(df.listen, portOf(listenAddr)) {
			status = askNovad(ctx, listenAddr, token)
		}
		if status == http.StatusOK {
			return true, lock, nil
		} else if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return false, lock, errors.New("Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it.")
		}
	}
	for _, p := range old {
		// p is the process that was found, not a later one with the same ID.
		// Only where Linux has no pidfds, that could change after this check.
		if _, ok := isNovadOf(p.Pid, dataDir); ok {
			_ = p.Signal(syscall.SIGTERM) // If that fails, the lock isn't released.
		}
	}
	data, err := lockWithin(oldNovadStopTimeout, dataDir)
	if err != nil {
		return false, lock, fmt.Errorf("the old novad did not stop within %v, so no new one was started: %w", oldNovadStopTimeout, err)
	}
	defer data.Unlock() // Whoever has it next reads the new token.
	if err := lifecycle.WriteRemoteToken(tokenFile, token); err != nil {
		return false, lock, err
	}
	dir, err := os.Open(filepath.Dir(tokenFile))
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close()) // or a loss of power could bring the old token back
	}
	return false, lock, err
}

func lockWithin(d time.Duration, dir string) (*lifecycle.InstanceLock, error) {
	return lifecycle.AcquireLockWithRetry(dir, int(d/lifecycle.DefaultLockRetryInterval), lifecycle.DefaultLockRetryInterval)
}

// askNovad asks the novad at listenAddr for a ticket, from inside the machine
// and without a proxy: only novad itself can accept or refuse the token then.
// It returns the status of the answer, or 0 if there is none or no ticket.
func askNovad(ctx context.Context, listenAddr, token string) int {
	ctx, cancel := context.WithTimeout(ctx, askNovadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+portOf(listenAddr)+"/api/ws-ticket", nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var reply struct{ Ticket string }
	if resp.StatusCode == http.StatusOK && (json.NewDecoder(resp.Body).Decode(&reply) != nil || reply.Ticket == "") {
		return 0
	}
	return resp.StatusCode
}

// answersAt reports whether only a novad with that address can answer at port of
// 127.0.0.1. "[::]" often includes that address, but not everywhere.
func answersAt(listenAddr, port string) bool {
	host, _, _ := net.SplitHostPort(listenAddr)
	return portOf(listenAddr) == port && slices.Contains([]string{"127.0.0.1", "localhost", "0.0.0.0", ""}, host)
}

func portOf(listenAddr string) string {
	_, port, _ := net.SplitHostPort(listenAddr)
	return port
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
		if _, ok := isNovadOf(pid, dataDir); !ok {
			continue
		}
		p, _ := os.FindProcess(pid)
		if df, ok := isNovadOf(pid, dataDir); ok && (df.newTokenFile == "" || pid == holder) { // now it is surely p
			found = append(found, p)
		}
	}
	return found, err
}

// isNovadOf reads the arguments as novad does. A process that has ended has none.
func isNovadOf(pid int, dataDir string) (df daemonFlags, ok bool) {
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)) // ends in " (deleted)" after an update
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")[1:]
	if !strings.HasPrefix(filepath.Base(exe), "novad") || len(args) == 0 {
		return df, false
	}
	if args[0] == "daemon" {
		args = args[1:]
	}
	df, err := parseDaemonFlags(args, io.Discard, io.Discard)
	return df, err == nil && df.dataDir != "" && filepath.Clean(df.dataDir) == filepath.Clean(dataDir)
}

func runsThisVersion(pid int) bool {
	mine, _ := os.Stat("/proc/self/exe")
	other, _ := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	return os.SameFile(mine, other)
}
