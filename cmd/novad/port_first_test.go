package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// sandboxNovad is a real novad as in a sandbox that got its files anew after it
// woke: another process doesn't see the lock that it has.
type sandboxNovad struct {
	t                            *testing.T
	exe, dir, addr, active, copy string // copy is what it runs
	cmd                          *exec.Cmd
}

func startSandboxNovad(t *testing.T, exe, runs string) *sandboxNovad {
	t.Helper()
	n := &sandboxNovad{t: t, exe: exe, dir: filepath.Join(t.TempDir(), "data"), addr: freeAddr(t)}
	n.active, n.copy = filepath.Join(n.dir, "remote-token"), filepath.Join(t.TempDir(), "novad")
	if err := os.Link(runs, n.copy); err != nil {
		data, rerr := os.ReadFile(runs)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if err := os.WriteFile(n.copy, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := lifecycle.WriteRemoteToken(n.active, "old"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, pid := range novadsOf(n.dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	n.cmd = n.run(n.copy)
	n.waitForToken("old")
	path := filepath.Join(n.dir, lifecycle.LockFileName)
	if err := os.WriteFile(path+".new", fmt.Appendln(nil, n.cmd.Process.Pid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if held, _, err := lifecycle.IsLockHeld(n.dir); held || err != nil {
		t.Fatalf("its lock is seen: %v, %v", held, err)
	}
	return n
}

// run starts a novad in the background, with its log as the hub's setup has it.
func (n *sandboxNovad) run(exe string, more ...string) *exec.Cmd {
	n.t.Helper()
	log, err := os.OpenFile(filepath.Join(n.dir, "novad.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		n.t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(exe, append([]string{"daemon", "--data-dir", n.dir, "--listen", n.addr, "--remote-token-file", n.active}, more...)...)
	cmd.Env = append(os.Environ(), envTestNovad+"=real", "GORACE=atexit_sleep_ms=0")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		n.t.Fatal(err)
	}
	return cmd
}

// setUp is what a hub does, up to the result.
func (n *sandboxNovad) setUp(token string) string {
	n.t.Helper()
	staged := filepath.Join(n.dir, "novad-starts", token)
	if err := lifecycle.WriteRemoteToken(staged, token); err != nil {
		n.t.Fatal(err)
	}
	cmd := n.run(n.exe, "--take-over", staged)
	go cmd.Wait()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if result, err := os.ReadFile(staged + ".result"); err == nil {
			return string(result)
		}
	}
	n.t.Fatal("no result")
	return ""
}

func (n *sandboxNovad) waitForToken(token string) {
	n.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ticketStatus(n.t, n.addr, token) != http.StatusOK; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(n.dir, "novad.log"))
			n.t.Fatalf("it doesn't take %s:\n%s", token, log)
		}
	}
}

// running is novadsOf, without the copies of novad that become the programs it
// starts.
func (n *sandboxNovad) running() (pids []int) {
	for range 100 {
		if pids = novadsOf(n.dir); len(pids) <= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return pids
}

// files is everything in the data directory but the mailbox of the setups: the
// database with its journals, the tokens, the log and the rest.
func (n *sandboxNovad) files() map[string]string {
	n.t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(n.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "novad-starts" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			all[path] = d.Type().String()
			return nil
		}
		data, err := os.ReadFile(path)
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		all[path] = fmt.Sprint(info.Mode(), " ", info.ModTime().UnixNano(), " ", string(data))
		if d.Name() == "novad.log" {
			all[path] = string(data) // the shell adds the error to it
		}
		return err
	})
	if err != nil {
		n.t.Fatal(err)
	}
	return all
}

// A start that fails must not touch the data of the novad that serves it. Here,
// that one is busy, with a run that crash recovery would end.
func TestStartThatFailsChangesNothingInTheDataFolder(t *testing.T) {
	exe, _ := needsProc(t)
	n := startSandboxNovad(t, exe, exe)
	st, err := store.Open(t.Context(), store.Options{DataDir: n.dir})
	if err != nil {
		t.Fatal(err)
	}
	project, err := st.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{ProjectID: project.ID, Title: "works"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRun(t.Context(), protocol.Run{ThreadID: thread.ID, ProviderID: "mock", ModelID: "m", Status: protocol.RunStatusRunning}); err != nil {
		t.Fatal(err)
	}
	if err := n.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// What only this process had open is closed, so that nobody writes any more.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	before := n.files()
	for _, name := range []string{"nova.sqlite", "daemon.json", "ipc-token", "remote-token", "novad.log"} {
		if _, ok := before[filepath.Join(n.dir, name)]; !ok {
			t.Fatalf("there is no %s to compare", name)
		}
	}
	same := func(what string) {
		t.Helper()
		after := n.files()
		for path, was := range before {
			is, ok := after[path]
			if name := filepath.Base(path); !ok || name != "novad.log" && is != was || !strings.HasPrefix(is, was) {
				t.Errorf("%s changed %s", what, name)
			}
		}
		for path := range after {
			if _, ok := before[path]; !ok {
				t.Errorf("%s made %s", what, filepath.Base(path))
			}
		}
	}
	if result := n.setUp("new"); !strings.HasPrefix(result, "failed: ") || !strings.Contains(result, "doesn't answer") {
		t.Errorf("the hub reads %q", result)
	}
	same("a take-over")
	if err := n.run(exe).Wait(); err == nil {
		t.Error("a second novad ended well")
	}
	same("an ordinary start")
	// Another port doesn't make the folder free, nor does a name for it that the
	// shell didn't replace, nor any free port.
	if claim, err := lifecycle.ClaimDataDir(t.Context(), n.dir, freeAddr(t), false, 0); !errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		claim.Release()
		t.Errorf("with another port: %v", err)
	}
	if claim, err := lifecycle.ClaimDataDir(t.Context(), n.dir, n.addr, true, 0); !errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
		claim.Release()
		t.Errorf("with any port: %v", err)
	}
	home := exec.Command(exe, "daemon", "--data-dir", "~/data", "--listen", freeAddr(t))
	home.Env = append(os.Environ(), envTestNovad+"=real", "HOME="+filepath.Dir(n.dir))
	home.Dir = t.TempDir()
	if out, _ := home.CombinedOutput(); home.ProcessState.ExitCode() != lifecycle.ExitCodeAlreadyOwned {
		t.Errorf("with ~: %s", out)
	}
	if left, _ := os.ReadDir(home.Dir); len(left) > 0 {
		t.Errorf("with ~, it made %v", left)
	}
	same("a start with another port")
	if err := n.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	n.waitForToken("old")
}

// The setup finds the novad by its port, and stops it before it starts the new one.
func TestSetupReplacesANovadWhoseLockIsNotSeen(t *testing.T) {
	exe, otherVersion := needsProc(t)
	for _, tc := range []struct{ name, runs, token, result string }{
		{"another version", otherVersion, "old", "replaced"},
		{"another token", exe, "new", "replaced"},
		{"the same", exe, "old", "kept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startSandboxNovad(t, exe, tc.runs)
			if err := os.Remove(n.copy); err != nil {
				t.Fatal(err)
			}
			old := n.cmd.Process.Pid
			if what, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", old)); !strings.HasSuffix(what, "novad (deleted)") {
				t.Fatalf("it runs %s", what)
			}
			second := n.run(exe)
			if err := second.Wait(); second.ProcessState.ExitCode() != lifecycle.ExitCodeAlreadyOwned {
				t.Errorf("an ordinary start: %v", err)
			}
			if result := n.setUp(tc.token); result != tc.result {
				t.Errorf("the hub reads %q", result)
			}
			n.waitForToken(tc.token)
			pids := n.running()
			info, err := lifecycle.ReadDaemonInfo(n.dir)
			if err != nil || len(pids) != 1 || info.PID != pids[0] || (pids[0] == old) != (tc.result == "kept") {
				t.Errorf("novads %v, the first was %d, daemon.json has %d: %v", pids, old, info.PID, err)
			}
		})
	}
}

