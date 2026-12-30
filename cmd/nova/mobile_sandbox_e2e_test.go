//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// boatStub is a Boat provider whose only VM is an already running daemon.
type boatStub struct {
	sandbox.Adapter
	vm       *server.Server
	edge     *httptest.Server // the provider's proxy before vm
	staged   atomic.Value
	launched atomic.Bool
	creating chan struct{}
	gate     chan struct{} // holds Create until closed
}

func (b *boatStub) ID() protocol.SandboxProviderID { return protocol.SandboxProviderBoat }
func (b *boatStub) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Available: true}
}
func (b *boatStub) ValidateCredentials(context.Context, map[string]string) (protocol.SandboxCredentialStatus, error) {
	return protocol.SandboxCredentialStatus{Configured: true, AuthMethod: "oauth"}, nil
}
func (b *boatStub) instance(name string) protocol.SandboxInstance {
	return protocol.SandboxInstance{ID: "vm-1", ProviderID: protocol.SandboxProviderBoat, Name: name, State: sandbox.StateRunning, Arch: "amd64", HTTPURL: b.edge.URL, WSURL: "ws" + strings.TrimPrefix(b.edge.URL, "http") + "/ws"}
}
func (b *boatStub) Create(_ context.Context, _ map[string]string, p protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	close(b.creating)
	<-b.gate
	return b.instance(p.Name), nil
}
func (b *boatStub) List(context.Context, map[string]string) ([]protocol.SandboxInstance, error) {
	return []protocol.SandboxInstance{b.instance("")}, nil
}
func (b *boatStub) Get(context.Context, map[string]string, string) (protocol.SandboxInstance, error) {
	return b.instance(""), nil
}
func (b *boatStub) Delete(context.Context, map[string]string, string) error { return nil }
func (b *boatStub) Exec(ctx context.Context, _ map[string]string, _ string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	switch token := p.Env[lifecycle.EnvRemoteToken]; {
	case token != "":
		b.staged.Store(token)
	case strings.Contains(p.Command, `nohup "$NOVAD_BIN" daemon`): // From now on, the VM's daemon takes the token.
		if b.launched.Swap(true) {
			return protocol.SandboxExecResult{}, errors.New("this stub never drops a token, so it can launch only once")
		}
		_, err := b.vm.Store().CreateRemoteToken(ctx, "bootstrap", b.staged.Load().(string), protocol.ScopeFull)
		return protocol.SandboxExecResult{}, err
	case strings.Contains(p.Command, ".result"):
		return protocol.SandboxExecResult{Stdout: "replaced"}, nil
	}
	return protocol.SandboxExecResult{Stdout: "nova-token-staged"}, nil // confirms the token's write
}
func (b *boatStub) Endpoint(context.Context, map[string]string, string, int) (sandbox.EndpointInfo, error) {
	return sandbox.EndpointInfo{
		Transport: sandbox.EndpointDirect, HTTPURL: b.edge.URL, WSURL: "ws" + strings.TrimPrefix(b.edge.URL, "http") + "/ws",
		Headers: map[string]string{"Cookie": boatCookie},
	}, nil
}

// boatCookie lets a request through the provider's proxy. It is no login for the
// daemon behind that.
const boatCookie = "_port_auth=made-up"

