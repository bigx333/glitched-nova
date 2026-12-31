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
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// sshBox is a hub with a machine reached over SSH.
type sshBox struct {
	id      string
	novad   *server.Server
	mgr     *hosts.Manager
	tunnels *hosts.SSHTunnelManager
	peer    *client.Client
	dir     string // has a file for each ssh process, named by its PID
	hints   atomic.Int32
	silent  atomic.Bool // ssh works, but novad doesn't answer
}

// newSSHBox connects to a machine that says who it is, unless it is legacy.
func newSSHBox(t *testing.T, legacy bool) *sshBox {
	b := addSSHBox(t, legacy)
	if _, err := b.mgr.Connect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	var err error
	if b.peer, err = b.mgr.PeerClient(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	return b
}

func addSSHBox(t *testing.T, legacy bool) *sshBox {
	novad := startTestDaemon(t, "box")
	b := &sshBox{id: novad.HostID(), novad: novad, dir: t.TempDir()}
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if b.silent.Load() {
			panic(http.ErrAbortHandler)
		}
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

// Before the first connection there is no peer to redial. Each watched child
// asks for one, even when the previous child's ssh just found no novad.
func TestSubagentPollsShareThePauseWhenOnlySSHAnswers(t *testing.T) {
	b := addSSHBox(t, false)
	b.silent.Store(true)
	background := hosts.Unasked(t.Context())
	poll := func(host, child string, want int) {
		t.Helper()
		before, _ := b.ssh(t)
		_, err := b.mgr.ProxyRPC(background, host, "subagent.peer", protocol.IDParams{ID: child})
		if !errors.Is(err, client.ErrNotSent) {
			t.Fatalf("poll %s: %v", child, err)
		}
		if started, running := b.ssh(t); started-before != want || running != 0 {
			t.Fatalf("poll %s: %d new ssh starts, want %d, and %d still running", child, started-before, want, running)
		}
	}
	poll(b.id, "one", 1)
	const slack = 5 * time.Second // for the real time that passes meanwhile
	for _, seconds := range []time.Duration{10, 20, 40, 80, 160, 300, 300} {
		hints := b.hints.Load()
		poll(b.id, "two", 0)
		b.tunnels.PassTime(seconds*time.Second - slack)
		poll(b.id, "one", 0)
		if b.hints.Load() != hints {
			t.Fatal("polls during the pause changed the machine's status")
		}
		b.tunnels.PassTime(slack)
		poll(b.id, "two", 1)
	}

	// Another machine gets its own try even with the same ssh settings.
	box, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: b.id})
	if err != nil {
		t.Fatal(err)
	}
	other, err := b.mgr.AddHost(t.Context(), protocol.HostAddParams{Name: "Other", SSH: box.SSH})
	if err != nil {
		t.Fatal(err)
	}
	poll(other.ID, "three", 1)
	poll(b.id, "one", 0)

	// A request can connect right away. Its success clears the long pause.
	b.silent.Store(false)
	if _, err := b.mgr.Connect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	if _, err := b.mgr.Disconnect(t.Context(), b.id); err != nil {
		t.Fatal(err)
	}
	b.silent.Store(true)
	poll(b.id, "one", 1)
	b.silent.Store(false)
	b.tunnels.PassTime(10 * time.Second)
	before, _ := b.ssh(t)
	for range 2 {
		if _, err := b.mgr.ProxyRPC(background, b.id, protocol.MethodDaemonInfo, nil); err != nil {
			t.Fatal(err)
		}
	}
	if started, running := b.ssh(t); started != before+1 || running != 1 {
		t.Errorf("after recovery: %d new ssh starts and %d still running", started-before, running)
	}
}

