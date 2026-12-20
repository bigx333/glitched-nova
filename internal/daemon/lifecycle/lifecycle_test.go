package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

func TestResolvePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv(EnvDataDir, "")
	t.Setenv(EnvAllowProdInDev, "")

	// Verify default port constants avoid legacy port 27480.
	if DefaultProdPort != 28480 || DefaultDevPort != 28481 {
		t.Fatalf("unexpected default ports: prod=%d dev=%d, want 28480/28481", DefaultProdPort, DefaultDevPort)
	}

	// Prod default
	prod, err := ResolvePaths(PathConfig{Mode: ModeProd, HomeDir: home})
	if err != nil {
		t.Fatalf("ResolvePaths prod failed: %v", err)
	}
	if prod.Port != DefaultProdPort {
		t.Fatalf("expected prod port %d, got %d", DefaultProdPort, prod.Port)
	}
	if filepath.Base(prod.DataDir) != DefaultProdDirName {
		t.Fatalf("expected prod dir %s, got %s", DefaultProdDirName, prod.DataDir)
	}

	// Dev default
	dev, err := ResolvePaths(PathConfig{Mode: ModeDev, HomeDir: home})
	if err != nil {
		t.Fatalf("ResolvePaths dev failed: %v", err)
	}
	if dev.Port != DefaultDevPort {
		t.Fatalf("expected dev port %d, got %d", DefaultDevPort, dev.Port)
	}
	if filepath.Base(dev.DataDir) != DefaultDevDirName {
		t.Fatalf("expected dev dir %s, got %s", DefaultDevDirName, dev.DataDir)
	}

	// NOVA_DATA_DIR override
	customDir := filepath.Join(home, "custom-nova")
	t.Setenv(EnvDataDir, customDir)
	overridden, err := ResolvePaths(PathConfig{Mode: ModeDev, HomeDir: home})
	if err != nil {
		t.Fatalf("ResolvePaths env override failed: %v", err)
	}
	if filepath.Base(overridden.DataDir) != "custom-nova" {
		t.Fatalf("expected custom-nova dataDir, got %s", overridden.DataDir)
	}
	t.Setenv(EnvDataDir, "")

	// Refuse dev mode against prod dir
	if _, err := ResolvePaths(PathConfig{
		Mode:    ModeDev,
		HomeDir: home,
		DataDir: prod.DataDir,
	}); !errors.Is(err, ErrDevProdDirConflict) {
		t.Fatalf("expected ErrDevProdDirConflict for dev+prodDir, got %v", err)
	}

	// Refuse dev mode against prod port
	if _, err := ResolvePaths(PathConfig{
		Mode:    ModeDev,
		HomeDir: home,
		Port:    DefaultProdPort,
	}); !errors.Is(err, ErrDevProdDirConflict) {
		t.Fatalf("expected ErrDevProdDirConflict for dev+prodPort, got %v", err)
	}

	// Explicit override permits dev against prod dir/port
	allowed, err := ResolvePaths(PathConfig{
		Mode:           ModeDev,
		HomeDir:        home,
		DataDir:        prod.DataDir,
		Port:           DefaultProdPort,
		AllowProdInDev: true,
	})
	if err != nil {
		t.Fatalf("expected AllowProdInDev to succeed, got %v", err)
	}
	if allowed.Port != DefaultProdPort || allowed.DataDir != prod.DataDir {
		t.Fatalf("unexpected allowed paths: %+v", allowed)
	}
}

