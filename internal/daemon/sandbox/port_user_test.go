package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// TestPortHolder isn't a test: it is a process that listens, for TestWhoHasPort.
func TestPortHolder(t *testing.T) {
	addr := os.Getenv("NOVA_TEST_HOLD_PORT")
	if addr == "" {
		t.Skip("only runs for TestWhoHasPort")
	}
	ln, err := net.Listen(os.Getenv("NOVA_TEST_HOLD_NETWORK"), addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, _ = os.Stdout.WriteString("at " + ln.Addr().String() + "\n")
	select {}
}

func TestWhoHasPort(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	who := func(port int) (PortUser, error) {
		shell := &localShellAdapter{home: t.TempDir()}
		return WhoHasPort(port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return shell.Exec(t.Context(), nil, "bx", p)
		})
	}
	for _, tc := range []struct {
		name, program, network, addr string
		deleted                      bool
		want                         PortUser
	}{
		{"novad", "novad", "tcp", "127.0.0.1:0", false, PortUser{Novad: true}},
		{"novad on every address, after an update", "novad", "tcp", ":0", true, PortUser{Novad: true}},
		{"another program", "some-server", "tcp", "127.0.0.1:0", false, PortUser{Program: "some-server"}},
		{"only on another address", "proxy", "tcp", "127.0.0.2:0", false, PortUser{Nobody: true}},
		{"another program on every address", "some-server", "tcp", ":0", false, PortUser{Program: "some-server"}},
		{"only on every IPv6 address", "some-server", "tcp6", "[::]:0", false, PortUser{Nobody: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), tc.program)
			if err := os.WriteFile(exe, program, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "-test.run=^TestPortHolder$")
			cmd.Env = append(os.Environ(), "NOVA_TEST_HOLD_PORT="+tc.addr, "NOVA_TEST_HOLD_NETWORK="+tc.network)
			out, err := cmd.StdoutPipe()
			if err == nil {
				err = cmd.Start()
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			line, err := bufio.NewReader(out).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			addr, err := net.ResolveTCPAddr("tcp", strings.TrimSpace(strings.TrimPrefix(line, "at ")))
			if err != nil {
				t.Fatal(err)
			}
			if tc.deleted {
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
			}
			// It isn't started as "novad daemon", as an agent's "novad mcp" isn't.
			if runs, err := NovadRuns(addr.Port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
				return (&localShellAdapter{home: t.TempDir()}).Exec(t.Context(), nil, "bx", p)
			}); err != nil || runs {
				t.Errorf("novad runs: %v, %v", runs, err)
			}
			if got, err := who(addr.Port); err != nil || got != tc.want {
				t.Errorf("%+v, %v, want %+v", got, err, tc.want)
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if got, err := who(addr.Port); err != nil || !got.Nobody {
				t.Errorf("after it ended: %+v, %v", got, err)
			}
		})
	}
}

// One program has the port for IPv4 and another one for IPv6 only. The first counts.
func TestWhoHasPortForIPv4(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	for _, tc := range []struct {
		v4, v6 string
		want   PortUser
	}{
		{"some-server", "novad", PortUser{Program: "some-server"}},
		{"novad", "some-server", PortUser{Novad: true}},
	} {
		addr := holdPort(t, tc.v4, "tcp", "127.0.0.1:0")
		holdPort(t, tc.v6, "tcp6", fmt.Sprintf("[::]:%d", addr.Port))
		shell := &localShellAdapter{home: t.TempDir()}
		got, err := WhoHasPort(addr.Port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return shell.Exec(t.Context(), nil, "bx", p)
		})
		if err != nil || got != tc.want {
			t.Errorf("%s with %s on IPv6: %+v, %v, want %+v", tc.v4, tc.v6, got, err, tc.want)
		}
	}
}

