package sandbox

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// runningNovadAdapter is a sandbox with the right version installed, in which
// the probe finds the novad that state says.
type runningNovadAdapter struct {
	*mockBootstrapAdapter
	state string
}

func (a *runningNovadAdapter) Exec(ctx context.Context, creds map[string]string, id string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	res, err := a.mockBootstrapAdapter.Exec(ctx, creds, id, p)
	if strings.Contains(p.Command, novadReady) {
		res.Stdout = a.state + "\n"
	}
	return res, err
}

func TestBootstrapKeepsARunningNovad(t *testing.T) {
	origInterval, origTimeout := BootstrapPollInterval, BootstrapHealthTimeout
	BootstrapPollInterval, BootstrapHealthTimeout = 5*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval, BootstrapHealthTimeout = origInterval, origTimeout })
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state  string
		installed    bool
		takes        string // the token that the novad accepts
		unready      int32  // answers of /healthz before it is ready
		launch, fail bool
	}{
		{name: "healthy", state: novadReady, installed: true, takes: "tok"},
		{name: "still starting", state: novadStarting, installed: true, takes: "tok", unready: 3},
		{name: "out of reach", state: novadReady, installed: true, takes: "tok", unready: math.MaxInt32, fail: true},
		{name: "starts too slowly", state: novadStarting, installed: true, takes: "tok", unready: math.MaxInt32, fail: true},
		{name: "another token", state: novadReady, installed: true, takes: "other", launch: true},
		{name: "hung or none", installed: true, takes: "tok", launch: true},
		{name: "another version", state: novadReady, takes: "tok", launch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockBootstrapAdapter{versionMatch: tc.installed}
			launched := func() bool {
				mock.mu.Lock()
				defer mock.mu.Unlock()
				for _, call := range mock.execCalls {
					if strings.Contains(call.Command, "pkill") {
						return true
					}
				}
				return false
			}
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					if asked.Add(1) <= tc.unready {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+tc.takes && !launched() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"ticket":"t"}`))
			}))
			defer srv.Close()
			mock.endpoint = EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL}
			inst := protocol.SandboxInstance{ID: "bx_running", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
			ep, err := BootstrapNovad(t.Context(), &runningNovadAdapter{mock, tc.state}, nil, inst, bin, "tok", DefaultNovadPort)
			if (err != nil) != tc.fail || err == nil && ep.HTTPURL != srv.URL {
				t.Errorf("endpoint %+v, error %v", ep, err)
			}
			if launched() != tc.launch {
				t.Errorf("novad restarted: %v", !tc.launch)
			}
		})
	}
}

func TestRunningNovadWithoutAnAddressToAskIsReplaced(t *testing.T) {
	err := waitForRunningNovad(t.Context(), nil, nil, "bx", EndpointInfo{Transport: EndpointSSHTunnel}, 1, "tok")
	if !errors.Is(err, errTokenRefused) {
		t.Errorf("got %v", err)
	}
}

// The commands themselves, with a copy of the shell as the novad. Its data
// directory is a new one, so they never find a real novad of this machine.
func TestCommandsThatFindAndAwaitTheOldNovad(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	for _, tool := range []string{"pgrep", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	home := t.TempDir()
	novad, data := filepath.Join(home, ".local", "bin", "novad"), filepath.Join(home, ".glitched-nova")
	token, log := filepath.Join(data, lifecycle.RemoteTokenFileName), filepath.Join(data, "novad.log")
	shell, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	install := func() {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(novad), 0o755), os.MkdirAll(data, 0o700),
			os.WriteFile(novad+".new", shell, 0o755), os.Rename(novad+".new", novad)); err != nil {
			t.Fatal(err)
		}
	}
	install()
	// The copy runs this as its script: "novad daemon --data-dir …".
	if err := errors.Join(os.WriteFile(filepath.Join(home, "daemon"), []byte("echo up; while :; do sleep 0.05; done\n"), 0o644),
		os.WriteFile(token, []byte("tok"), 0o600)); err != nil {
		t.Fatal(err)
	}
	start := func() (stop func()) {
		t.Helper()
		cmd := exec.Command(novad, "daemon", "--data-dir", data, "--listen", "x")
		cmd.Dir = home
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
		t.Cleanup(stop)
		if _, err := out.Read(make([]byte, 3)); err != nil {
			t.Fatal(err)
		}
		return stop
	}
	run := func(command string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append(os.Environ(), "HOME="+home, "no_proxy=*")
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	var healthy, hangs atomic.Bool
	healthy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hangs.Load() {
			<-r.Context().Done()
		}
		if !healthy.Load() || r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	probe := func(when, want string) {
		t.Helper()
		if got, err := run(runningNovadProbe(port)); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", when, got, err, want)
		}
	}

	probe("none runs", "")
	stop := start()
	probe("healthy", novadReady)
	healthy.Store(false)
	probe("not ready yet", novadStarting)
	hangs.Store(true)
	asked := time.Now()
	probe("no answer yet", novadStarting)
	if took := time.Since(asked); took > 10*time.Second { // the command has 15
		t.Errorf("the question took %v", took)
	}
	hangs.Store(false)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(token, old, old); err != nil {
		t.Fatal(err)
	}
	probe("no answer for an hour", "")
	healthy.Store(true)
	install()
	probe("of a version that was replaced", "")

	// Never the pkill, which looks at the whole machine.
	wait := strings.Replace(stopOldNovad, `(pkill -f '[n]ovad daemon' 2>/dev/null || true); `, "", 1)
	if strings.Contains(wait, "kill") {
		t.Fatalf("not safe to run here: %s", wait)
	}
	short := strings.Replace(wait, "-lt 75", "-lt 2", 1)
	if out, err := run(short + "echo launched"); err == nil || out != "" {
		t.Errorf("it doesn't stop, and the start goes on: %q, %v", out, err)
	}
	if got, _ := os.ReadFile(log); !strings.Contains(string(got), "did not stop") {
		t.Errorf("novad.log doesn't say it: %q", got)
	}
	done := make(chan string, 1)
	go func() {
		out, _ := run("echo waits >" + home + "/waits; " + wait + "echo launched")
		done <- out
	}()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(home, "waits")); err == nil {
			break
		}
	}
	select {
	case out := <-done:
		t.Errorf("launched beside the old one: %q", out)
	case <-time.After(300 * time.Millisecond):
	}
	stop()
	if out := <-done; out != "launched" {
		t.Errorf("after the old one stopped: %q", out)
	}
}