func TestInstanceLockContentionAndProbe(t *testing.T) {
	dir := t.TempDir()

	held, pid, err := IsLockHeld(dir)
	if err != nil {
		t.Fatalf("IsLockHeld on empty dir failed: %v", err)
	}
	if held || pid != 0 {
		t.Fatalf("expected unlocked on empty dir, got held=%v pid=%d", held, pid)
	}

	lock1, err := AcquireLockWithRetry(dir, 3, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("AcquireLock failed: %v", err)
	}
	defer lock1.Unlock()

	if lock1.PID() != os.Getpid() {
		t.Fatalf("expected lock PID %d, got %d", os.Getpid(), lock1.PID())
	}

	held, pid, err = IsLockHeld(dir)
	if err != nil {
		t.Fatalf("IsLockHeld while held failed: %v", err)
	}
	if !held || pid != os.Getpid() {
		t.Fatalf("expected held=true pid=%d, got held=%v pid=%d", os.Getpid(), held, pid)
	}

	// Second acquisition must fail with ErrLockAlreadyHeld.
	if lock2, err := AcquireLockWithRetry(dir, 3, 5*time.Millisecond); !errors.Is(err, ErrLockAlreadyHeld) {
		if lock2 != nil {
			_ = lock2.Unlock()
		}
		t.Fatalf("expected ErrLockAlreadyHeld, got %v", err)
	}

	// Verify retry acquires once the first lock releases during the retry window.
	go func() {
		time.Sleep(35 * time.Millisecond)
		_ = lock1.Unlock()
	}()
	lock2, err := AcquireLockWithRetry(dir, 20, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("expected AcquireLockWithRetry to succeed after release: %v", err)
	}

	if err := lock2.Unlock(); err != nil {
		t.Fatalf("Unlock failed: %v", err)
	}
	// Idempotent second unlock.
	if err := lock2.Unlock(); err != nil {
		t.Fatalf("second Unlock failed: %v", err)
	}

	held, _, err = IsLockHeld(dir)
	if err != nil {
		t.Fatalf("IsLockHeld after unlock failed: %v", err)
	}
	if held {
		t.Fatalf("expected held=false after unlock")
	}
}

func TestTokensAtomic0600AndConstantTimeValidate(t *testing.T) {
	dir := t.TempDir()

	pair, err := RotateTokens(dir)
	if err != nil {
		t.Fatalf("RotateTokens failed: %v", err)
	}
	if len(pair.Full) != TokenByteLen*2 || len(pair.Agent) != TokenByteLen*2 {
		t.Fatalf("unexpected token lengths: full=%d agent=%d", len(pair.Full), len(pair.Agent))
	}
	if pair.Full == pair.Agent {
		t.Fatalf("full and agent tokens must differ")
	}

	// Check 0600 permissions and no leftover temp files.
	for _, name := range []string{TokenFileName, AgentTokenFileName} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
			t.Fatalf("expected %s mode 0600, got %04o", name, perm)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected exactly 2 token files (no temp leftovers), got %d", len(entries))
	}

	readPair, err := ReadTokens(dir)
	if err != nil {
		t.Fatalf("ReadTokens failed: %v", err)
	}
	if readPair != pair {
		t.Fatalf("ReadTokens mismatch: got %+v, want %+v", readPair, pair)
	}

	// Constant-time validation checks.
	if !ValidateBearer(pair.Full, pair.Full) {
		t.Fatalf("expected raw full token to validate")
	}
	if !ValidateBearer("Bearer "+pair.Full, pair.Full) {
		t.Fatalf("expected Bearer header to validate")
	}
	if !ValidateBearer("bearer "+pair.Full, pair.Full) {
		t.Fatalf("expected case-insensitive bearer header to validate")
	}
	if ValidateBearer("Basic "+pair.Full, pair.Full) {
		t.Fatalf("Basic auth scheme must not validate")
	}
	if ValidateBearer("Bearer wrong", pair.Full) || ValidateBearer("", pair.Full) || ValidateBearer(pair.Full, "") {
		t.Fatalf("invalid or empty tokens must not validate")
	}

	if scope, ok := ValidateTokenScope("Bearer "+pair.Full, pair); !ok || scope != protocol.ScopeFull {
		t.Fatalf("expected ScopeFull, got %q ok=%v", scope, ok)
	}
	if scope, ok := ValidateTokenScope("Bearer "+pair.Agent, pair); !ok || scope != protocol.ScopeAgent {
		t.Fatalf("expected ScopeAgent, got %q ok=%v", scope, ok)
	}
	if _, ok := ValidateTokenScope("Bearer bogus", pair); ok {
		t.Fatalf("expected bogus token to fail scope check")
	}

	// Atomic DaemonInfo persistence.
	now := time.Now().UTC().Truncate(time.Second)
	in := DaemonInfo{
		DaemonInfo: protocol.DaemonInfo{
			Version:   "0.1.0-test",
			BuildID:   "abc123",
			PID:       12345,
			StartedAt: now,
		},
		Port: DefaultDevPort,
	}
	if err := WriteDaemonInfo(dir, in); err != nil {
		t.Fatalf("WriteDaemonInfo failed: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, InfoFileName))
	if err != nil {
		t.Fatalf("stat daemon.json: %v", err)
	}
	if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("expected daemon.json mode 0600, got %04o", perm)
	}

	got, err := ReadDaemonInfo(dir)
	if err != nil {
		t.Fatalf("ReadDaemonInfo failed: %v", err)
	}
	if got.PID != 12345 || got.Port != DefaultDevPort || got.Version != "0.1.0-test" || got.BuildID != "abc123" {
		t.Fatalf("unexpected daemon info: %+v", got)
	}
	if got.HTTPURL != "http://127.0.0.1:28481" || got.WSURL != "ws://127.0.0.1:28481/ws" {
		t.Fatalf("expected auto-populated URLs, got http=%q ws=%q", got.HTTPURL, got.WSURL)
	}
	if got.DataDir != dir {
		t.Fatalf("expected DataDir %s, got %s", dir, got.DataDir)
	}
}