// holdPort runs a copy of this test as program, which listens on addr.
func holdPort(t *testing.T, program, network, addr string) *net.TCPAddr {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	exe := filepath.Join(t.TempDir(), program)
	if err = errors.Join(err, os.WriteFile(exe, data, 0o755)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestPortHolder$")
	cmd.Env = append(os.Environ(), "NOVA_TEST_HOLD_PORT="+addr, "NOVA_TEST_HOLD_NETWORK="+network)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	at, err := net.ResolveTCPAddr("tcp", strings.TrimSpace(strings.TrimPrefix(line, "at ")))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestWhoHasPortWithoutAnAnswer(t *testing.T) {
	for _, res := range []protocol.SandboxExecResult{{}, {Stdout: "nobody"}, {Stdout: "nova-port:unclear"}, {Stdout: "nova-port:nobody", TimedOut: true}, {ExitCode: 1}} {
		if got, err := WhoHasPort(1, func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error) { return res, nil }); err == nil || got != (PortUser{}) {
			t.Errorf("%+v: %+v, %v", res, got, err)
		}
	}
}

func TestAskNovad(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, PID: 7, ActiveRuns: 2})
	}))
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	shell := &localShellAdapter{home: t.TempDir()}
	ask := func() (protocol.HealthStatus, error) {
		return AskNovad(port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return shell.Exec(t.Context(), nil, "bx", p)
		})
	}
	if got, err := ask(); err != nil || !got.Ready || got.ActiveRuns != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	srv.Close()
	if got, err := ask(); err == nil {
		t.Errorf("without a novad: %+v", got)
	}
}

// Only a command that worked says who novad is.
func TestNovadIDNeedsAWholeAnswer(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	for _, tc := range []struct {
		res protocol.SandboxExecResult
		ok  bool
	}{
		{protocol.SandboxExecResult{Stdout: id + "\n"}, true},
		{protocol.SandboxExecResult{Stdout: id, ExitCode: 1}, false},
		{protocol.SandboxExecResult{Stdout: id, TimedOut: true}, false},
		{protocol.SandboxExecResult{Stdout: "no such file"}, false},
	} {
		got, err := NovadID(func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error) { return tc.res, nil })
		if (err == nil) != tc.ok || tc.ok != (got == id) {
			t.Errorf("%+v: %q, %v", tc.res, got, err)
		}
	}
}

// A novad that hangs before it listens runs all the same.
func TestNovadRuns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	sleep, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	program, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "novad")
	if err := os.WriteFile(exe, program, 0o755); err != nil {
		t.Fatal(err)
	}
	const port = 47921
	home := t.TempDir()
	runs := func() bool {
		got, err := NovadRuns(port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return (&localShellAdapter{home: home}).Exec(t.Context(), nil, "bx", p)
		})
		if err != nil {
			t.Error(err)
		}
		return got
	}
	for _, tc := range []struct {
		name, dir string
		want      bool
	}{
		{"the hub's", filepath.Join(home, DataDirName), true},
		{"another one", filepath.Join(home, "test-data"), false},
	} {
		// The words after the script are its arguments, which it doesn't read.
		cmd := exec.Command(exe, "-c", "read _", "novad", "daemon", "--data-dir", tc.dir, "--listen", fmt.Sprintf("0.0.0.0:%d", port), "--remote-token-file", "/x", "--take-over", "/y")
		stdin, err := cmd.StdinPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := runs(); got != tc.want {
			t.Errorf("%s runs: %v", tc.name, got)
		}
		_ = stdin.Close()
		_ = cmd.Wait()
		if runs() {
			t.Errorf("%s was found after its end", tc.name)
		}
	}
}

// Only a novad that was asked and gave no answer counts as one that doesn't answer.
func TestOnlyAskedNovadGivesNoAnswer(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // It accepts, and says nothing, as a novad that hangs.
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	ask := func(env map[string]string) (protocol.HealthStatus, error) {
		return AskNovad(port, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", p.Command)
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			for k, v := range env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			out, _ := cmd.Output()
			return protocol.SandboxExecResult{Stdout: string(out), ExitCode: cmd.ProcessState.ExitCode()}, nil
		})
	}
	if _, err := ask(map[string]string{"PATH": "/nowhere"}); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Errorf("without a program to ask: %v", err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte("interface = nosuchif0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ask(map[string]string{"PATH": curlOnly(t), "HOME": home}); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Errorf("with a configuration that stops curl: %v", err)
	}
	if _, err := ask(nil); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("one that hangs: %v", err)
	}
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ready":true,"pid":7}`)) }))
	}()
	if health, err := ask(map[string]string{"http_proxy": "http://127.0.0.1:1"}); err != nil || !health.Ready {
		t.Errorf("with a proxy: %+v, %v", health, err)
	}
}

// curlOnly returns a PATH with curl and without wget.
func curlOnly(t *testing.T) string {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(curl, filepath.Join(dir, "curl")); err != nil {
		t.Fatal(err)
	}
	return dir
}
