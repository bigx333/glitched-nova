package lifecycle

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func newHelperManager(t *testing.T, dataDir string, env ...string) *DaemonManager {
	t.Helper()
	paths, err := ResolvePaths(PathConfig{Mode: ModeDev, HomeDir: filepath.Dir(dataDir), DataDir: dataDir, EphemeralPort: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewDaemonManager(ManagerOptions{
		Paths:      paths,
		BinaryPath: os.Args[0],
		ArgsBuilder: func(p Paths) []string {
			return []string{"-test.run=^TestHelperProcess$", "--", "daemon", "--data-dir", p.DataDir}
		},
		Env:          append([]string{"NOVA_LIFECYCLE_HELPER=serve"}, env...),
		SpawnSpacing: 10 * time.Millisecond,
		PollInterval: 10 * time.Millisecond,
		ReadyTimeout: 10 * time.Second,
		StopGrace:    300 * time.Millisecond,
		StopWait:     10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return mgr
}

// The PID in an old daemon.json may be another program's by now.
func TestStopLeavesOtherProgramsAlone(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = other.Wait(); close(ended) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-ended })

	if err := WriteDaemonInfo(dataDir, DaemonInfo{DaemonInfo: protocol.DaemonInfo{PID: other.Process.Pid}, Port: 1}); err != nil {
		t.Fatal(err)
	}
	mgr := newHelperManager(t, dataDir)
	if err := mgr.Stop(t.Context()); err != nil {
		t.Fatalf("Stop without a daemon: %v", err)
	}
	// The same number in a lock file that somebody else holds.
	lock, err := AcquireLock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	if err := writeLockPID(lock.file, other.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Stop(t.Context()); err == nil {
		t.Fatal("Stop took a process that doesn't hold the lock for the daemon")
	}
	select {
	case <-ended:
		t.Fatal("Stop ended a program that is not the daemon")
	case <-time.After(200 * time.Millisecond):
	}
}

// A daemon that agreed to stop gets the time it needs.
func TestStopLetsAnOrderlyShutdownFinish(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	mgr := newHelperManager(t, dataDir, "NOVA_HELPER_SLOW=1500ms")
	if _, err := mgr.EnsureRunning(t.Context()); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := mgr.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took < time.Second {
		t.Fatalf("the daemon was ended after %s, in the middle of its shutdown", took)
	}
	if _, err := os.Stat(filepath.Join(dataDir, InfoFileName)); !os.IsNotExist(err) {
		t.Fatalf("the shutdown didn't get to its end: daemon.json is still there (%v)", err)
	}
}

// The daemon outlives the app that started it, and must survive its first line
// to stderr after that.
func TestDaemonSurvivesItsStarter(t *testing.T) {
	if dir := os.Getenv("NOVA_STARTER_DIR"); dir != "" {
		if _, err := newHelperManager(t, dir).EnsureRunning(context.Background()); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	starter := exec.Command(os.Args[0], "-test.run=^TestDaemonSurvivesItsStarter$")
	starter.Env = append(os.Environ(), "NOVA_STARTER_DIR="+dataDir)
	if out, err := starter.CombinedOutput(); err != nil {
		t.Fatalf("starter: %v\n%s", err, out)
	}
	mgr := newHelperManager(t, dataDir)
	t.Cleanup(func() { _ = mgr.Stop(context.Background()) })
	info, err := ReadDaemonInfo(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		resp, err := http.Get(info.HTTPURL + "/complain")
		if err != nil {
			t.Fatalf("the daemon died of its own message: %v", err)
		}
		_ = resp.Body.Close()
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, StderrFileName))
	if err != nil || !strings.Contains(string(raw), "late complaint") {
		t.Fatalf("stderr file: %q, %v", raw, err)
	}
}

// A daemon that crashed leaves its daemon.json behind.
func TestBootstrapStartsADaemonAfterACrash(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	mgr := newHelperManager(t, dataDir)
	first, err := mgr.EnsureRunning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Stop(context.Background()) })
	proc, _ := os.FindProcess(first.PID)
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	mgr.reapWG.Wait()
	boot, err := mgr.Bootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if boot.Daemon.PID == first.PID {
		t.Fatal("Bootstrap gave the address of the daemon that crashed")
	}
}

func TestHostIDThatCannotBeReadIsKept(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read everything")
	}
	dir := t.TempDir()
	id, err := EnsureHostID(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, HostIDFileName)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := EnsureHostID(dir); err == nil {
		t.Fatalf("took %q for the ID of a host whose file can't be read", got)
	}
	_ = os.Chmod(path, 0o600)
	if got, err := EnsureHostID(dir); err != nil || got != id {
		t.Fatalf("EnsureHostID = %q, %v; want %q", got, err, id)
	}
}
