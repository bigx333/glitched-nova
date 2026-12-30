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

var oldNovadStopTimeout = 15 * time.Second // novad gives its own shutdown 10

const (
	askNovadTimeout = 3 * time.Second
	novadStartTime  = 5 * time.Minute // for example, to update its database
)

// takeOver decides what happens to the novad that already runs for dataDir when
// a hub sets up its sandbox again. One of this version that takes the hub's
// token, or that is still starting with it, is kept: takeOver returns its
// process ID, and this novad must not start. Any other one is stopped, and the
// token in newTokenFile becomes that of tokenFile.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string) (kept int, err error) {
	defer os.Remove(newTokenFile)
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return 0, fmt.Errorf("read the new remote token: %w", err)
	}
	// One at a time, from the decision until the token is in place.
	lock, err := lifecycle.AcquireLockWithRetry(filepath.Dir(newTokenFile), int((oldNovadStopTimeout+askNovadTimeout)/lifecycle.DefaultLockRetryInterval), lifecycle.DefaultLockRetryInterval)
	if err != nil {
		return 0, fmt.Errorf("wait for another start of novad: %w", err)
	}
	defer lock.Unlock()

	old, err := novadsOf(dataDir)
	if err != nil {
		return 0, err
	}
	for _, pid := range old {
		if runsThisVersion(pid) {
			if takes, answered := askNovad(ctx, listenAddr, token); takes || !answered && startsWith(tokenFile, token) {
				return pid, nil
			}
		}
	}
	for _, pid := range old {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return 0, fmt.Errorf("stop the old novad (pid %d): %w", pid, err)
		}
	}
	deadline := time.Now().Add(oldNovadStopTimeout)
	for _, pid := range old {
		for isNovadOf(pid, dataDir) {
			if time.Now().After(deadline) {
				return 0, fmt.Errorf("the old novad (pid %d) did not stop within %v, so no new one was started", pid, oldNovadStopTimeout)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return 0, os.Rename(newTokenFile, tokenFile)
}

// startsWith reports whether a novad was started with that token a short time
// ago. The file is as old as the start.
func startsWith(tokenFile, token string) bool {
	info, err := os.Stat(tokenFile)
	active, _ := lifecycle.ReadToken(tokenFile)
	return err == nil && time.Since(info.ModTime()) < novadStartTime && active == token
}

// askNovad asks the novad at listenAddr for a ticket, from inside the machine
// and without a proxy: only novad itself can refuse the token then.
func askNovad(ctx context.Context, listenAddr, token string) (takes, answered bool) {
	_, port, _ := net.SplitHostPort(listenAddr)
	ctx, cancel := context.WithTimeout(ctx, askNovadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/api/ws-ticket", nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return false, false
	}
	resp.Body.Close()
	takes = resp.StatusCode == http.StatusOK
	return takes, takes || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
}

// novadsOf returns the process IDs of the other novads that serve dataDir.
func novadsOf(dataDir string) (pids []int, err error) {
	entries, err := os.ReadDir("/proc")
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid != os.Getpid() && isNovadOf(pid, dataDir) {
			pids = append(pids, pid)
		}
	}
	return pids, err
}

// isNovadOf reads the arguments as novad does. A process that has ended, but
// that nobody has waited for, has none.
func isNovadOf(pid int, dataDir string) bool {
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)) // ends in " (deleted)" after an update
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")[1:]
	if !strings.HasPrefix(filepath.Base(exe), "novad") || len(args) == 0 {
		return false
	}
	if args[0] == "daemon" {
		args = args[1:]
	}
	df, err := parseDaemonFlags(args, io.Discard, io.Discard)
	return err == nil && df.dataDir != "" && filepath.Clean(df.dataDir) == filepath.Clean(dataDir)
}

func runsThisVersion(pid int) bool {
	mine, err1 := os.Stat("/proc/self/exe")
	other, err2 := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	return err1 == nil && err2 == nil && os.SameFile(mine, other)
}