func TestRingBufferTail(t *testing.T) {
	rb := NewRingBuffer(10)
	_, _ = rb.Write([]byte("012345"))
	_, _ = rb.Write([]byte("6789"))
	if got := rb.String(); got != "0123456789" {
		t.Fatalf("got %q, want 0123456789", got)
	}
	_, _ = rb.Write([]byte("ABCD"))
	if got := rb.String(); got != "456789ABCD" {
		t.Fatalf("got %q, want 456789ABCD", got)
	}
	_, _ = rb.Write([]byte("abcdefghijklmnop"))
	if got := rb.String(); got != "ghijklmnop" {
		t.Fatalf("got %q, want ghijklmnop", got)
	}
}

func TestDaemonManagerProbeDetachedSpawnAndStop(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "spawn-test-data")

	paths, err := ResolvePaths(PathConfig{
		Mode:          ModeDev,
		HomeDir:       home,
		DataDir:       dataDir,
		EphemeralPort: true,
	})
	if err != nil {
		t.Fatalf("ResolvePaths failed: %v", err)
	}

	mgr, err := NewDaemonManager(ManagerOptions{
		Paths:      paths,
		BinaryPath: os.Args[0],
		ArgsBuilder: func(p Paths) []string {
			return []string{"-test.run=^TestHelperProcess$", "--", "daemon", "--data-dir", p.DataDir}
		},
		Env:                 []string{"NOVA_LIFECYCLE_HELPER=serve"},
		SpawnSpacing:        50 * time.Millisecond,
		PollInterval:        25 * time.Millisecond,
		ReadyTimeout:        10 * time.Second,
		MaxSpawnAttempts:    2,
		InitialRetryBackoff: 50 * time.Millisecond,
		StopGrace:           3 * time.Second,
		UseWSTicket:         true,
	})
	if err != nil {
		t.Fatalf("NewDaemonManager failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = mgr.Stop(stopCtx)
	})

	// EnsureRunning must spawn the detached helper and wait until /healthz is ready.
	status, err := mgr.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("EnsureRunning failed: %v", err)
	}

	if !status.Ready || status.PID <= 1 || status.Version != "0.1.0-helper" {
		t.Fatalf("unexpected health status: %+v", status)
	}

	// Lock must be held by the spawned daemon PID.
	held, lockPID, err := IsLockHeld(dataDir)
	if err != nil || !held || lockPID != status.PID {
		t.Fatalf("expected lock held by pid %d, got held=%v pid=%d err=%v", status.PID, held, lockPID, err)
	}

	// Second EnsureRunning must return immediately via probe with the same PID.
	status2, err := mgr.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("second EnsureRunning failed: %v", err)
	}
	if status2.PID != status.PID {
		t.Fatalf("expected existing daemon pid %d, got %d", status.PID, status2.PID)
	}

	// Bootstrap must read daemon.json + ipc-token AND mint a WS ticket via POST /api/ws-ticket.
	boot, err := mgr.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap failed: %v", err)
	}
	if boot.Token == "" || boot.Ticket == "" || boot.HTTPURL == "" || boot.WSURL == "" {
		t.Fatalf("incomplete bootstrap config: %+v", boot)
	}
	if boot.Scope != protocol.ScopeFull || boot.Daemon.PID != status.PID {
		t.Fatalf("unexpected bootstrap metadata: %+v", boot)
	}

	// Stop must gracefully terminate the detached daemon and release the lock.
	if err := mgr.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	held, _, err = IsLockHeld(dataDir)
	if err != nil {
		t.Fatalf("IsLockHeld after Stop failed: %v", err)
	}
	if held {
		t.Fatalf("expected lock released after Stop")
	}
	// The helper removes daemon.json only on graceful exit.
	if _, err := os.Stat(filepath.Join(dataDir, "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("daemon did not clean up before exiting: %v", err)
	}
}

