package main

import (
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

// The hub waits for the result longer than for all of them.
var (
	otherStartTimeout   = 20 * time.Second
	askNovadTimeout     = 10 * time.Second
	oldNovadStopTimeout = 15 * time.Second // novad gives its own shutdown 10
	hungNovadPatience   = 25 * time.Second // One that only hangs for a while isn't ended.
	killedNovadTimeout  = 5 * time.Second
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
	claim, lock, err := takeOver(context.Background(), paths.DataDir, listenAddrOf(df, paths), df.newTokenFile, df.remoteTokenFile, df.endHung)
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
// changes: it may be busy with the user's work. With endHung, the user has stopped
// the sandbox before, so one that doesn't answer is stopped too, and killed if it
// doesn't end.
//
// The lock of dataDir doesn't tell whether one runs: Boat gives a sandbox its
// files anew some time after it woke, and then a novad from before holds the lock
// of a file that no other process sees. See lifecycle.DataDirUsers.
func takeOver(ctx context.Context, dataDir, listenAddr, newTokenFile, tokenFile string, endHung bool) (claim *lifecycle.Claim, lock *lifecycle.InstanceLock, err error) {
	tokenFile = strings.TrimSpace(tokenFile) // as novad does
	token, err := lifecycle.ReadToken(newTokenFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read the new remote token: %w", err)
	}
	lock, err = lockWithin(otherStartTimeout, filepath.Dir(newTokenFile))
	if err != nil {
		return nil, nil, fmt.Errorf("Nova on this sandbox is still starting. Try again later, or %s if that doesn't help: %w", nextStep(endHung), err)
	}
	claim, err = lifecycle.ClaimDataDir(ctx, dataDir, listenAddr, false, 0)
	if errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		limit := oldNovadStopTimeout // Without its port, it is ending already.
		if errors.Is(err, syscall.EADDRINUSE) {
			limit = 0
			var kept bool
			if kept, err = keepOrStop(ctx, dataDir, listenAddr, token, tokenFile, endHung); kept || err != nil {
				return nil, lock, err
			}
		}
		claim, err = lifecycle.ClaimDataDir(ctx, dataDir, listenAddr, false, limit)
		if endHung && errors.Is(err, lifecycle.ErrLockAlreadyHeld) && !errors.Is(err, syscall.EADDRINUSE) {
			if err = killEnding(dataDir); err == nil {
				claim, err = lifecycle.ClaimDataDir(ctx, dataDir, listenAddr, false, killedNovadTimeout)
			}
		}
		if err != nil {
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
func keepOrStop(ctx context.Context, dataDir, listenAddr, token, tokenFile string, endHung bool) (kept bool, err error) {
	advice := "If this goes on, " + nextStep(endHung)
	users, err := lifecycle.DataDirUsers(dataDir)
	if err != nil {
		return false, err
	}
	if len(users) != 1 {
		return false, fmt.Errorf("processes %v use %s, and it isn't clear which one is Nova. %s", users, dataDir, advice)
	}
	pid := users[0]
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, err
	}
	defer p.Release()
	df, ok := daemonFlagsOf(pid) // of p, which this ID is of until p has ended
	if !ok {
		return false, fmt.Errorf("process %d uses %s, and it isn't clear what it is. %s", pid, dataDir, advice)
	}
	same, err := runsThisVersion(ctx, pid, listenAddr)
	if err != nil && !endHung {
		return false, fmt.Errorf("it isn't clear which version of Nova process %d is: %w. %s", pid, err, advice)
	}
	if same {
		answers := answersWithin(ctx, pid, listenAddr, endHung)
		if !answers && !endHung {
			return false, errors.New("Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it.")
		}
		active, err := "", error(nil)
		if kept, err = readsFile(pid, df.remoteTokenFile, tokenFile); kept {
			active, err = lifecycle.ReadToken(tokenFile)
		}
		if err != nil && answers {
			return false, fmt.Errorf("it isn't clear which token Nova on this sandbox uses: %w. %s", err, advice)
		}
		kept = kept && answers && active == token && !tokensReplaced(dataDir, tokenFile)
	}
	if users, err := lifecycle.DataDirUsers(dataDir); err != nil || !slices.Equal(users, []int{pid}) {
		return false, errors.New("Nova on this sandbox was stopped or started by something else meanwhile. Try again.")
	}
	if kept {
		return true, nil
	}
	// It is a novad, and the one that uses dataDir. It has to have the port too.
	if _, ok := daemonFlagsOf(pid); !ok || !listensOn(pid, listenAddr) {
		return false, fmt.Errorf("process %d uses %s, but another program has %s. %s", pid, dataDir, listenAddr, advice)
	}
	if err := p.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return false, fmt.Errorf("stop the old novad: %w", err)
	}
	if endedWithin(oldNovadStopTimeout, pid) {
		return false, nil
	}
	if !endHung {
		return false, fmt.Errorf("the old novad did not stop within %v, so no new one was started: process %d still runs", oldNovadStopTimeout, pid)
	}
	return false, kill(p)
}

// killEnding kills the novad that uses dataDir. It has given up its port to end, but
// hangs.
func killEnding(dataDir string) error {
	users, err := lifecycle.DataDirUsers(dataDir)
	if err != nil {
		return err
	} else if len(users) != 1 {
		return fmt.Errorf("processes %v use %s, and it isn't clear which one is Nova. If this goes on, %s", users, dataDir, nextStep(true))
	}
	p, err := os.FindProcess(users[0])
	if err != nil {
		return err
	}
	defer p.Release()
	_, ok := daemonFlagsOf(p.Pid)
	if again, err := lifecycle.DataDirUsers(dataDir); !ok || err != nil || !slices.Equal(again, users) {
		return fmt.Errorf("process %d uses %s, and it isn't clear what it is. If this goes on, %s", p.Pid, dataDir, nextStep(true))
	}
	return kill(p)
}

func kill(p *os.Process) error {
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("end the old novad: %w", err)
	}
	if !endedWithin(killedNovadTimeout, p.Pid) {
		return fmt.Errorf("Nova on this sandbox hangs, and process %d can't be ended. To go on, %s", p.Pid, nextStep(true))
	}
	return nil
}

func endedWithin(limit time.Duration, pid int) bool {
	for deadline := time.Now().Add(limit); !lifecycle.HasEnded(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// answersWithin reports whether the novad pid is ready. With patient, it has some
// time to get there.
func answersWithin(ctx context.Context, pid int, listenAddr string, patient bool) bool {
	deadline := time.Now().Add(hungNovadPatience)
	for {
		health, ok := lifecycle.AskHealth(ctx, listenAddr, askNovadTimeout)
		if ok && health.Ready && health.PID == pid {
			return true
		}
		if !patient || lifecycle.HasEnded(pid) || time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nextStep is what the user can do, and hasn't just done.
func nextStep(stoppedBefore bool) string {
	if stoppedBefore {
		return "restart the machine itself, for example with \"sudo reboot\" in a terminal there"
	}
	return "stop and start the sandbox"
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
