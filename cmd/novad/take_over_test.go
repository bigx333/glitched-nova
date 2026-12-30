package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
)

// envTestNovad makes the test binary a novad: "real", or one that answers a
// request for a ticket with the status before the token that it takes. After the
// status, "?" is for one without the data directory's lock, and "!" for one that
// doesn't stop. With "starts" as its token, it is one that is still starting.
const envTestNovad = "NOVAD_TEST_RUN_AS"

func TestMain(m *testing.M) {
	switch as := os.Getenv(envTestNovad); as {
	case "":
		os.Exit(m.Run())
	case "real":
		main()
	default:
		actAsNovad(as)
	}
}

func actAsNovad(as string) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	other, token, _ := strings.Cut(as, " ")
	df, _ := parseDaemonFlags(os.Args[2:], os.Stderr, os.Stderr)
	locked := df.dataDir
	if strings.HasPrefix(token, "starts") {
		locked = filepath.Join(df.dataDir, "novad-starts")
	}
	if !strings.HasSuffix(other, "?") { // hasn't locked anything yet
		if _, err := lifecycle.AcquireLock(locked); err != nil {
			panic(err)
		}
	}
	ln, err := net.Listen("tcp", df.listen)
	if err != nil {
		panic(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var status int
		_, _ = fmt.Sscan(other, &status)
		if r.Method == http.MethodPost && r.URL.Path == "/api/ws-ticket" && r.Header.Get("Authorization") == "Bearer "+token {
			status = http.StatusOK
		}
		if status == 1 { // no answer
			<-r.Context().Done()
			return
		}
		w.WriteHeader(status)
	}))
	fmt.Println("up")
	<-stop
	if strings.HasSuffix(other, "!") { // doesn't stop
		select {}
	}
}

func startNovad(t *testing.T, exe, as string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), envTestNovad+"="+as, "GORACE=atexit_sleep_ms=0")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := out.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// needsProc also returns this test binary, and a copy that stands for a novad
// of another version. Every data directory here is a new one, so that no real
// novad of this machine is ever found.
func needsProc(t *testing.T) (exe, otherVersion string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(exe), "novad") {
		t.Skip("the test binary isn't called novad")
	}
	otherVersion = filepath.Join(t.TempDir(), "novad")
	if err := os.WriteFile(otherVersion, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, otherVersion
}

func TestTakeOver(t *testing.T) {
	exe, otherVersion := needsProc(t)
	origStop, origStart, origAsk := oldNovadStopTimeout, otherStartTimeout, askNovadTimeout
	oldNovadStopTimeout, otherStartTimeout, askNovadTimeout = time.Second, 100*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { oldNovadStopTimeout, otherStartTimeout, askNovadTimeout = origStop, origStart, origAsk })
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1") // is never asked
	const token = "the-hubs-token"
	takingOver := []string{"daemon", "--data-dir", "{dir}", "--listen", "{addr}", "--take-over", "x"}

	for _, tc := range []struct {
		name, exe, as string
		args          []string // {dir} and {addr} are replaced
		kept          bool
		fails         string // the error
		leave         bool   // the process goes on, and isn't kept as the novad
	}{
		{name: "takes the token", as: "200 " + token, kept: true},
		{name: "written differently", as: "401 " + token, args: []string{"daemon", "--listen={addr}", "--data-dir={dir}/"}, kept: true},
		{name: "itself took over", as: "401 " + token, args: takingOver, kept: true},
		{name: "refuses the token", as: "401 old"},
		{name: "itself took over and refuses it", as: "401 old", args: takingOver},
		{name: "refuses it with 403", as: "403 old"},
		{name: "has no lock yet", as: "401? old"},
		{name: "another version", exe: otherVersion, as: "401 " + token},
		{name: "answers with an error", as: "503 x", fails: "running but doesn't answer. Stop and start the sandbox", leave: true},
		{name: "is too slow", as: "1 x", fails: "running but doesn't answer. Stop and start the sandbox", leave: true},
		{name: "waits to take over", as: "401? old", args: takingOver, leave: true},
		{name: "another data directory", as: "401 " + token, args: []string{"daemon", "--data-dir", "{dir}2", "--listen", "{addr}"}, leave: true},
		{name: "not a daemon", as: "401? " + token, args: []string{"status", "--listen", "{addr}", "--data-dir", "{dir}"}, leave: true},
		{name: "doesn't stop", as: "401! old", fails: "did not stop within 1s, so no new one was started: daemon lock already held (pid {pid})", leave: true},
		{name: "is starting", as: "503 starts", args: takingOver, fails: "still starting. Try again later, or stop and start the sandbox if that doesn't help: daemon lock already held (pid {pid})", leave: true},
		{name: "under another program", as: "401 old", args: []string{"serve", "--listen", "{addr}", "--data-dir", "{dir}"}, fails: "did not stop within 1s", leave: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
			active, starts := filepath.Join(dir, "remote-token"), filepath.Join(dir, "novad-starts")
			staged := filepath.Join(starts, "1")
			for file, tok := range map[string]string{active: "old", staged: token} {
				if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
					t.Fatal(err)
				}
			}
			if tc.exe == "" {
				tc.exe = exe
			}
			if tc.args == nil {
				tc.args = []string{"daemon", "--data-dir", "{dir}", "--listen", "{addr}"}
			}
			var args []string
			for _, arg := range tc.args {
				args = append(args, strings.NewReplacer("{dir}", dir, "{addr}", addr).Replace(arg))
			}
			old := startNovad(t, tc.exe, tc.as, args...)
			// A shell that has the command in its arguments is no novad.
			shell := exec.Command("/bin/sh", "-c", "read x; : novad daemon --data-dir "+dir)
			if _, err := shell.StdinPipe(); err != nil {
				t.Fatal(err)
			}
			if err := shell.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = shell.Process.Kill(); _ = shell.Wait() })

			kept, lock, err := takeOver(context.Background(), dir, addr, staged, active)
			fails := strings.ReplaceAll(tc.fails, "{pid}", fmt.Sprint(old.Process.Pid))
			if kept != tc.kept || (err != nil) != (fails != "") || err != nil && !strings.Contains(err.Error(), fails) {
				t.Errorf("kept %v, error %v", kept, err)
			}
			if held, _, _ := lifecycle.IsLockHeld(starts); !held {
				t.Error("other starts don't have to wait")
			}
			_ = lock.Unlock()
			want := token
			if tc.kept || tc.fails != "" {
				want = "old"
			}
			if got, _ := lifecycle.ReadToken(active); got != want {
				t.Errorf("the active token is %q, want %q", got, want)
			}
			alive := func(cmd *exec.Cmd) bool {
				exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
				return err == nil && exe != ""
			}
			if alive(old) != (tc.leave || tc.kept) {
				t.Errorf("the old one runs: %v", alive(old))
			}
			if !alive(shell) {
				t.Error("the shell was stopped")
			}
		})
	}
}