func TestDaemonManagerRestartsStaleBuildWhenIdle(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "stale-build-test-data")

	paths, err := ResolvePaths(PathConfig{
		Mode:          ModeDev,
		HomeDir:       home,
		DataDir:       dataDir,
		EphemeralPort: true,
	})
	if err != nil {
		t.Fatalf("ResolvePaths failed: %v", err)
	}

	makeMgr := func(buildID, expectedBuildID string, activeRuns int) *DaemonManager {
		t.Helper()
		mgr, err := NewDaemonManager(ManagerOptions{
			Paths:           paths,
			BinaryPath:      os.Args[0],
			ExpectedBuildID: expectedBuildID,
			ArgsBuilder: func(p Paths) []string {
				return []string{"-test.run=^TestHelperProcess$", "--", "daemon", "--data-dir", p.DataDir}
			},
			Env: []string{
				"NOVA_LIFECYCLE_HELPER=serve",
				"NOVA_HELPER_BUILD_ID=" + buildID,
				"NOVA_HELPER_ACTIVE_RUNS=" + strconv.Itoa(activeRuns),
			},
			SpawnSpacing:        10 * time.Millisecond,
			PollInterval:        20 * time.Millisecond,
			ReadyTimeout:        10 * time.Second,
			MaxSpawnAttempts:    2,
			InitialRetryBackoff: 20 * time.Millisecond,
			StopGrace:           3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewDaemonManager failed: %v", err)
		}
		return mgr
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Start old daemon build ("old-build", idle ActiveRuns=0).
	oldMgr := makeMgr("old-build", "old-build", 0)
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = oldMgr.Stop(stopCtx)
	})
	oldStatus, err := oldMgr.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("old EnsureRunning failed: %v", err)
	}
	if oldStatus.BuildID != "old-build" {
		t.Fatalf("expected old-build, got %+v", oldStatus)
	}

	// 2. Upgraded manager expecting "new-build" must cleanly restart the idle stale daemon.
	newMgr := makeMgr("new-build", "new-build", 0)
	newStatus, err := newMgr.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("new EnsureRunning failed: %v", err)
	}
	if newStatus.BuildID != "new-build" {
		t.Fatalf("expected restarted daemon with new-build, got %+v", newStatus)
	}
	if newStatus.PID == oldStatus.PID {
		t.Fatalf("expected new PID after stale daemon restart, still pid %d", newStatus.PID)
	}

	// Stop the idle daemon before verifying busy-daemon protection.
	if err := newMgr.Stop(ctx); err != nil {
		t.Fatalf("stop newMgr failed: %v", err)
	}

	// 3. A busy stale daemon (ActiveRuns > 0) must NOT be killed mid-run.
	busyMgr := makeMgr("busy-old", "busy-old", 1)
	busyStatus, err := busyMgr.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("busy EnsureRunning failed: %v", err)
	}
	upgradeWhileBusy := makeMgr("busy-new", "busy-new", 0)
	keptStatus, err := upgradeWhileBusy.EnsureRunning(ctx)
	if err != nil {
		t.Fatalf("upgradeWhileBusy EnsureRunning failed: %v", err)
	}
	if keptStatus.PID != busyStatus.PID || keptStatus.BuildID != "busy-old" {
		t.Fatalf("expected busy daemon pid=%d to be preserved, got %+v", busyStatus.PID, keptStatus)
	}
	_ = busyMgr.Stop(ctx)
}

