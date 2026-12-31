package hosts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// sshBox is a hub that is connected to a machine over SSH.
type sshBox struct {
	id      string
	mgr     *hosts.Manager
	tunnels *hosts.SSHTunnelManager
	peer    *client.Client
	dir     string // has a file for each ssh process, named by its PID
	hints   atomic.Int32
}

// newSSHBox connects to a machine that says who it is, unless it is legacy.
func newSSHBox(t *testing.T, legacy bool) *sshBox {
	novad := startTestDaemon(t, "box")
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if legacy && req.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ready": true})
			return
		}
		if legacy && req.URL.Path == lifecycle.LoginProofPath {
			http.NotFound(w, req)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	at, err := url.Parse(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := strconv.Atoi(at.Port())
	if err != nil {
		t.Fatal(err)
	}
	b := &sshBox{id: novad.HostID(), dir: t.TempDir()}
	ssh := filepath.Join(t.TempDir(), "ssh.sh")
	testscript.Write(t, ssh, fmt.Sprintf("#!/bin/sh\n: > %[1]q/$$\nwhile [ -e %[1]q/away ]; do sleep 0.02; done\n[ -e %[1]q/fail ] && { cat %[1]q/fail >&2; exit 255; }\nexport GO_WANT_SSH_HELPER=1 NOVA_TEST_LOCAL_SOCKET=\"$1\" NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %[2]q -test.run=^TestSSHHelperProcess$\n", b.dir, os.Args[0]))
	b.tunnels = hosts.NewSSHTunnelManager(hosts.WithSSHBinary(ssh), hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return []string{socket, strconv.Itoa(cfg.RemotePort)}
	}), hosts.WithSSHReadyTimeout(20*time.Second))
	t.Cleanup(func() { _ = b.tunnels.Close() })
	if b.mgr, err = hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: b.tunnels,
		EventSink: func(protocol.RealtimeEvent) { b.hints.Add(1) }}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.mgr.Close() })
	if _, err := b.mgr.AddHost(t.Context(), protocol.HostAddParams{ID: b.id, Name: "Box", Transport: protocol.HostTransportSSH, Token: novad.Tokens().Full,
		SSH: &protocol.HostSSHConfig{Target: "me@box.test", RemotePort: remote}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.mgr.Connect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	if b.peer, err = b.mgr.PeerClient(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	return b
}

// ssh returns how many ssh processes were started, and how many of them run.
func (b *sshBox) ssh(t *testing.T) (started, running int) {
	t.Helper()
	files, err := os.ReadDir(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if pid, err := strconv.Atoi(f.Name()); err == nil {
			started++
			if syscall.Kill(pid, 0) == nil {
				running++
			}
		}
	}
	return started, running
}

// kill ends the ssh process of the tunnel. While away, a new one doesn't get to
// the machine.
func (b *sshBox) kill(t *testing.T, away bool) {
	t.Helper()
	if away {
		if err := os.WriteFile(filepath.Join(b.dir, "away"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tunnel, ok := b.tunnels.Get(b.id)
	if !ok {
		t.Fatal("no tunnel")
	}
	if err := syscall.Kill(tunnel.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still waiting for ", what)
		}
	}
}

// opening waits until a second ssh process runs, which doesn't get through.
func (b *sshBox) opening(t *testing.T) {
	t.Helper()
	eventually(t, "a new ssh process", func() bool { started, running := b.ssh(t); return started == 2 && running == 1 })
}

// The ssh process of a machine ends, as after a network change. The peer comes
// back by itself, without a request, over one new tunnel.
func TestPeerOpensItsSSHTunnelAgain(t *testing.T) {
	b := newSSHBox(t, false)
	b.kill(t, false)
	eventually(t, "the connection over a new tunnel", func() bool { started, _ := b.ssh(t); return started > 1 && b.peer.State() == client.StateConnected })
	if _, err := b.peer.DaemonInfo(t.Context()); err != nil {
		t.Error(err)
	}
	if started, running := b.ssh(t); started != 2 || running != 1 {
		t.Errorf("%d ssh processes were started, and %d run", started, running)
	}
}

// Whatever stops the peer while it opens its tunnel ends that ssh process too.
func TestStoppedPeerLeavesNoSSH(t *testing.T) {
	off := false
	for name, stop := range map[string]func(*sshBox) error{
		"disconnect": func(b *sshBox) error { _, err := b.mgr.Disconnect(context.Background(), b.id); return err },
		"disable": func(b *sshBox) error {
			_, err := b.mgr.UpdateHost(context.Background(), protocol.HostUpdateParams{ID: b.id, Enabled: &off})
			return err
		},
		"close": func(b *sshBox) error { return b.mgr.Close() },
	} {
		for _, away := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, away %t", name, away), func(t *testing.T) {
				b := newSSHBox(t, false)
				b.kill(t, away)
				if away {
					b.opening(t)
				} else {
					eventually(t, "the connection over a new tunnel", func() bool { started, _ := b.ssh(t); return started > 1 && b.peer.State() == client.StateConnected })
				}
				if err := stop(b); err != nil {
					t.Fatal(err)
				}
				if started, running := b.ssh(t); started != 2 || running != 0 {
					t.Errorf("%d ssh processes were started, and %d run", started, running)
				}
			})
		}
	}
}

// keyRefused reports whether err comes from a refused key, and says only where the
// user finds that.
func keyRefused(err error) bool {
	cause := err
	for cause != nil && !strings.Contains(cause.Error(), "Permission denied") {
		cause = errors.Unwrap(cause)
	}
	return cause != nil && err.Error() == "Box can't be reached from the hub. Settings > Machines & sandboxes shows why"
}

// ssh may ask the user for a key each time. So once it got no login, the
// background leaves the machine alone until a request, but not after another failure.
func TestOnlyARequestAsksForTheKeyAgain(t *testing.T) {
	b := newSSHBox(t, false)
	fail := func(reason string) {
		if err := os.WriteFile(filepath.Join(b.dir, "fail"), []byte(reason), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	started := func() int { n, _ := b.ssh(t); return n }
	// The background's next attempt, right now.
	background := func() error { return b.peer.RedialNow(t.Context()) }

	fail("ssh: connect to host box.test port 22: No route to host")
	b.kill(t, false)
	eventually(t, "the reason of the first attempt", func() bool {
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
		return err == nil && h.Status == protocol.HostStatusOffline && strings.Contains(h.LastError, "No route to host")
	})
	for range 2 { // An attempt that still runs starts its pause only later.
		before := started()
		eventually(t, "another attempt, as the machine is only away", func() bool {
			b.tunnels.PassTime(5 * time.Minute)
			return background() != nil && started() > before
		})
	}
	fail("me@box.test: Permission denied (publickey).")
	eventually(t, "the reason why it stays away", func() bool {
		b.tunnels.PassTime(5 * time.Minute)
		_ = background()
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
		return err == nil && h.Status == protocol.HostStatusOffline && strings.Contains(h.LastError, "Permission denied (publickey)")
	})
	before := started()
	for range 3 {
		b.tunnels.PassTime(time.Hour)
		if err := background(); !keyRefused(err) {
			t.Errorf("the background's attempt = %v", err)
		}
	}
	if n := started(); n != before {
		t.Errorf("the background started ssh %d times more", n-before)
	}
	if _, err := b.mgr.Connect(t.Context(), b.id); !keyRefused(err) || started() != before+1 {
		t.Errorf("Connect = %v, after %d new ssh processes", err, started()-before)
	}
	hints := b.hints.Load()
	if err := background(); err == nil || started() != before+1 || b.hints.Load() != hints {
		t.Errorf("after a request the background asks again, or sends %d hints: %v", b.hints.Load()-hints, err)
	}
	// Neither does the hub's own polling, also while there is no peer.
	for _, prepare := range []func(){func() {}, func() {
		if _, err := b.mgr.Disconnect(t.Context(), b.id); err != nil {
			t.Fatal(err)
		}
	}} {
		prepare()
		hints := b.hints.Load()
		if _, err := b.mgr.Connect(hosts.Unasked(t.Context()), b.id); !keyRefused(err) || started() != before+1 {
			t.Errorf("the hub's own Connect = %v, after %d new ssh processes", err, started()-before-1)
		}
		if n := b.hints.Load(); n != hints {
			t.Errorf("the hub's own Connect sent %d hints", n-hints)
		}
	}
	if err := os.Remove(filepath.Join(b.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.mgr.Connect(t.Context(), b.id); err != nil {
		t.Errorf("Connect = %v", err)
	}
	// Now that ssh got a login, the background may use it again.
	peer, err := b.mgr.PeerClient(t.Context(), b.id)
	if err != nil {
		t.Fatal(err)
	}
	before = started()
	b.kill(t, false)
	eventually(t, "the connection over a new tunnel", func() bool { return started() > before && peer.State() == client.StateConnected })
}

// A machine that is away, or a question for a key that nobody answers: the
// background's pause doubles, and starts again after a request or a connection.
func TestTheBackgroundsPauseDoubles(t *testing.T) {
	b := newSSHBox(t, false)
	if _, err := b.mgr.Disconnect(t.Context(), b.id); err != nil { // Only this test opens tunnels.
		t.Fatal(err)
	}
	h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
	if err != nil {
		t.Fatal(err)
	}
	open := func(ctx context.Context) (tried bool, err error) {
		before, _ := b.ssh(t)
		_, err = b.tunnels.Open(ctx, b.id, *h.SSH)
		after, _ := b.ssh(t)
		return after > before, err
	}
	background := hosts.Unasked(t.Context())
	failing := filepath.Join(b.dir, "fail")
	const slack = 5 * time.Second // for the real time that passes meanwhile
	for _, first := range []context.Context{background, t.Context()} {
		if err := os.WriteFile(failing, []byte("No route to host"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tried, err := open(first); !tried || err == nil {
			t.Fatalf("the first try: %v, %v", tried, err)
		}
		pauses := []time.Duration{10, 20, 40, 80, 160, 300, 300}
		for i, pause := range pauses {
			b.tunnels.PassTime(pause*time.Second - slack)
			if tried, err := open(background); tried || err == nil || !strings.Contains(err.Error(), "No route") {
				t.Errorf("before the end of pause %d: %v, %v", i, tried, err)
			}
			b.tunnels.PassTime(slack)
			if tried, err := open(background); !tried || err == nil {
				t.Errorf("after pause %d: %v, %v", i, tried, err)
			}
		}
		if first == background { // The next round starts with a request.
			continue
		}
		if err := os.Remove(failing); err != nil {
			t.Fatal(err)
		}
		if tried, err := open(t.Context()); !tried || err != nil {
			t.Errorf("a request during the pause: %v, %v", tried, err)
		}
		if err := b.tunnels.Disconnect(b.id); err != nil {
			t.Fatal(err)
		}
		if tried, err := open(background); !tried || err != nil {
			t.Errorf("after a connection: %v, %v", tried, err)
		}
	}
}

// A refusal elsewhere with the same settings, as in a test of them, doesn't keep
// the background from a tunnel that runs, and an ssh that can't start counts too.
func TestWhatElseThePauseCovers(t *testing.T) {
	b := newSSHBox(t, false)
	h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "fail"), []byte("Permission denied (publickey)."), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.tunnels.Open(t.Context(), "probe", *h.SSH); err == nil {
		t.Fatal("the probe got a tunnel")
	}
	if _, err := b.tunnels.Open(hosts.Unasked(t.Context()), b.id, *h.SSH); err != nil {
		t.Errorf("the tunnel that runs: %v", err)
	}
	if _, err := b.mgr.Connect(hosts.Unasked(t.Context()), b.id); err != nil {
		t.Errorf("the machine that is connected: %v", err)
	}
	runs, _ := b.tunnels.Get(b.id)
	other := *h.SSH
	other.IdentityFile = "/keys/other"
	if _, err := b.tunnels.Open(t.Context(), "probe", other); err == nil {
		t.Fatal("the second probe got a tunnel")
	}
	before, _ := b.ssh(t)
	if _, err := b.tunnels.Open(hosts.Unasked(t.Context()), b.id, other); err == nil {
		t.Error("a tunnel for other settings was used")
	}
	if tunnel, ok := b.tunnels.Get(b.id); !ok || tunnel.PID != runs.PID {
		t.Error("the tunnel that runs was closed")
	}
	if after, _ := b.ssh(t); after != before {
		t.Error("the tunnel for other settings let the background ask")
	}
	none := hosts.NewSSHTunnelManager(hosts.WithSSHBinary(filepath.Join(t.TempDir(), "none")))
	defer none.Close()
	_, first := none.Open(hosts.Unasked(t.Context()), "box", *h.SSH)
	if _, err := none.Open(hosts.Unasked(t.Context()), "box", *h.SSH); first == nil || err != first {
		t.Errorf("without an ssh = %v, and then %v", first, err)
	}
}

// Other settings can bring the login, so the background tries those.
func TestNewSSHSettingsAreTriedAfterARefusal(t *testing.T) {
	b := newSSHBox(t, false)
	if err := os.WriteFile(filepath.Join(b.dir, "fail"), []byte("Permission denied (publickey)."), 0o600); err != nil {
		t.Fatal(err)
	}
	b.kill(t, false)
	eventually(t, "the refusal", func() bool {
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
		return err == nil && strings.Contains(h.LastError, "Permission denied")
	})
	h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	ssh := *h.SSH
	ssh.IdentityFile = "/keys/new"
	if _, err := b.mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: b.id, SSH: &ssh}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the connection", func() bool { return b.peer.State() == client.StateConnected })
}

func TestTheFirstConnectHidesTheLogin(t *testing.T) {
	b := newSSHBox(t, false)
	if _, err := b.mgr.Disconnect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "fail"), []byte("me@box.test: Permission denied (publickey)."), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.mgr.Connect(t.Context(), b.id); !keyRefused(err) {
		t.Errorf("Connect = %v", err)
	}
	if h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id}); err != nil || !strings.Contains(h.LastError, "me@box.test: Permission denied") {
		t.Errorf("the machine's settings say %+v, %v", h, err)
	}
}

// A request that comes while the background's ssh fails gets one of its own.
func TestRequestDuringARefusalAsksAgain(t *testing.T) {
	b := newSSHBox(t, false)
	b.kill(t, true)
	b.opening(t)
	if err := os.WriteFile(filepath.Join(b.dir, "fail"), []byte("Permission denied (publickey)."), 0o600); err != nil {
		t.Fatal(err)
	}
	waits, connected := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		_, err := b.mgr.Connect(inRedialNow{t.Context(), func() { once.Do(func() { close(waits) }) }}, b.id)
		connected <- err
	}()
	<-waits
	if err := os.Remove(filepath.Join(b.dir, "away")); err != nil {
		t.Fatal(err)
	}
	if err := <-connected; !keyRefused(err) {
		t.Errorf("Connect = %v", err)
	}
	if started, _ := b.ssh(t); started != 3 {
		t.Errorf("%d ssh processes were started, want the first, the background's and the request's", started)
	}
}

// inRedialNow is a context that tells when Client.RedialNow waits for it.
type inRedialNow struct {
	context.Context
	waits func()
}

func (c inRedialNow) Done() <-chan struct{} {
	if strings.Contains(string(debug.Stack()), "client.(*Client).RedialNow(") {
		c.waits()
	}
	return c.Context.Done()
}

// A request that comes while the peer opens its tunnel uses that one.
func TestRequestSharesTheOpeningOfATunnel(t *testing.T) {
	b := newSSHBox(t, false)
	b.kill(t, true)
	b.opening(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	waits, connected := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		_, err := b.mgr.Connect(inRedialNow{ctx, func() { once.Do(func() { close(waits) }) }}, b.id)
		connected <- err
	}()
	select {
	case <-waits:
	case err := <-connected:
		t.Fatalf("Connect didn't wait: %v", err)
	case <-ctx.Done():
		t.Fatal("Connect neither waits for the redial nor returns")
	}
	if err := os.Remove(filepath.Join(b.dir, "away")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-connected:
		if err != nil {
			t.Errorf("Connect = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Connect doesn't return")
	}
	if started, running := b.ssh(t); started != 2 || running != 1 {
		t.Errorf("%d ssh processes were started, and %d run", started, running)
	}
}

// The SSH settings of a machine changed. Its peer follows, but sends no login to
// another machine that is there.
func TestPeerFollowsItsSSHSettings(t *testing.T) {
	b := newSSHBox(t, false)
	h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
	if err != nil {
		t.Fatal(err)
	}
	other, err := url.Parse(startTestDaemon(t, "other").URL())
	if err != nil {
		t.Fatal(err)
	}
	var asked, logins atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(other)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked.Add(1)
		if req.URL.Path != "/healthz" || req.Header.Get("Authorization") != "" {
			logins.Add(1)
		}
		proxy.ServeHTTP(w, req)
	}))
	defer front.Close()
	edit := func(target string, port int) {
		ssh := protocol.HostSSHConfig{Target: target, RemotePort: port}
		if _, err := b.mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: b.id, SSH: &ssh}); err != nil {
			t.Fatal(err)
		}
	}
	edit("me@other.test", portOf(t, front.URL))
	b.kill(t, false)
	eventually(t, "the reason why it stays away", func() bool {
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
		return err == nil && h.Status == protocol.HostStatusOffline && strings.Contains(h.LastError, "identity mismatch")
	})
	if asked.Load() == 0 || logins.Load() != 0 || b.peer.State() == client.StateConnected {
		t.Errorf("%d requests and %d logins at another machine, and the peer is %s", asked.Load(), logins.Load(), b.peer.State())
	}
	edit("me@new.test", h.SSH.RemotePort)
	eventually(t, "the connection to its machine", func() bool { return b.peer.State() == client.StateConnected })
	if tunnel, ok := b.tunnels.Get(b.id); !ok || tunnel.Target != "me@new.test" || logins.Load() != 0 {
		t.Errorf("the tunnel leads to %q, after %d logins at another machine", tunnel.Target, logins.Load())
	}
}

// A machine that never said who it is could be another one behind a new tunnel.
// So its peer sends no login there and says why, and a request makes a new one.
func TestUnknownMachineOverSSHWaitsForARequest(t *testing.T) {
	b := newSSHBox(t, true)
	b.kill(t, false)
	eventually(t, "the reason why it stays away", func() bool {
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
		return err == nil && h.Status == protocol.HostStatusOffline && strings.Contains(h.LastError, "connect to it again")
	})
	if _, err := b.mgr.Connect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	if peer, err := b.mgr.PeerClient(t.Context(), b.id); err != nil || peer == b.peer {
		t.Errorf("no new peer: %v", err)
	}
	if _, running := b.ssh(t); running != 1 {
		t.Errorf("%d ssh processes run", running)
	}
}
