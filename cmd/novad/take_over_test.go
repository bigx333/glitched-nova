package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
)

// envTestNovad makes the test binary a novad: "real", or one that answers a
// request for a ticket with the status before the token that it takes. After the
// status, "?" is for one without the data directory's lock, and "!" for one that
// doesn't stop. With "starts" as its token, it is one that is still starting,
// and with "without" it gives no ticket.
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
	if df.remoteTokenEnv == "NO_LISTENER" {
		df.listen = ""
	}
	ln, err := net.Listen("tcp", cmp.Or(df.listen, "127.0.0.1:0"))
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
		if status == http.StatusOK && token != "without" {
			_, _ = w.Write([]byte(`{"ticket":"t"}`))
		}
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

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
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
		{name: "on every address", as: "200 " + token, args: []string{"daemon", "--data-dir", "{dir}", "--listen", "0.0.0.0:{port}"}, kept: true},
		{name: "on every address, also IPv6", as: "200 " + token, args: []string{"daemon", "--data-dir", "{dir}", "--listen", ":{port}"}, kept: true},
		{name: "refuses the token", as: "401 old"},
		{name: "itself took over and refuses it", as: "401 old", args: takingOver},
		{name: "refuses it with 403", as: "403 old"},
		{name: "has no lock yet", as: "401? old"},
		{name: "another version", exe: otherVersion, as: "401 " + token},
		{name: "answers with an error", as: "503 x", fails: "running but doesn't answer. Stop and start the sandbox", leave: true},
		{name: "gives no ticket", as: "200 without", fails: "running but doesn't answer. Stop and start the sandbox", leave: true},
		{name: "is too slow", as: "1 x", fails: "running but doesn't answer. Stop and start the sandbox", leave: true},
		{name: "waits to take over", as: "401? old", args: takingOver, leave: true},
		{name: "another data directory", as: "401 " + token, args: []string{"daemon", "--data-dir", "{dir}2", "--listen", "{addr}"}, leave: true},
		{name: "not a daemon", as: "401? " + token, args: []string{"status", "--listen", "{addr}", "--data-dir", "{dir}"}, leave: true},
		{name: "doesn't stop", as: "401! old", fails: "did not stop within 1s, so no new one was started: daemon lock already held (pid {pid})", leave: true},
		{name: "is starting", as: "503 starts", args: takingOver, fails: "still starting. Try again later, or stop and start the sandbox if that doesn't help: daemon lock already held (pid {pid})", leave: true},
		{name: "under another program", as: "401 old", args: []string{"serve", "--listen", "{addr}", "--data-dir", "{dir}"}, fails: "process {pid} uses", leave: true},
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
				args = append(args, strings.NewReplacer("{dir}", dir, "{addr}", addr, "{port}", portOf(addr)).Replace(arg))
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