func startBoatEdge(t *testing.T, vm *server.Server) *httptest.Server {
	target, err := url.Parse(vm.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != boatCookie {
			http.Error(w, "the provider wants its cookie", http.StatusUnauthorized)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	return edge
}

// A phone launches a project thread on Boat and loses its connection during
// setup. The hub finishes the launch, and the phone comes back to the thread,
// answers its approval request and reads the reply.
func TestMobileBoatLaunchEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", bin)

	base := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	work, bare := filepath.Join(base, "work"), filepath.Join(base, "bare.git")
	run("init", "-b", "main", work)
	run("-C", work, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "init")
	run("clone", "--bare", work, bare)
	run("-C", work, "remote", "add", "origin", "https://example.com/acme/app.git")
	gitCfg := filepath.Join(base, "gitconfig")
	if err := os.WriteFile(gitCfg, []byte("[url \""+bare+"\"]\n\tinsteadOf = https://example.com/acme/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gitCfg)
	t.Setenv("HOME", base)

	vm := startMockDaemon(t, provider.MockTurnScript{
		Requests:   []provider.MockRequestScript{{Kind: protocol.RequestKindPermission, Title: "Run ls", ToolName: "Bash", Command: "ls"}},
		TextChunks: []string{"Hello from the VM"}, Outcome: "settled", StepDelay: 100 * time.Millisecond,
	})
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		sandbox.CredAuthMethod: "oauth", sandbox.CredAccessToken: "tok", sandbox.CredRefreshToken: "ref",
		sandbox.CredOAuthLogin: "t", sandbox.CredOAuthEmail: "t@boat.dev",
	}); err != nil {
		t.Fatal(err)
	}
	boat := &boatStub{vm: vm, edge: startBoatEdge(t, vm), creating: make(chan struct{}), gate: make(chan struct{})}
	hub, err := server.New(server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", Version: "0.1.0-test",
		Registry:  provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(secrets, boat),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	hubAddr := strings.TrimPrefix(hub.URL(), "http://")
	proxy := newDroppableProxy(t, hubAddr)
	backend := newClientBackend(dialDaemon(t, hub, proxy.ln.Addr().String()))
	backend.cliUpdateInitialDelay = -1
	var queue uiQueue
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	st.ActiveHub = state.HubProfileView{ID: "hub", Name: "My VPS", Kind: "remote", Active: true}
	st.Connection = state.ConnConnected
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatal(err)
	}
	queue.Drain()
	proj, err := backend.CreateProject(ctx, protocol.ProjectCreateParams{Name: "app", RootPath: work, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	st.UpsertProject(proj)
	streamCtx, stopStream := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() { defer close(streamDone); _ = backend.RunEventStream(streamCtx, st, st.Sound) }()
	t.Cleanup(func() { stopStream(); <-streamDone })

	sh := mobile.NewShell()
	sh.ComposingNew = true
	sh.DraftHostID = state.CloudProviderHostID(protocol.SandboxProviderBoat)
	sh.DraftProviderID, sh.DraftModelID = "mock", "mock-sonnet"
	sh.DraftProjectID = proj.ID
	sh.DraftText = "Say hello"
	sh.Sync()
	tt := ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
	waitText := func(want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			queue.Drain()
			st.Notify()
			tt.Frame()
			if tt.HasText(want) {
				return
			}
		}
		t.Fatalf("no %q on screen: %q", want, tt.Texts())
	}
	waitText("Cloud · app")
	if err := tt.Click("Send message"); err != nil {
		t.Fatal(err)
	}
	waitText("Setting up Cloud…")

	// The phone sleeps while the VM is made, and wakes once its agent is
	// waiting for an answer.
	<-boat.creating
	proxy.down.Store(true)
	proxy.drop()
	close(boat.gate)
	other := dialDaemon(t, hub, hubAddr)
	for {
		reqs, err := other.RequestList(ctx, protocol.RequestListParams{Status: protocol.RequestStatusPending})
		if err == nil && len(reqs.Requests) > 0 {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("the hub did not finish the launch by itself: %v, %v", reqs, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	proxy.down.Store(false)

	waitText("Allow once")
	waitText("Awake · say-hello")
	tt.Advance(time.Second) // A new card takes no tap at first.
	if err := tt.Click("Allow once"); err != nil {
		t.Fatal(err)
	}
	waitText("Hello from the VM")
	if th, ok := st.FindThread(sh.ActiveThreadID); !ok || th.HostID != "sbx_boat_vm-1" || th.WorktreeMode != "checkout" {
		t.Fatalf("thread = %+v", th)
	}
}
