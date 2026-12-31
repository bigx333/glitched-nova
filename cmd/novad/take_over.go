package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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
func takeOverAndServe(df daemonFlags, paths lifecycle.Paths, stdout, stderr io.Writer) error {
	reported := false
	report := func(result string) {
		reported = true
		_ = os.Remove(df.newTokenFile)
		_ = lifecycle.WriteFileAtomic(df.newTokenFile+".result", []byte(result), 0o600) // None is a failure for the hub.
	}
	claim, lock, err := takeOver(context.Background(), paths.DataDir, listenAddrOf(df, paths), df.newTokenFile, df.remoteTokenFile)
	defer lock.Unlock()
	if err == nil && claim == nil {
		report("kept")
		return nil
	}
	if err == nil {
		if log, ok := stdout.(*os.File); ok {
			_ = log.Truncate(0) // The log is that of one run.
		}
		err = serve(df, paths, claim, stdout, stderr, func() { report("replaced"); _ = lock.Unlock() })
	}
	if err != nil && !reported {
		report("failed: " + err.Error())
	}
	return err
}

// takeOver decides what happens to the novad that already runs for dataDir when
// a hub sets up its sandbox again. One of this version that uses the hub's token
// is kept: then there is no claim, and this novad must not start. One with
// another token, or of another version, is stopped, and then the token in
// newTokenFile becomes that of tokenFile. If it isn't clear which it is, nothing
// changes: it may be busy with the user's work.
//
// The lock of dataDir doesn't tell whether one runs: Boat gives a sandbox its
// files anew some time after it woke, and then a novad from before holds the lock
// of a file that no other process sees. See lifecycle.DataDirUsers.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string) (claim *lifecycle.Claim, lock *lifecycle.InstanceLock, err error) {
	tokenFile = strings.TrimSpace(tokenFile) // as novad does
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read the new remote token: %w", err)
	}
	lock, err = lockWithin(otherStartTimeout, filepath.Dir(newTokenFile))
	if err != nil {
		return nil, nil, fmt.Errorf("Nova on this sandbox is still starting. Try again later, or stop and start the sandbox if that doesn't help: %w", err)
	}
	claim, err = lifecycle.ClaimDataDir(ctx, dataDir, listenAddr, false, 0)
	if errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		limit := oldNovadStopTimeout // Without its port, it is ending already.
		if errors.Is(err, syscall.EADDRINUSE) {
			limit = 0
			var kept bool
			if kept, err = keepOrStop(ctx, dataDir, listenAddr, token, tokenFile); kept || err != nil {
				return nil, lock, err
			}
		}
		if claim, err = lifecycle.ClaimDataDir(ctx, dataDir, listenAddr, false, limit); err != nil {
			err = fmt.Errorf("the old novad did not stop within %v, so no new one was started: %w", oldNovadStopTimeout, err)
		}
	}
	if err != nil {
		return nil, lock, err
	}
	if err = lifecycle.WriteRemoteToken(tokenFile, token); err == nil {
		if dir, derr := os.Open(filepath.Dir(tokenFile)); derr == nil {
			err = errors.Join(dir.Sync(), dir.Close()) // or a loss of power could bring the old token back
		} else {
			err = derr
		}
	}
	if err != nil {
		claim.Release()
		return nil, lock, err
	}
	return claim, lock, nil
}

// keepOrStop looks at the novad that uses dataDir while the port of listenAddr is
// taken. That one read its token once it had dataDir, and nothing but a take-over
// writes tokenFile, with dataDir. So the file says what the novad uses, as long as
// it can be read. The token is never sent to the port: another program could have
// it.
func keepOrStop(ctx context.Context, dataDir, listenAddr, token, tokenFile string) (kept bool, err error) {
	users, err := lifecycle.DataDirUsers(dataDir)
	if err != nil {
		return false, err
	}
	if len(users) != 1 {
		return false, fmt.Errorf("processes %v use %s, and it isn't clear which one is Nova. Stop and start the sandbox if this goes on", users, dataDir)
	}
	pid := users[0]
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, err
	}
	defer p.Release()
	df, ok := daemonFlagsOf(pid) // of p, which this ID is of until p has ended
	if !ok {
		return false, fmt.Errorf("process %d uses %s, and it isn't clear what it is. Stop and start the sandbox if this goes on", pid, dataDir)
	}
	same, err := runsThisVersion(ctx, pid, listenAddr)
	if err != nil {
		return false, fmt.Errorf("it isn't clear which version of Nova process %d is: %w. Stop and start the sandbox if this goes on", pid, err)
	}
	if same {
		if health, ok := lifecycle.AskHealth(ctx, listenAddr, askNovadTimeout); !ok || !health.Ready || health.PID != pid {
			return false, errors.New("Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it.")
		}
		active, err := "", error(nil)
		if kept, err = readsFile(pid, df.remoteTokenFile, tokenFile); kept {
			active, err = lifecycle.ReadToken(tokenFile)
		}
		if err != nil {
			return false, fmt.Errorf("it isn't clear which token Nova on this sandbox uses: %w. Stop and start the sandbox if this goes on", err)
		}
		kept = kept && active == token && !tokensReplaced(dataDir, tokenFile)
	}
	if users, err := lifecycle.DataDirUsers(dataDir); err != nil || !slices.Equal(users, []int{pid}) {
		return false, errors.New("Nova on this sandbox was stopped or started by something else meanwhile. Try again.")
	}
	if kept {
		return true, nil
	}
	// It is a novad, and the one that uses dataDir. It has to have the port too.
	if _, ok := daemonFlagsOf(pid); !ok || !listensOn(pid, listenAddr) {
		return false, fmt.Errorf("process %d uses %s, but another program has %s. Stop and start the sandbox if this goes on", pid, dataDir, listenAddr)
	}
	if err := p.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return false, fmt.Errorf("stop the old novad: %w", err)
	}
	// If it doesn't end, it still uses dataDir, and the caller finds that.
	for deadline := time.Now().Add(oldNovadStopTimeout); running(p) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	return false, nil
}