// Only the novad that was found can say something about itself.
func TestTakeOverDoesNotAskAnotherProgram(t *testing.T) {
	exe, _ := needsProc(t)
	for _, tc := range []struct{ name, listen, reply string }{
		{"refuses on another port", "127.0.0.1:0", "401 "},
		{"gives a ticket on another port", "127.0.0.1:0", `200 {"ticket":"t"}`},
		{"refuses where novad listens on another address", "127.0.0.2:{port}", "401 "},
		{"no address", "", "401 "},
		{"refuses at the address of a novad that is still starting", "same", "401 "},
		{"gives a ticket there", "same", `200 {"ticket":"t"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Store(true)
				status, body, _ := strings.Cut(tc.reply, " ")
				n, _ := strconv.Atoi(status)
				w.WriteHeader(n)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			dir, addr := filepath.Join(t.TempDir(), "data"), srv.Listener.Addr().String()
			staged, active := filepath.Join(dir, "novad-starts", "1"), filepath.Join(dir, "remote-token")
			for file, tok := range map[string]string{active: "old", staged: "new"} {
				if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"daemon", "--data-dir", dir}
			if tc.listen == "same" {
				// It says so, and the fake one must not take the port itself.
				args = append(args, "--listen", addr, "--remote-token-env", "NO_LISTENER")
			} else if tc.listen != "" {
				args = append(args, "--listen", strings.ReplaceAll(tc.listen, "{port}", portOf(addr)))
			}
			old := startNovad(t, exe, "401 old", args...)
			kept, lock, err := takeOver(t.Context(), dir, addr, staged, active)
			_ = lock.Unlock()
			if kept || err == nil || !strings.Contains(err.Error(), "running but doesn't answer") {
				t.Errorf("kept %v, error %v", kept, err)
			}
			if asked.Load() {
				t.Error("the other program got the token")
			}
			if err := old.Process.Signal(syscall.Signal(0)); err != nil {
				t.Errorf("the novad was stopped: %v", err)
			}
			if held, pid, _ := lifecycle.IsLockHeld(dir); !held || pid != old.Process.Pid {
				t.Error("the novad was stopped")
			}
			if got, _ := lifecycle.ReadToken(active); got != "old" {
				t.Errorf("the active token is %q", got)
			}
		})
	}
}

// An ordinary start can wait for the lock while a take-over writes the token,
// also the first one.
func TestDaemonReadsItsTokenOnceItHasTheLock(t *testing.T) {
	exe, _ := needsProc(t)
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	active := filepath.Join(dir, "remote-token")
	lock, err := lifecycle.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active+" ")
	cmd.Env = append(os.Environ(), envTestNovad+"=real")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	until("it never waited for the lock", func() bool {
		fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", cmd.Process.Pid))
		return slices.ContainsFunc(fds, func(fd string) bool {
			file, _ := os.Readlink(fd)
			return filepath.Base(file) == lifecycle.LockFileName
		})
	})
	if err := lifecycle.WriteRemoteToken(active, "new"); err != nil {
		t.Fatal(err)
	}
	_ = lock.Unlock()
	until("it doesn't listen", func() bool { return askNovad(t.Context(), portOf(addr), "any", always) == http.StatusUnauthorized })
	if status := askNovad(t.Context(), portOf(addr), "new", always); status != http.StatusOK {
		t.Errorf("the token in the file gets status %d", status)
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
				if _, err := os.Stat(staged + ".result"); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no result of the start with %s", token)
				}
			}
			if status := askNovad(t.Context(), portOf(addr), token, always); status != http.StatusOK {
				t.Errorf("after the result, %s gets status %d", token, status)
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
	if askNovad(t.Context(), portOf(addr), "first", always) != http.StatusUnauthorized {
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

func always() bool { return true }

// Another program can take the port between the check and the connection.
func TestAskNovadSendsNothingOnceItIsUnsure(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	for sure, want := range []int32{0, 0, 1} {
		checks := 0
		askNovad(t.Context(), portOf(srv.Listener.Addr().String()), "token", func() bool { checks++; return checks <= sure })
		if got := asked.Load(); got != want {
			t.Errorf("sure %d times: it was asked %d times, want %d", sure, got, want)
		}
	}
}

func TestListensAt(t *testing.T) {
	needsProc(t)
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	for addr, want := range map[string]bool{
		"127.0.0.1:0": true, "0.0.0.0:0": true, ":0": true, "127.0.0.2:0": false, "[::1]:0": false,
	} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Logf("%s: %v", addr, err) // without IPv6
			continue
		}
		port := portOf(ln.Addr().String())
		if got := listensAt(os.Getpid(), port); got != want {
			t.Errorf("%s: %v", addr, got)
		}
		if listensAt(other.Process.Pid, port) {
			t.Errorf("%s: a process without it has it", addr)
		}
		_ = ln.Close()
		if listensAt(os.Getpid(), port) {
			t.Errorf("%s: still listens", addr)
		}
	}
	for _, port := range []string{"", "0", "x"} {
		if listensAt(os.Getpid(), port) {
			t.Errorf("listens at port %q", port)
		}
	}
}