// Before starts had their port first, one that failed left new tokens to a novad
// that doesn't take them.
func TestSetupReplacesANovadThatAFailedStartLeft(t *testing.T) {
	exe, _ := needsProc(t)
	n := startSandboxNovad(t, exe, exe)
	info, err := os.Stat(filepath.Join(n.dir, lifecycle.InfoFileName))
	if err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(n.active, later, later); err != nil {
		t.Fatal(err)
	}
	if result := n.setUp("old"); result != "replaced" {
		t.Errorf("the hub reads %q", result)
	}
	n.waitForToken("old")
	if pids := n.running(); len(pids) != 1 || pids[0] == n.cmd.Process.Pid {
		t.Errorf("novads %v, the first was %d", pids, n.cmd.Process.Pid)
	}
}

// After a sandbox got its files anew, what the old novad runs may not be
// readable any more. Then it says itself which version it is.
func TestTakeOverAsksANovadWhoseProgramCanNotBeRead(t *testing.T) {
	exe, otherVersion := needsProc(t)
	orig := programOf
	programOf = func(int) string { return filepath.Join(t.TempDir(), "gone") }
	t.Cleanup(func() { programOf = orig })
	for runs, wantKept := range map[string]bool{exe: true, otherVersion: false} {
		n := startSandboxNovad(t, exe, runs)
		go n.cmd.Wait()
		staged := filepath.Join(n.dir, "novad-starts", "1")
		if err := lifecycle.WriteRemoteToken(staged, "old"); err != nil {
			t.Fatal(err)
		}
		if kept, err := take(t, n.dir, n.addr, staged, n.active); err != nil || kept != wantKept {
			t.Errorf("kept %v, want %v, error %v", kept, wantKept, err)
		}
		if alive := len(n.running()) == 1; alive != wantKept {
			t.Errorf("it runs: %v, want %v", alive, wantKept)
		}
	}
}

// One that ends closes its port first, then its database, and gives up its lock
// last. Nobody else may start before that, also if its lock isn't seen.
func TestStartWaitsForANovadThatEnds(t *testing.T) {
	exe, _ := needsProc(t)
	for _, as := range []string{"ready~", "ready^"} {
		dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
		old := startNovad(t, t.TempDir(), exe, as, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-env", "NO_LISTENER")
		if claim, err := lifecycle.ClaimDataDir(t.Context(), dir, addr, false, 0); !errors.Is(err, lifecycle.ErrLockAlreadyHeld) {
			claim.Release()
			t.Errorf("%s: %v", as, err)
		}
		time.AfterFunc(200*time.Millisecond, func() { _ = old.Process.Kill() })
		claim, err := lifecycle.ClaimDataDir(t.Context(), dir, addr, false, 30*time.Second)
		if err != nil {
			t.Errorf("%s: once it ended: %v", as, err)
		}
		claim.Release()
	}
}