func TestDaemonManagerCrashRetryAndStderrTail(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "crash-test-data")

	paths, err := ResolvePaths(PathConfig{
		Mode:          ModeDev,
		HomeDir:       home,
		DataDir:       dataDir,
		EphemeralPort: true,
	})
	if err != nil {
		t.Fatalf("ResolvePaths failed: %v", err)
	}

	mgr, err := NewDaemonManager(ManagerOptions{
		Paths:      paths,
		BinaryPath: os.Args[0],
		ArgsBuilder: func(p Paths) []string {
			return []string{"-test.run=^TestHelperProcess$", "--", "daemon", "--data-dir", p.DataDir}
		},
		Env:                 []string{"NOVA_LIFECYCLE_HELPER=crash"},
		SpawnSpacing:        10 * time.Millisecond,
		PollInterval:        10 * time.Millisecond,
		ReadyTimeout:        5 * time.Second,
		MaxSpawnAttempts:    2,
		InitialRetryBackoff: 10 * time.Millisecond,
		MaxRetryBackoff:     20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewDaemonManager failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = mgr.EnsureRunning(ctx)
	if err == nil {
		t.Fatalf("expected EnsureRunning to fail for crashing helper")
	}
	if !strings.Contains(err.Error(), "mock-daemon-boom") || !strings.Contains(mgr.StderrTail(), "mock-daemon-boom") {
		t.Fatalf("expected stderr tail to capture mock-daemon-boom, err=%v tail=%q", err, mgr.StderrTail())
	}
}

// TestHelperProcess acts as a mock detached novad binary when invoked by tests
// with NOVA_LIFECYCLE_HELPER set.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("NOVA_LIFECYCLE_HELPER")
	if mode == "" {
		return
	}

	var dataDir string
	args := os.Args
	for i := 0; i < len(args); i++ {
		if args[i] == "--data-dir" && i+1 < len(args) {
			dataDir = args[i+1]
		}
	}

	switch mode {
	case "crash":
		fmt.Fprintln(os.Stderr, "fatal: mock-daemon-boom")
		os.Exit(2)

	case "serve":
		lock, err := AcquireLock(dataDir)
		if err != nil {
			if errors.Is(err, ErrLockAlreadyHeld) {
				os.Exit(ExitCodeAlreadyOwned)
			}
			fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
			os.Exit(1)
		}
		defer lock.Unlock()

		pair, err := RotateTokens(dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "token error: %v\n", err)
			os.Exit(1)
		}

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen error: %v\n", err)
			os.Exit(1)
		}
		port := ln.Addr().(*net.TCPAddr).Port

		helperBuildID := strings.TrimSpace(os.Getenv("NOVA_HELPER_BUILD_ID"))
		if helperBuildID == "" {
			helperBuildID = "helper-build"
		}
		helperActiveRuns, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("NOVA_HELPER_ACTIVE_RUNS")))

		startedAt := time.Now().UTC()
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:           true,
				Version:         "0.1.0-helper",
				BuildID:         helperBuildID,
				ProtocolVersion: protocol.ProtocolVersion,
				PID:             os.Getpid(),
				ActiveRuns:      helperActiveRuns,
				UptimeSeconds:   int64(time.Since(startedAt).Seconds()),
				CheckedAt:       time.Now().UTC(),
			})
		})
		mux.HandleFunc("/api/ws-ticket", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !ValidateBearer(r.Header.Get("Authorization"), pair.Full) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"ticket": "ticket-" + strconv.Itoa(os.Getpid()),
			})
		})

		srv := &http.Server{Handler: mux}
		go func() {
			_ = srv.Serve(ln)
		}()

		if err := WriteDaemonInfo(dataDir, DaemonInfo{
			DaemonInfo: protocol.DaemonInfo{
				Version:         "0.1.0-helper",
				BuildID:         helperBuildID,
				ProtocolVersion: protocol.ProtocolVersion,
				PID:             os.Getpid(),
				DataDir:         dataDir,
				StartedAt:       startedAt,
			},
			Port: port,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "write daemon info error: %v\n", err)
			os.Exit(1)
		}

		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
		closeWatcher, err := WatchShutdown(func() {
			select {
			case sigCh <- syscall.SIGTERM:
			default:
			}
		})
		if err != nil {
			panic(err)
		}
		select {
		case <-sigCh:
		case <-time.After(30 * time.Second):
		}

		closeWatcher()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
		_ = RemoveDaemonInfo(dataDir)
		_ = lock.Unlock()
		os.Exit(0)
	}
}