// running reports whether p hasn't ended, with all its files closed. One that has
// can stay in the list of processes as a zombie, if nothing collects it.
func running(p *os.Process) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.Pid))
	_, state, _ := strings.Cut(string(stat[bytes.LastIndexByte(stat, ')')+1:]), " ")
	return err == nil && !strings.HasPrefix(state, "Z") && !strings.HasPrefix(state, "X") && p.Signal(syscall.Signal(0)) == nil
}

// tokensReplaced reports whether a start after that of the running novad wrote
// the tokens in dataDir, and then failed. Before a start had its port first, that
// happened, and the running one doesn't take the tokens for agents since then. A
// novad writes daemon.json last.
func tokensReplaced(dataDir, tokenFile string) bool {
	token, err := os.Stat(tokenFile)
	info, infoErr := os.Stat(filepath.Join(dataDir, lifecycle.InfoFileName))
	return err == nil && infoErr == nil && token.ModTime().After(info.ModTime())
}

func lockWithin(d time.Duration, dir string) (*lifecycle.InstanceLock, error) {
	return lifecycle.AcquireLockWithRetry(dir, int(d/lifecycle.DefaultLockRetryInterval), lifecycle.DefaultLockRetryInterval)
}

// readsFile reports whether name, as process pid was given it, is file. One
// that doesn't exist isn't.
func readsFile(pid int, name, file string) (bool, error) {
	if name = strings.TrimSpace(name); name != "" && !filepath.IsAbs(name) {
		name = filepath.Join(fmt.Sprintf("/proc/%d/cwd", pid), name)
	}
	its, err := os.Stat(name)
	if err == nil {
		var mine os.FileInfo
		if mine, err = os.Stat(file); err == nil {
			return os.SameFile(its, mine), nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return false, err
}

// daemonFlagsOf reads the arguments of a novad daemon as novad does. A process
// that has ended has none.
func daemonFlagsOf(pid int) (df daemonFlags, ok bool) {
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")[1:]
	if len(args) > 0 && args[0] == "daemon" {
		args = args[1:]
	} else if len(args) == 0 || !strings.HasPrefix(args[0], "-") {
		return df, false
	}
	df, err := parseDaemonFlags(args, io.Discard, io.Discard)
	return df, err == nil && lifecycle.ProgramName(pid) == "novad"
}

// programOf is what pid runs, also after its file was replaced or deleted.
var programOf = func(pid int) string { return fmt.Sprintf("/proc/%d/exe", pid) }

// runsThisVersion compares what the files hold: the same version can have been
// installed again since pid started. What it runs can still be read then, unless
// the sandbox got its files anew. Then the novad itself has to say what it is.
func runsThisVersion(ctx context.Context, pid int, listenAddr string) (bool, error) {
	mine, size, err := hashFile("/proc/self/exe", -1)
	if err != nil {
		return false, err
	}
	other, _, err := hashFile(programOf(pid), size)
	if err != nil {
		if health, ok := lifecycle.AskHealth(ctx, listenAddr, askNovadTimeout); ok && health.PID == pid && health.BuildID != "" {
			return health.BuildID == lifecycle.ExecutableBuildID(buildID), nil
		}
	}
	return err == nil && mine == other, err
}

// hashFile returns no hash for a file that hasn't the wanted size, if one is.
func hashFile(name string, want int64) (hash string, size int64, err error) {
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || want >= 0 && info.Size() != want {
		return "", 0, err
	}
	h := sha256.New()
	size, err = io.Copy(h, f)
	return string(h.Sum(nil)), size, err
}
