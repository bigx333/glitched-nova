package hosts_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// fakeSSH has tunnels lead to 127.0.0.1 without an ssh server.
func fakeSSH(t *testing.T) *hosts.SSHTunnelManager {
	script := filepath.Join(t.TempDir(), "ssh.sh")
	testscript.Write(t, script, fmt.Sprintf("#!/bin/sh\nexport GO_WANT_SSH_HELPER=1 NOVA_TEST_LOCAL_SOCKET=\"$1\" NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %q -test.run=^TestSSHHelperProcess$\n", os.Args[0]))
	m := hosts.NewSSHTunnelManager(hosts.WithSSHBinary(script), hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return []string{socket, strconv.Itoa(cfg.RemotePort)}
	}))
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func portOf(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// noDetour fails the test if a request for a tunnel leaves by another way, such
// as DNS or a proxy.
type noDetour struct{ t *testing.T }

func (n noDetour) RoundTrip(req *http.Request) (*http.Response, error) {
	n.t.Errorf("a request left for %s", req.URL.Host)
	return nil, errors.New("no way there")
}

// A login that is still on its way to a machine when its tunnel ends must not
// get to the machine whose tunnel comes next.
func TestEndedTunnelLeadsNowhere(t *testing.T) {
	var mu sync.Mutex
	var got []string
	machine := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, name+" "+req.Header.Get("Authorization"))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	m := fakeSSH(t)
	cli := &http.Client{Transport: m.RoundTripperForTest(noDetour{t})}
	send := func(to hosts.TunnelInfo, login string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, to.HTTPURL+"/api?secret=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", login)
		resp, err := cli.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	open := func(host, target string, port int) hosts.TunnelInfo {
		info, err := m.Open(t.Context(), host, protocol.HostSSHConfig{Target: target, RemotePort: port})
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	a := open("box", "me@a.test", portOf(t, machine("a").URL))
	if err := send(a, "for a"); err != nil {
		t.Fatal(err)
	}
	b := open("box", "me@b.test", portOf(t, machine("b").URL)) // as after an edit
	err := send(a, "late, for a")
	if err == nil {
		t.Error("the ended tunnel still answers")
	} else if msg := client.HubRequestError(err).Error(); !strings.Contains(msg, "ssh://a.test") || !strings.Contains(msg, "the ssh tunnel has ended") || strings.Contains(msg, "invalid") || strings.Contains(msg, "secret") {
		t.Errorf("the message is %q", msg)
	}
	if err := send(b, "for b"); err != nil {
		t.Error(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"a for a", "b for b"}; strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("got %q, want %q", got, want)
	}
	// Nothing stays in the temporary folder.
	if info, err := os.Stat(filepath.Dir(b.Socket)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder of the socket: %v, %v", info, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	for _, ended := range []hosts.TunnelInfo{a, b} {
		if _, err := os.Stat(filepath.Dir(ended.Socket)); !os.IsNotExist(err) {
			t.Errorf("the folder of an ended tunnel: %v", err)
		}
	}
}

// A cleanup of /tmp can take the socket, or the folder.
func TestTunnelAfterACleanup(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m := fakeSSH(t)
	cfg := protocol.HostSSHConfig{Target: "box", RemotePort: portOf(t, srv.URL)}
	var last hosts.TunnelInfo
	for _, cleanup := range []func() error{
		func() error { return nil },
		func() error { return os.Remove(last.Socket) },
		func() error { return os.RemoveAll(filepath.Dir(last.Socket)) },
	} {
		if err := cleanup(); err != nil {
			t.Fatal(err)
		}
		info, err := m.Open(t.Context(), "one", cfg)
		if err != nil {
			t.Fatal(err)
		}
		if info.Socket == last.Socket {
			t.Error("Open returned a tunnel without its socket")
		}
		if last.PID != 0 && syscall.Kill(last.PID, 0) == nil {
			t.Error("the ssh process of the old one still runs")
		}
		last = info
	}
}

// stuckSSH writes its PID to a file, says text and never makes a socket.
func stuckSSH(t *testing.T, text string, opts ...hosts.SSHTunnelOption) (m *hosts.SSHTunnelManager, pid func() int) {
	file := filepath.Join(t.TempDir(), "pid")
	script := filepath.Join(t.TempDir(), "ssh.sh")
	testscript.Write(t, script, fmt.Sprintf("#!/bin/sh\necho \"%s\" >&2\necho $$ > %[2]q.new\nmv %[2]q.new %[2]q\nexec sleep 60\n", text, file))
	m = hosts.NewSSHTunnelManager(append(opts, hosts.WithSSHBinary(script), hosts.WithSSHArgsBuilder(func(socket string, _ protocol.HostSSHConfig) []string { return []string{socket} }))...)
	t.Cleanup(func() { _ = m.Close() })
	return m, func() int {
		text, _ := os.ReadFile(file)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
		return pid
	}
}

// With ExitOnForwardFailure=no, ssh stays up when it can't make the socket.
func TestSSHWithoutASocketIsAnError(t *testing.T) {
	t.Parallel()
	m, pid := stuckSSH(t, "unix_listener: cannot bind to path $1: Permission denied", hosts.WithSSHReadyTimeout(5*time.Second))
	_, err := m.Open(t.Context(), "box", protocol.HostSSHConfig{Target: "me@box.test"})
	if err == nil || !strings.Contains(err.Error(), "me@box.test") || !strings.Contains(err.Error(), "cannot bind to path the local socket: Permission denied") || strings.Contains(err.Error(), "nova-ssh-") {
		t.Errorf("Open = %v", err)
	}
	if p := pid(); p == 0 || syscall.Kill(p, 0) == nil {
		t.Errorf("ssh process %d still runs", p)
	}
	if m.ActiveCount() != 0 {
		t.Error("there is a tunnel")
	}
}

func TestCloseEndsAnOpen(t *testing.T) {
	m, pid := stuckSSH(t, "still trying", hosts.WithSSHReadyTimeout(time.Hour))
	opened := make(chan error, 1)
	go func() {
		_, err := m.Open(context.Background(), "box", protocol.HostSSHConfig{Target: "me@box.test"})
		opened <- err
	}()
	for end := time.Now().Add(20 * time.Second); pid() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("ssh didn't start")
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- m.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second): // half the life of the fake ssh
		t.Fatal("Close waits for the ssh process")
	}
	if syscall.Kill(pid(), 0) == nil {
		t.Error("the ssh process still runs after Close")
	}
	if err := <-opened; err == nil {
		t.Error("Open made a tunnel after Close")
	}
}