func TestEnsureHostIDPersistenceAndConcurrency(t *testing.T) {
	dir := t.TempDir()

	// Concurrent first-boot callers must converge on a single valid UUID.
	const workers = 12
	results := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = EnsureHostID(dir)
		}(i)
	}
	wg.Wait()

	first := ""
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d EnsureHostID failed: %v", i, errs[i])
		}
		if _, err := uuid.Parse(results[i]); err != nil {
			t.Fatalf("worker %d returned invalid UUID %q: %v", i, results[i], err)
		}
		if first == "" {
			first = results[i]
		} else if results[i] != first {
			t.Fatalf("worker %d got host-id %q, want %q", i, results[i], first)
		}
	}

	// Verify 0600 file permissions and stability across subsequent calls.
	info, err := os.Stat(filepath.Join(dir, HostIDFileName))
	if err != nil {
		t.Fatalf("stat host-id: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("host-id perm = %#o, want 0600", perm)
	}
	again, err := EnsureHostID(dir)
	if err != nil || again != first {
		t.Fatalf("second EnsureHostID = (%q, %v), want (%q, nil)", again, err, first)
	}
	readBack, err := ReadHostID(dir)
	if err != nil || readBack != first {
		t.Fatalf("ReadHostID = (%q, %v), want (%q, nil)", readBack, err, first)
	}
}

