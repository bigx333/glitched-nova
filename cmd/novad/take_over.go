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
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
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
// a hub sets up its sandbox again. One of this version that uses the hub's token
// is kept, and this novad must not start. One with another token, or of another
// version, is stopped, and then the token in newTokenFile becomes that of
// tokenFile. If it isn't clear which it is, nothing changes: it may be busy with
// the user's work.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string) (kept bool, lock *lifecycle.InstanceLock, err error) {
	tokenFile = strings.TrimSpace(tokenFile) // as novad does
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return false, nil, fmt.Errorf("read the new remote token: %w", err)
	}
	lock, err = lockWithin(otherStartTimeout, filepath.Dir(newTokenFile))
	if err != nil {
		return false, nil, fmt.Errorf("Nova on this sandbox is still starting. Try again later, or stop and start the sandbox if that doesn't help: %w", err)
	}
	if kept, err = keepOrStop(ctx, dataDir, listenAddr, token, tokenFile); kept || err != nil {
		return kept, lock, err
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

// keepOrStop looks at the novad that has the lock of dataDir, if any. That one
// read its token after it had the lock, and tokenFile only changes under the
// lock, so the file says what it uses. The token is never sent to the port:
// another program could have it.
func keepOrStop(ctx context.Context, dataDir, listenAddr, token, tokenFile string) (kept bool, err error) {
	held, pid, err := lifecycle.IsLockHeld(dataDir)
	if err != nil || !held {
		return false, err
	}
	p, _ := os.FindProcess(pid)
	df, ok := daemonFlagsOf(pid) // of p, which this ID is of until p has ended
	if !ok {
		return false, fmt.Errorf("process %d uses %s, and it isn't clear what it is. Stop and start the sandbox if this goes on", pid, dataDir)
	}
	if runsThisVersion(pid) {
		if !isReady(ctx, listenAddr, pid) {
			return false, errors.New("Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it.")
		}
		active, _ := lifecycle.ReadToken(tokenFile)
		kept = active == token && readsFile(pid, df.remoteTokenFile, tokenFile)
	}
	if _, now, _ := lifecycle.IsLockHeld(dataDir); now != pid {
		return false, errors.New("Nova on this sandbox was stopped or started by something else meanwhile. Try again.")
	}
	if !kept {
		_ = p.Signal(syscall.SIGTERM) // If that fails, the lock isn't released.
	}
	return kept, nil
}

func lockWithin(d time.Duration, dir string) (*lifecycle.InstanceLock, error) {
	return lifecycle.AcquireLockWithRetry(dir, int(d/lifecycle.DefaultLockRetryInterval), lifecycle.DefaultLockRetryInterval)
}

// isReady asks the port of listenAddr, without a proxy, whether novad is ready
// there and is process pid.
func isReady(ctx context.Context, listenAddr string, pid int) bool {
	ctx, cancel := context.WithTimeout(ctx, askNovadTimeout)
	defer cancel()
	_, port, _ := net.SplitHostPort(listenAddr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var health protocol.HealthStatus
	return json.NewDecoder(resp.Body).Decode(&health) == nil && health.Ready && health.PID == pid
}

// readsFile reports whether name, as process pid was given it, is file.
func readsFile(pid int, name, file string) bool {
	if name = strings.TrimSpace(name); name != "" && !filepath.IsAbs(name) {
		name = filepath.Join(fmt.Sprintf("/proc/%d/cwd", pid), name)
	}
	its, err := os.Stat(name)
	mine, err2 := os.Stat(file)
	return err == nil && err2 == nil && os.SameFile(its, mine)
}

// daemonFlagsOf reads the arguments of a novad daemon as novad does. A process
// that has ended has none.
func daemonFlagsOf(pid int) (df daemonFlags, ok bool) {
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)) // ends in " (deleted)" after an update
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")[1:]
	if len(args) > 0 && args[0] == "daemon" {
		args = args[1:]
	} else if len(args) == 0 || !strings.HasPrefix(args[0], "-") {
		return df, false
	}
	df, err := parseDaemonFlags(args, io.Discard, io.Discard)
	return df, err == nil && strings.HasPrefix(filepath.Base(exe), "novad")
}

func runsThisVersion(pid int) bool {
	mine, _ := os.Stat("/proc/self/exe")
	other, _ := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	return os.SameFile(mine, other)
}