// The token of a sandbox is settled over the tunnel too.
func TestHTTPClientReachesATunnel(t *testing.T) {
	novad := startTestDaemon(t, "box")
	target, _ := url.Parse(novad.URL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == lifecycle.LoginProofPath { // Only an old one is asked with its token.
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(old.Close)
	var mgr *hosts.Manager
	settled := errors.New("nobody asked")
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: fakeSSH(t),
		Logins: func(string) (string, string, bool, error) { return "", novad.Tokens().Full, false, nil },
		SettleToken: func(ctx context.Context, _ string, at protocol.BootstrapConfig, _, _ string, _ func(func() error) error) (string, error) {
			accepted, err := sandbox.AcceptsToken(ctx, mgr.HTTPClient(), sandbox.EndpointInfo{HTTPURL: at.HTTPURL}, novad.Tokens().Full)
			if settled = err; err == nil && !accepted {
				settled = errors.New("refused")
			}
			return novad.Tokens().Full, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: novad.HostID(), Name: "Box", Transport: protocol.HostTransportSSH, Token: novad.Tokens().Full,
		SSH: &protocol.HostSSHConfig{Target: "me@box.test", RemotePort: portOf(t, old.URL)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(t.Context(), novad.HostID()); err != nil || settled != nil {
		t.Fatalf("Connect = %v, and the token's check = %v", err, settled)
	}
}

// realSSH returns the arguments for the real ssh to reach box on this computer,
// at an sshd of its own that takes the keys in the file keys. more goes into the
// user's config.
func realSSH(t *testing.T, keys, more string) []string {
	const sshd = "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		noSSHD(t, "no sshd here: %v", err)
	}
	me, err := user.Current()
	if err != nil {
		noSSHD(t, "%v", err)
	}
	dir, err := os.MkdirTemp("/tmp", "nova-test-") // ControlPath has a limit too.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, key := range []string{"host", "id"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, key)).CombinedOutput(); err != nil {
			noSSHD(t, "ssh-keygen: %v %s", err, out)
		}
	}
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	log := filepath.Join(dir, "log")
	t.Cleanup(func() {
		if text, _ := os.ReadFile(log); t.Failed() {
			t.Logf("sshd: %s", text)
		}
	})
	server := write("sshd", fmt.Sprintf("HostKey %[1]s/host\nAuthorizedKeysFile %[1]s/%[2]s\nPidFile none\nStrictModes no\nUsePAM no\nLogLevel DEBUG1\n", dir, keys))
	// Each connection has an sshd of its own. It isn't a ProxyCommand: macOS's sshd
	// ends a login that comes from no address.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); running.Wait() })
	running.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if f, err := conn.(*net.TCPConn).File(); err == nil {
				cmd := exec.CommandContext(t.Context(), sshd, "-i", "-f", server, "-E", log)
				cmd.Stdin, cmd.Stdout = f, f
				if cmd.Start() == nil {
					running.Go(func() { _ = cmd.Wait() })
				}
				_ = f.Close()
			}
			_ = conn.Close()
		}
	})
	return []string{"-F", write("config", strings.ReplaceAll(more, "DIR", dir)+fmt.Sprintf("Host box\n HostName 127.0.0.1\n Port %d\n User %s\n IdentityFile %[3]s/id\n UserKnownHostsFile %[3]s/known\n StrictHostKeyChecking accept-new\n",
		ln.Addr().(*net.TCPAddr).Port, me.Username, dir))}
}