func TestRemoteTokensAndPairingCodes(t *testing.T) {
	dir := t.TempDir()
	tokPath := filepath.Join(dir, RemoteTokenFileName)
	tok, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if err := WriteRemoteToken(tokPath, tok); err != nil {
		t.Fatalf("WriteRemoteToken: %v", err)
	}
	st, err := os.Stat(tokPath)
	if err != nil {
		t.Fatalf("stat remote-token: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("remote-token perm = %#o, want 0600", st.Mode().Perm())
	}

	gotFile, err := ReadRemoteToken(tokPath)
	if err != nil || gotFile != tok {
		t.Fatalf("ReadRemoteToken(file) = (%q, %v), want %q", gotFile, err, tok)
	}

	// Fallback to NOVA_REMOTE_TOKEN env var when filePath is empty.
	t.Setenv(EnvRemoteToken, "env-secret-token")
	gotEnv, err := ReadRemoteToken("")
	if err != nil || gotEnv != "env-secret-token" {
		t.Fatalf("ReadRemoteToken(env) = (%q, %v), want env-secret-token", gotEnv, err)
	}
	t.Setenv("CUSTOM_NOVA_TOK", "custom-env-token")
	gotCustom, err := ReadRemoteTokenWithEnv("", "CUSTOM_NOVA_TOK")
	if err != nil || gotCustom != "custom-env-token" {
		t.Fatalf("ReadRemoteTokenWithEnv = (%q, %v), want custom-env-token", gotCustom, err)
	}

	// ValidateRemoteToken accepts raw and Bearer tokens, rejects mismatches.
	if !ValidateRemoteToken(tok, tok) || !ValidateRemoteToken("Bearer "+tok, tok) {
		t.Fatalf("ValidateRemoteToken rejected valid token")
	}
	if ValidateRemoteToken("Bearer wrong", tok) || ValidateRemoteToken("", tok) {
		t.Fatalf("ValidateRemoteToken accepted invalid token")
	}

	// HashToken produces deterministic 64-char SHA-256 hex digest.
	h1 := HashToken(tok)
	h2 := HashToken("  " + tok + "\n")
	if len(h1) != 64 || h1 != h2 {
		t.Fatalf("unexpected HashToken: %q vs %q", h1, h2)
	}

	// GeneratePairingCode produces human-friendly NOVA-XXXX-XXXX with TTL.
	pc, err := GeneratePairingCode(5 * time.Minute)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	if !strings.HasPrefix(pc.Code, "NOVA-") || len(pc.Code) != len("NOVA-XXXX-XXXX") {
		t.Fatalf("unexpected pairing code format: %q", pc.Code)
	}
	if strings.ContainsAny(pc.Code[5:], "0O1I") {
		t.Fatalf("pairing code contains ambiguous character: %q", pc.Code)
	}
	if d := pc.ExpiresAt.Sub(pc.CreatedAt); d != 5*time.Minute {
		t.Fatalf("pairing TTL = %v, want 5m", d)
	}
	if NormalizePairingCode("  "+strings.ToLower(pc.Code)+" ") != pc.Code {
		t.Fatalf("NormalizePairingCode failed for %q", pc.Code)
	}

	// Loopback detection helper.
	for _, addr := range []string{"127.0.0.1:28480", "[::1]:28480", "localhost:28480"} {
		if !IsLoopbackListenAddr(addr) {
			t.Fatalf("expected %q to be loopback", addr)
		}
	}
	for _, addr := range []string{"0.0.0.0:28480", "[::]:28480", "100.64.0.1:28480", ":28480"} {
		if IsLoopbackListenAddr(addr) {
			t.Fatalf("expected %q NOT to be loopback", addr)
		}
	}
}

func TestDaemonManager_ProbeRejectsMissingDaemonJSONAndForeignHostID(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "probe-ownership-test")

	foreignHostID := uuid.NewString()
	var servedHostIDMu sync.RWMutex
	servedHostID := foreignHostID

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		servedHostIDMu.RLock()
		hid := servedHostID
		servedHostIDMu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
			Ready:           true,
			HostID:          hid,
			Version:         "0.1.0-foreign",
			BuildID:         "foreign-build",
			ProtocolVersion: protocol.ProtocolVersion,
			PID:             os.Getpid(),
			CheckedAt:       time.Now().UTC(),
		})
	}))
	defer mockSrv.Close()

	mockPort := mockSrv.Listener.Addr().(*net.TCPAddr).Port
	paths, err := ResolvePaths(PathConfig{
		Mode:    ModeDev,
		HomeDir: home,
		DataDir: dataDir,
		Port:    mockPort,
	})
	if err != nil {
		t.Fatalf("ResolvePaths failed: %v", err)
	}

	mgr, err := NewDaemonManager(ManagerOptions{
		Paths:      paths,
		HTTPClient: mockSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewDaemonManager failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Even with a healthy /healthz server listening on paths.Port, Probe MUST
	// reject when <dataDir>/daemon.json is missing.
	if status, _, err := mgr.Probe(ctx); err == nil {
		t.Fatalf("expected Probe to reject missing daemon.json, got status=%+v", status)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Probe missing daemon.json error to wrap os.ErrNotExist, got: %v", err)
	}

	// Create our local host-id on disk.
	localHostID, err := EnsureHostID(dataDir)
	if err != nil {
		t.Fatalf("EnsureHostID failed: %v", err)
	}
	if localHostID == foreignHostID {
		t.Fatalf("expected distinct local and foreign host IDs")
	}

	// 2. Reject when daemon.json records a foreign HostID that disagrees with local host-id.
	if err := WriteDaemonInfo(dataDir, DaemonInfo{
		DaemonInfo: protocol.DaemonInfo{
			HostID:          foreignHostID,
			Version:         "0.1.0-foreign",
			ProtocolVersion: protocol.ProtocolVersion,
			PID:             os.Getpid(),
			DataDir:         dataDir,
			HTTPURL:         mockSrv.URL,
		},
		Port: mockPort,
	}); err != nil {
		t.Fatalf("WriteDaemonInfo (foreign) failed: %v", err)
	}
	if status, _, err := mgr.Probe(ctx); err == nil {
		t.Fatalf("expected Probe to reject mismatched daemon.json hostId, got status=%+v", status)
	} else if !strings.Contains(err.Error(), "hostId") {
		t.Fatalf("expected hostId mismatch error, got: %v", err)
	}

	// 3. Reject when daemon.json has our localHostID, but /healthz responds with a foreign HostID.
	if err := WriteDaemonInfo(dataDir, DaemonInfo{
		DaemonInfo: protocol.DaemonInfo{
			HostID:          localHostID,
			Version:         "0.1.0-local",
			ProtocolVersion: protocol.ProtocolVersion,
			PID:             os.Getpid(),
			DataDir:         dataDir,
			HTTPURL:         mockSrv.URL,
		},
		Port: mockPort,
	}); err != nil {
		t.Fatalf("WriteDaemonInfo (local) failed: %v", err)
	}
	if status, _, err := mgr.Probe(ctx); err == nil {
		t.Fatalf("expected Probe to reject mismatched /healthz hostId, got status=%+v", status)
	} else if !strings.Contains(err.Error(), "hostId") {
		t.Fatalf("expected hostId mismatch error, got: %v", err)
	}

	// 4. Once /healthz reports the matching localHostID, Probe succeeds.
	servedHostIDMu.Lock()
	servedHostID = localHostID
	servedHostIDMu.Unlock()

	status, info, err := mgr.Probe(ctx)
	if err != nil {
		t.Fatalf("expected Probe to succeed with matching hostId, got: %v", err)
	}
	if !status.Ready || status.HostID != localHostID || info.HTTPURL != mockSrv.URL {
		t.Fatalf("unexpected Probe result: status=%+v info=%+v", status, info)
	}
}

func TestDaemonManager_BootstrapRecoversWhenDaemonJSONMissing(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "bootstrap-recover-test")

	paths, err := ResolvePaths(PathConfig{
		Mode:          ModeDev,
		HomeDir:       home,
		DataDir:       dataDir,
		EphemeralPort: true,
	})
	if err != nil {
		t.Fatalf("ResolvePaths failed: %v", err)
	}

	mgr, err := NewDaemonManager(ManagerOptions{
		Paths:      paths,
		BinaryPath: os.Args[0],
		ArgsBuilder: func(p Paths) []string {
			return []string{"-test.run=^TestHelperProcess$", "--", "daemon", "--data-dir", p.DataDir}
		},
		Env:                 []string{"NOVA_LIFECYCLE_HELPER=serve"},
		SpawnSpacing:        20 * time.Millisecond,
		PollInterval:        20 * time.Millisecond,
		ReadyTimeout:        10 * time.Second,
		MaxSpawnAttempts:    2,
		InitialRetryBackoff: 20 * time.Millisecond,
		StopGrace:           3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewDaemonManager failed: %v", err)
	}

	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = mgr.Stop(stopCtx)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Call Bootstrap directly before EnsureRunning (daemon.json does not exist yet).
	boot, err := mgr.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap recovery failed: %v", err)
	}
	if boot.HTTPURL == "" || boot.Token == "" || boot.Daemon.PID <= 1 {
		t.Fatalf("incomplete recovered bootstrap config: %+v", boot)
	}
}
