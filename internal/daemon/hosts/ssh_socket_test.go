package hosts_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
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
	var mgr *hosts.Manager
	settled := errors.New("nobody asked")
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: fakeSSH(t),
		SettleToken: func(ctx context.Context, _, at string, _ map[string]string, _ string) (string, error) {
			accepted, err := sandbox.AcceptsToken(ctx, mgr.HTTPClient(), sandbox.EndpointInfo{HTTPURL: at}, novad.Tokens().Full)
			if settled = err; err == nil && !accepted {
				settled = errors.New("refused")
			}
			return "", nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: novad.HostID(), Name: "Box", Transport: protocol.HostTransportSSH, Token: novad.Tokens().Full,
		SSH: &protocol.HostSSHConfig{Target: "me@box.test", RemotePort: portOf(t, novad.URL())}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(t.Context(), novad.HostID()); err != nil || settled != nil {
		t.Fatalf("Connect = %v, and the token's check = %v", err, settled)
	}
}

// The real ssh, with a config that shares connections and has a forward to a
// port that is taken. The tunnel has to work, on a connection of its own.
func TestRealSSHTunnelWithTheUsersConfig(t *testing.T) {
	sshd := "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("no sshd here")
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp("/tmp", "nova-test-") // ControlPath has a limit too.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, key := range []string{"host", "id"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, key)).CombinedOutput(); err != nil {
			t.Skipf("ssh-keygen: %v %s", err, out)
		}
	}
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	// Each connection has an sshd of its own, so there is no port to wait for.
	server := write("sshd", fmt.Sprintf("HostKey %[1]s/host\nAuthorizedKeysFile %[1]s/id.pub\nPidFile none\nStrictModes no\nUsePAM no\n", dir))
	conf := write("config", fmt.Sprintf("Host box\n ProxyCommand %s -i -f %s\n User %s\n IdentityFile %[4]s/id\n IdentitiesOnly yes\n UserKnownHostsFile %[4]s/known\n StrictHostKeyChecking accept-new\n ControlMaster auto\n ControlPath %[4]s/cm\n ExitOnForwardFailure yes\n LocalForward 127.0.0.1:%[5]d 127.0.0.1:1\n",
		sshd, server, me.Username, dir, taken.Addr().(*net.TCPAddr).Port))
	if err := exec.Command("ssh", "-F", conf, "-o", "BatchMode=yes", "-o", "ClearAllForwardings=yes", "-fN", "box").Run(); err != nil {
		t.Skipf("ssh to this sshd: %v", err)
	}
	endMaster := func() error { return exec.Command("ssh", "-F", conf, "-O", "exit", "box").Run() }
	t.Cleanup(func() { _ = endMaster() })

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer web.Close()
	m := hosts.NewSSHTunnelManager(hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return append([]string{"-F", conf}, hosts.BuildSSHArgs(socket, cfg)...)
	}))
	t.Cleanup(func() { _ = m.Close() })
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