// Returning to an old address or reusing a host ID must not revive a long
// pause, even when the next attempt also finds no novad.
func TestSSHPauseBelongsToTheCurrentMachine(t *testing.T) {
	for _, change := range []string{"change address", "remove and add again"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			b := addSSHBox(t, false)
			b.silent.Store(true)
			box, err := b.mgr.GetHost(ctx, protocol.HostGetParams{ID: b.id})
			if err != nil {
				t.Fatal(err)
			}
			poll := func(want int) {
				t.Helper()
				before, _ := b.ssh(t)
				if _, err := b.mgr.Connect(hosts.Unasked(ctx), b.id); err == nil {
					t.Fatal("connected to a silent machine")
				}
				if after, _ := b.ssh(t); after-before != want {
					t.Fatalf("got %d new ssh starts, want %d", after-before, want)
				}
			}
			for range 6 {
				b.tunnels.PassTime(5 * time.Minute)
				poll(1)
			}
			poll(0)
			switch change {
			case "change address":
				edit := func(ssh protocol.HostSSHConfig) {
					t.Helper()
					if _, err := b.mgr.UpdateHost(ctx, protocol.HostUpdateParams{ID: b.id, SSH: &ssh}); err != nil {
						t.Fatal(err)
					}
				}
				edit(*box.SSH)
				poll(0) // Saving the same settings keeps the pause.
				other := *box.SSH
				other.Target = "me@other.test"
				edit(other)
				poll(1)
				b.tunnels.PassTime(5 * time.Minute)
				edit(*box.SSH)
				poll(1)
				b.tunnels.PassTime(10 * time.Second)
				poll(1) // The old address starts again at ten seconds.
				// Even two edits between polls discard the previous pause.
				edit(other)
				edit(*box.SSH)
			case "remove and add again":
				if err := b.mgr.RemoveHost(ctx, b.id); err != nil {
					t.Fatal(err)
				}
				if _, err := b.mgr.AddHost(ctx, protocol.HostAddParams{ID: b.id, Name: box.Name, SSH: box.SSH}); err != nil {
					t.Fatal(err)
				}
			}
			poll(1)
			poll(0)
			b.tunnels.PassTime(10 * time.Second)
			poll(1)
		})
	}
}

// The hub starts with a watch for a child on another machine. While the
// background waits to retry, opening that thread can bring the machine back.
func TestWatchReceivesResultAfterSSHPause(t *testing.T) {
	ctx := t.Context()
	b := addSSHBox(t, false)
	hub, err := server.New(server.Config{DataDir: t.TempDir(), Hosts: b.mgr, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	parent, err := hub.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := hub.Engine().DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, HostID: b.id, Prompt: "report from box"})
	if err != nil {
		t.Fatal(err)
	}
	child := draft.Thread
	if _, err := b.novad.Store().ImportSubagentDraft(ctx, child); err != nil {
		t.Fatal(err)
	}
	peer := b.novad.Engine()
	parent.WorktreeMode, parent.WorktreePath = "scratch", t.TempDir()
	if _, err := peer.StartSubagent(peer.PeerParentContext(ctx, parent), protocol.SubagentStartParams{
		ParentThreadID: parent.ID, Ref: child.ID, Placement: protocol.SubagentPlacementShared,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store().SetPeerActive(ctx, child.ID, true); err != nil {
		t.Fatal(err)
	}

	b.silent.Store(true)
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first unsuccessful poll", func() bool {
		h, err := b.mgr.GetHost(ctx, protocol.HostGetParams{ID: b.id})
		return err == nil && h.Status == protocol.HostStatusError
	})
	b.silent.Store(false)
	if _, err := b.mgr.Connect(hosts.Unasked(ctx), b.id); err == nil {
		t.Fatal("the watcher's failure didn't pause background connections")
	}
	if _, err := b.mgr.ProxyRPC(ctx, b.id, protocol.MethodThreadGet, protocol.IDParams{ID: child.ID}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the child's result", func() bool {
		items, _ := hub.Store().ListTurnItems(ctx, parent.ID, "")
		for _, item := range items {
			if item.Kind == protocol.TurnItemKindNotification && strings.Contains(item.OutputPreview, "mock reply: "+child.Subagent.Prompt) {
				return true
			}
		}
		return false
	})
	if ids, err := hub.Store().ActivePeerSubagents(ctx); err != nil || len(ids) != 0 {
		t.Errorf("after the report, still watching %v: %v", ids, err)
	}
	if started, running := b.ssh(t); started != 2 || running != 1 {
		t.Errorf("ssh started %d times, %d still running", started, running)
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