func realTunnels(t *testing.T, args []string) *hosts.SSHTunnelManager {
	m := hosts.NewSSHTunnelManager(hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return append(slices.Clone(args), hosts.BuildSSHArgs(socket, cfg)...)
	}))
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// noSSHD skips a test where there is no sshd that takes a login, as in some
// containers. On a Mac there always is.
func noSSHD(t *testing.T, format string, args ...any) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// The real ssh, with a config that shares connections and has a forward to a
// port that is taken. The tunnel has to work, on a connection of its own.
func TestRealSSHTunnelWithTheUsersConfig(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	args := realSSH(t, "id.pub", fmt.Sprintf("Host box\n IdentitiesOnly yes\n ControlMaster auto\n ControlPath DIR/cm\n ExitOnForwardFailure yes\n LocalForward 127.0.0.1:%d 127.0.0.1:1\n", taken.Addr().(*net.TCPAddr).Port))
	ssh := func(more ...string) error { return exec.Command("ssh", append(slices.Clone(args), more...)...).Run() }
	if err := ssh("-o", "BatchMode=yes", "-o", "ClearAllForwardings=yes", "-fN", "box"); err != nil {
		noSSHD(t, "ssh to this sshd: %v", err)
	}
	endMaster := func() error { return ssh("-O", "exit", "box") }
	t.Cleanup(func() { _ = endMaster() })

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer web.Close()
	m := realTunnels(t, args)
	info, err := m.Open(t.Context(), "box", protocol.HostSSHConfig{Target: "box", RemotePort: portOf(t, web.URL)})
	if err != nil {
		t.Fatal(err)
	}
	if err := endMaster(); err != nil {
		t.Fatalf("the user's own connection: %v", err)
	}
	resp, err := (&http.Client{Transport: m.RoundTripperForTest(noDetour{t})}).Get(info.HTTPURL)
	if err != nil {
		t.Fatalf("the tunnel ended with the user's own connection: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello" {
		t.Errorf("got %q", body)
	}
}

// The real ssh's words for a refused login.
func TestRealSSHIsRefused(t *testing.T) {
	const config = "Host box\n IdentitiesOnly yes\n"
	if out, err := exec.Command("ssh", append(realSSH(t, "id.pub", config), "-o", "BatchMode=yes", "box", "true")...).CombinedOutput(); err != nil {
		noSSHD(t, "ssh to this sshd: %v %s", err, out)
	}
	m, box := realTunnels(t, realSSH(t, "host.pub", config)), protocol.HostSSHConfig{Target: "box"}
	_, err := m.Open(t.Context(), "box", box)
	m.PassTime(time.Hour)
	if _, again := m.Open(hosts.Unasked(t.Context()), "box", box); err == nil || again != err {
		t.Errorf("Open = %v, and then the background's = %v", err, again)
	}
}
