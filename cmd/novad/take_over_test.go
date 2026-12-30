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
// request for a ticket with the status before the token that it takes.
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
	cmd.Env = append(os.Environ(), envTestNovad+"="+as)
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
	origStop := oldNovadStopTimeout
	oldNovadStopTimeout = 2 * time.Second
	t.Cleanup(func() { oldNovadStopTimeout = origStop })
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1") // is never asked
	const token = "the-hubs-token"

	for _, tc := range []struct {
		name, exe, as string
		args          []string // {dir} and {addr} are replaced
		active        string   // the token of the last start
		age           time.Duration
		keep          bool // and this novad doesn't start
		leave         bool // it isn't the novad of this data directory
		fail          bool
	}{
		{name: "takes the token", as: "401 " + token, active: "another", age: time.Hour, keep: true},
		{name: "written differently", as: "401 " + token, args: []string{"daemon", "--listen={addr}", "--data-dir={dir}/"}, active: token, keep: true},
		{name: "refuses the token", as: "401 old", active: "old"},
		{name: "refuses it with 403", as: "403 old", active: token},
		{name: "starting with this token", as: "503 x", active: token, keep: true},
		{name: "starting with another token", as: "503 x", active: "old"},
		{name: "gives no answer for long", as: "503 x", active: token, age: time.Hour},
		{name: "another version", exe: otherVersion, as: "401 " + token, active: token},
		{name: "another data directory", as: "401 " + token, args: []string{"daemon", "--data-dir", "{dir}2", "--listen", "{addr}"}, active: token, leave: true},
		{name: "not a daemon", as: "401 " + token, args: []string{"status", "--listen", "{addr}", "--data-dir", "{dir}"}, active: token, leave: true},
		{name: "doesn't stop", as: "401! old", active: "old", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
			active, staged := filepath.Join(dir, "remote-token"), filepath.Join(dir, "remote-token.new", "1")
			for file, tok := range map[string]string{active: tc.active, staged: token} {
				if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now().Add(-tc.age)
			if err := os.Chtimes(active, started, started); err != nil {
				t.Fatal(err)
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

			kept, err := takeOver(context.Background(), dir, addr, staged, active)
			if (err != nil) != tc.fail {
				t.Fatalf("error %v", err)
			}
			if (kept == old.Process.Pid) != tc.keep || kept != 0 && !tc.keep {
				t.Errorf("kept %d, the old one is %d", kept, old.Process.Pid)
			}
			want := token
			if tc.keep || tc.fail {
				want = tc.active
			}
			if got, _ := lifecycle.ReadToken(active); got != want {
				t.Errorf("the active token is %q, want %q", got, want)
			}
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Errorf("the token of this attempt is still there: %v", err)
			}
			if tc.fail {
				if !strings.Contains(err.Error(), "did not stop within") {
					t.Errorf("got %v", err)
				}
				return
			}
			alive := func(cmd *exec.Cmd) bool {
				exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
				return err == nil && exe != ""
			}
			if alive(old) != (tc.keep || tc.leave) {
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
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	n := 0
	start := func(token string) (wait func()) {
		t.Helper()
		n++
		staged := filepath.Join(dir, "remote-token.new", fmt.Sprint(n))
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
				if takes, _ := askNovad(t.Context(), addr, token); takes {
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
				return pids[0]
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
	if takes, answered := askNovad(t.Context(), addr, "first"); takes || !answered {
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
	waits[0]()
}
