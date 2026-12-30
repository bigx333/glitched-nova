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
	_, port, _ := net.SplitHostPort(listenAddr)
	for _, p := range old {
		if !runsThisVersion(p.Pid) {
			continue
		}
		status := askNovad(ctx, port, token, func() bool {
			ours := listensAt(p.Pid, port)
			_, ok := isNovadOf(p.Pid, dataDir) // now it was surely p
			return ours && ok
		})
		if status == http.StatusOK {
			return true, lock, nil
		} else if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return false, lock, errors.New("Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it.")
		}
	}
	for _, p := range old {
		// Without pidfds, another process could have this ID after the check.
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

// askNovad asks the novad at port for a ticket, without a proxy. It returns the
// status of the answer, or 0 if there is none or no ticket. The token is only
// sent if listens says before and after connecting that novad has the port:
// another program can have it while novad starts.
func askNovad(ctx context.Context, port, token string, listens func() bool) int {
	ctx, cancel := context.WithTimeout(ctx, askNovadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/api/ws-ticket", nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !listens() {
			return nil, errors.New("novad doesn't listen there")
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil && !listens() {
			_ = conn.Close()
			return nil, errors.New("novad no longer listens there")
		}
		return conn, err
	}
	resp, err := (&http.Transport{DisableKeepAlives: true, DialContext: dial}).RoundTrip(req)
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

// listensAt reports whether the one listener that 127.0.0.1:port can reach is a
// socket of pid.
func listensAt(pid int, port string) bool {
	n, _ := strconv.Atoi(port)
	reached := []string{"0100007F", "00000000", strings.Repeat("0", 32), "0000000000000000FFFF00000100007F"}
	var inodes []string
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		raw, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			return false
		}
		for line := range strings.Lines(string(raw)) {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" { // listens
				continue
			}
			if addr, ok := strings.CutSuffix(f[1], fmt.Sprintf(":%04X", n)); ok && slices.Contains(reached, addr) {
				inodes = append(inodes, f[9])
			}
		}
	}
	fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
	return len(inodes) == 1 && slices.ContainsFunc(fds, func(fd string) bool {
		file, _ := os.Readlink(fd)
		return file == "socket:["+inodes[0]+"]"
	})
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
	if held, pid, _ := lifecycle.IsLockHeld(dataDir); held && !slices.ContainsFunc(found, func(p *os.Process) bool { return p.Pid == pid }) {
		return nil, fmt.Errorf("process %d uses %s, and it isn't clear what it is. Stop and start the sandbox if this goes on", pid, dataDir)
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