// Real daemons, started as the sandbox bootstrap does it.
func TestStartsOfASandboxLeaveOneNovad(t *testing.T) {
	exe, _ := needsProc(t)
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	active := filepath.Join(dir, "remote-token")
	t.Cleanup(func() {
		pids, _ := novadsOf(dir)
		for _, pid := range pids {
			_ = pid.Kill()
		}
	})
	n := 0
	start := func(token string) (wait func()) {
		t.Helper()
		n++
		staged := filepath.Join(dir, "novad-starts", fmt.Sprint(n))
		if err := lifecycle.WriteRemoteToken(staged, token); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active, "--take-over", staged)
		cmd.Env = append(os.Environ(), envTestNovad+"=real")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-done
			if t.Failed() {
				t.Logf("start with %s: %s", token, out.String())
			}
		})
		return func() {
			t.Helper()
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if askNovad(t.Context(), addr, token) == http.StatusOK {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("no novad takes %s", token)
				}
			}
		}
	}
	one := func() int {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			pids, err := novadsOf(dir)
			if err == nil && len(pids) == 1 {
				return pids[0].Pid
			}
			if time.Now().After(deadline) {
				t.Fatalf("novads %v, %v", pids, err)
			}
		}
	}

	start("first")()
	first := one()
	start("first")()
	if got := one(); got != first {
		t.Errorf("a second start with the same token replaced %d with %d", first, got)
	}
	start("second")()
	second := one()
	if second == first {
		t.Error("a start with another token kept the old novad")
	}
	if askNovad(t.Context(), addr, "first") != http.StatusUnauthorized {
		t.Error("the old token still works")
	}
	// Two starts at the same time, with a token that the running one doesn't take.
	waits := []func(){start("third"), start("third")}
	for _, wait := range waits {
		wait()
	}
	if got := one(); slices.Contains([]int{first, second}, got) {
		t.Errorf("%d still runs", got)
	}
	// Each start left its result, and no token.
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if results, _ := filepath.Glob(filepath.Join(dir, "novad-starts", "*.result")); len(results) == n {
			break
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "novad-starts", "*"))
	var names []string
	for _, f := range files {
		result, _ := os.ReadFile(f)
		names = append(names, filepath.Base(f)+" "+strings.TrimSpace(string(result)))
	}
	slices.Sort(names)
	want := []string{"1.result replaced", "2.result kept", "3.result replaced", "4.result replaced", "5.result kept"}
	other := []string{want[0], want[1], want[2], "4.result kept", "5.result replaced"}
	if names = slices.DeleteFunc(names, func(n string) bool { return strings.HasPrefix(n, lifecycle.LockFileName) }); !slices.Equal(names, want) && !slices.Equal(names, other) {
		t.Errorf("got %q", names)
	}
}

// The hub mustn't take a start for good that ends before novad listens.
func TestStartThatFailsAfterTheOldNovadStoppedIsReported(t *testing.T) {
	exe, _ := needsProc(t)
	dir := filepath.Join(t.TempDir(), "data")
	staged := filepath.Join(dir, "novad-starts", "1")
	if err := lifecycle.WriteRemoteToken(staged, "token"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", ln.Addr().String(), "--remote-token-file", filepath.Join(dir, "remote-token"), "--take-over", staged)
	cmd.Env = append(os.Environ(), envTestNovad+"=real")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("it started: %s", out)
	}
	if got, _ := os.ReadFile(staged + ".result"); !strings.HasPrefix(string(got), "failed: ") || !strings.Contains(string(got), "address already in use") {
		t.Errorf("the hub reads %q", got)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("the token of this attempt is still there: %v", err)
	}
}
