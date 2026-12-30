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
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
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
	var got []string
	machine := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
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
	if want := []string{"a for a", "b for b"}; strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("got %q, want %q", got, want)
	}
	// Nothing stays in the temporary folder.
	if _, err := os.Stat(a.Socket); !os.IsNotExist(err) {
		t.Errorf("the socket of the ended tunnel: %v", err)
	}
	dir := filepath.Dir(b.Socket)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder of the sockets: %v, %v", info, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder after Close: %v", err)
	}
}

// Temporary folders get cleaned up, and some have a path that ssh can't take.
func TestTunnelsInAnyTempFolder(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	odd := filepath.Join(t.TempDir(), "a:b")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	m := fakeSSH(t)
	t.Setenv("TMPDIR", odd)
	cfg := protocol.HostSSHConfig{Target: "box", RemotePort: portOf(t, srv.URL)}
	first, err := m.Open(t.Context(), "one", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(first.Socket, ":") || len(first.Socket) > 103 {
		t.Errorf("ssh can't take %s", first.Socket)
	}
	if err := m.Disconnect("one"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(first.Socket)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(t.Context(), "one", cfg); err != nil {
		t.Errorf("after a cleanup: %v", err)
	}
}

// The token of a sandbox is settled over the tunnel too.
func TestHTTPClientReachesATunnel(t *testing.T) {
	novad := startTestDaemon(t, "box")
	var mgr *hosts.Manager
	var settled error
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: fakeSSH(t),
		SettleToken: func(ctx context.Context, _, at string, _ map[string]string, _ string) (string, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, at+"/healthz", nil)
			if err != nil {
				return "", err
			}
			resp, err := mgr.HTTPClient().Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			settled = err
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
// port that is taken. The tunnel has to work, and to end with its process.
func TestRealSSHTunnelWithTheUsersConfig(t *testing.T) {
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		if sshd = "/usr/sbin/sshd"; exec.Command(sshd, "-V").Run() != nil {
			t.Skip("no sshd here")
		}
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, key := range []string{"host", "id"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, key)).CombinedOutput(); err != nil {
			t.Skipf("ssh-keygen: %v %s", err, out)
		}
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	var log strings.Builder
	server := exec.Command(sshd, "-D", "-e", "-f", write("sshd", fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %[2]s/host\nAuthorizedKeysFile %[2]s/id.pub\nPidFile none\nStrictModes no\nUsePAM no\n", port, dir)))
	server.Stderr = &log
	server.WaitDelay = time.Second // Its sessions hold on to stderr.
	if err := server.Start(); err != nil {
		t.Skip(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = server.Process.Kill()
			_ = server.Wait()
		}
	}
	defer stop()
	eventuallyTCP(t, port)
	// ControlPath has a limit too, so it gets a short folder.
	control, err := os.MkdirTemp("/tmp", "nova-cm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(control)
	conf := write("config", fmt.Sprintf("Host box\n HostName 127.0.0.1\n Port %d\n User %s\n IdentityFile %[3]s/id\n IdentitiesOnly yes\n UserKnownHostsFile %[3]s/known\n StrictHostKeyChecking accept-new\n ControlMaster auto\n ControlPath %[4]s/cm\n ControlPersist 20\n ExitOnForwardFailure yes\n LocalForward 127.0.0.1:%[5]d 127.0.0.1:1\n",
		port, me.Username, dir, control, taken.Addr().(*net.TCPAddr).Port))
	defer func() { _ = exec.Command("ssh", "-F", conf, "-O", "exit", "box").Run() }()

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer web.Close()
	m := hosts.NewSSHTunnelManager(hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return append([]string{"-F", conf}, hosts.BuildSSHArgs(socket, cfg)...)
	}))
	t.Cleanup(func() { _ = m.Close() })
	info, err := m.Open(t.Context(), "box", protocol.HostSSHConfig{Target: "box", RemotePort: portOf(t, web.URL)})
	if err != nil {
		stop()
		t.Fatalf("%v\nsshd: %s", err, log.String())
	}
	resp, err := (&http.Client{Transport: m.RoundTripperForTest(noDetour{t})}).Get(info.HTTPURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello" {
		t.Errorf("got %q", body)
	}
	if _, err := os.Stat(filepath.Join(control, "cm")); !os.IsNotExist(err) {
		t.Errorf("a shared connection has the forward: %v", err)
	}
	if err := m.Disconnect("box"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(info.Socket); !os.IsNotExist(err) {
		t.Errorf("the socket after Disconnect: %v", err)
	}
}

func eventuallyTCP(t *testing.T, port int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}
