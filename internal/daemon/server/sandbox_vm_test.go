package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// sandboxVM is a daemon that stands in for a cloud sandbox. It runs in its own
// process with its own data directory and home folder, so that destroy can take
// it away as a provider does: without a shutdown, a last sync or a goodbye.
//
// Use startHubWithVM for tests of what a hub knows about its sandboxes. A test
// that only needs two daemons, and never loses one, is faster with two
// startTestServer calls and newMockSandboxAdapter.
type sandboxVM struct {
	dir  string // everything on the machine's disk
	cli  *client.Client
	info vmInfo

	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Reader
}

// vmInfo is what the daemon process tells the test that started it.
type vmInfo struct {
	HTTPURL, WSURL, Token string
}

// vmConfig is what the test tells the daemon process.
type vmConfig struct {
	DataDir   string
	Providers vmProviders
}

// vmProviders are the mock providers on a sandbox, by ID. Every turn of a
// provider goes by its script.
type vmProviders map[string]provider.MockTurnScript

// vmPatience is how long tests wait for something that has to happen. It only
// matters when it doesn't, so it is long enough for a very busy machine.
const vmPatience = 2 * time.Minute

const vmConfigEnv = "NOVA_TEST_SANDBOX_VM"

func (vm *sandboxVM) dataDir() string { return filepath.Join(vm.dir, "nova") }

// startSandboxVM starts a daemon whose threads run on mock providers.
func startSandboxVM(t *testing.T, providers vmProviders) *sandboxVM {
	t.Helper()
	vm := &sandboxVM{dir: t.TempDir()}
	home := filepath.Join(vm.dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	shareNativeLibraries(t, home)
	cfg, err := json.Marshal(vmConfig{DataDir: vm.dataDir(), Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	vm.cmd = exec.Command(os.Args[0], "-test.run=^TestSandboxVMProcess$")
	// Nothing else from this machine, such as credentials, belongs on the VM.
	vm.cmd.Env = []string{
		vmConfigEnv + "=" + string(cfg), "PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + t.TempDir(),
		"GIT_AUTHOR_NAME=VM", "GIT_AUTHOR_EMAIL=vm@nova.local", "GIT_COMMITTER_NAME=VM", "GIT_COMMITTER_EMAIL=vm@nova.local",
	}
	vm.cmd.Stderr = os.Stderr
	stdout, err := vm.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if vm.stdin, err = vm.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := vm.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.kill)
	// The process says one line once it is up. Anything else is a test failure.
	// Killing it ends its output, and with that the reads below.
	late := time.AfterFunc(vmPatience, func() { _ = vm.cmd.Process.Kill() })
	defer late.Stop()
	vm.out = bufio.NewReader(stdout)
	line, _ := vm.out.ReadString('\n')
	if err := json.Unmarshal([]byte(line), &vm.info); err != nil {
		_ = vm.cmd.Process.Kill()
		rest, _ := io.ReadAll(vm.out)
		t.Fatalf("the sandbox daemon did not start: %s%s", line, rest)
	}
	vm.cli = newClientAt(t, vm.info.HTTPURL, vm.info.WSURL, vm.info.Token, protocol.ScopeFull)
	return vm
}

// shareNativeLibraries gives a home folder this user's cache of the libraries
// that MyGo downloads, such as SQLite. Otherwise each VM would fetch its own.
func shareNativeLibraries(t *testing.T, home string) {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	inHome := filepath.Join(home, ".cache")
	if runtime.GOOS == "darwin" {
		inHome = filepath.Join(home, "Library", "Caches")
	}
	if err := os.MkdirAll(inHome, 0o700); err != nil {
		t.Fatal(err)
	}
	// MyGo makes no folder through a link that leads nowhere.
	shared := filepath.Join(cache, "mygo")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	// Destroying the VM removes the link and not what it points to.
	if err := os.Symlink(shared, filepath.Join(inHome, "mygo")); err != nil {
		t.Fatal(err)
	}
}

// kill ends the process at once. The daemon gets no chance to react.
func (vm *sandboxVM) kill() {
	_ = vm.cmd.Process.Kill()
	_ = vm.cmd.Wait()
}

// TestSandboxVMProcess is not a test. It is the daemon of startSandboxVM.
func TestSandboxVMProcess(t *testing.T) {
	raw := os.Getenv(vmConfigEnv)
	if raw == "" {
		t.Skip("only runs as the process of startSandboxVM")
	}
	var cfg vmConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	var adapters []provider.ProviderAdapter
	for id, script := range cfg.Providers {
		adapter := provider.NewMockAdapter(script)
		adapter.SetDriverID(id)
		adapters = append(adapters, adapter)
	}
	srv, err := server.New(server.Config{
		SandboxGitHub: captaintest.InSandbox(t),
		DataDir:       cfg.DataDir, ListenAddr: "127.0.0.1:0", Version: "0.1.0-test",
		Registry:                provider.NewRegistry(adapters...),
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(vmInfo{srv.URL(), srv.WSURL(), srv.Tokens().Full}); err != nil {
		t.Fatal(err)
	}
	// The test kills this process. If the test itself dies, its end of the pipe
	// closes, and the daemon must not stay behind.
	// Each line until then is a launch by the hub's bootstrap, with a token. The
	// answer, once novad takes it, is a line too: what went wrong, if anything.
	launches := newMockSandboxAdapter(t, "", nil)
	for lines := bufio.NewScanner(os.Stdin); lines.Scan(); {
		launches.stagedTokens["vm"] = lines.Text()
		if err := launches.startWithStagedToken(context.Background(), "vm", srv.Store()); err != nil {
			fmt.Print(err)
		}
		fmt.Println()
	}
	os.Exit(0)
}

// vmProvider is the mock sandbox provider with a VM behind its sandbox.
type vmProvider struct {
	*mockSandboxAdapter
	vm *sandboxVM
}

func (p *vmProvider) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	inst, err := p.mockSandboxAdapter.Create(ctx, creds, params)
	if err != nil {
		return inst, err
	}
	ep := p.edgeEndpoint(p.vm.info.HTTPURL)
	inst.HTTPURL, inst.WSURL = ep.HTTPURL, ep.WSURL
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sandboxes[inst.ID] = inst
	return inst, nil
}

func (p *vmProvider) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if strings.Contains(params.Command, `nohup "$NOVAD_BIN" daemon`) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, err := fmt.Fprintln(p.vm.stdin, p.stagedTokens[id]); err != nil {
			return protocol.SandboxExecResult{}, err
		}
		if answer, err := p.vm.out.ReadString('\n'); err != nil || answer != "\n" {
			return protocol.SandboxExecResult{}, fmt.Errorf("the launch failed: %s%w", answer, err)
		}
		return protocol.SandboxExecResult{}, nil
	}
	return p.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

func (p *vmProvider) Endpoint(ctx context.Context, creds map[string]string, id string, _ int) (sandbox.EndpointInfo, error) {
	if _, err := p.Get(ctx, creds, id); err != nil {
		return sandbox.EndpointInfo{}, err
	}
	return p.edgeEndpoint(p.vm.info.HTTPURL), nil
}

// hubWithVM is a hub in the test's own process, connected to one sandbox.
type hubWithVM struct {
	hub     *server.Server
	hubDir  string
	cli     *client.Client // of the hub, as the app connects
	vm      *sandboxVM
	hostID  string // of the sandbox, on the hub
	sandbox string
	cloud   *vmProvider
}

func startHubWithVM(t *testing.T, providers vmProviders) *hubWithVM {
	t.Helper()
	h := &hubWithVM{hubDir: t.TempDir()}
	h.cloud = &vmProvider{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)}
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: h.hubDir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_vm")
	hub, err := server.New(server.Config{
		DataDir: h.hubDir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(creds, h.cloud), NovadBinaryPath: stubNovadBinary(t),
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	h.hub, h.cli = hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	h.vm = startSandboxVM(t, providers)
	h.cloud.vm = h.vm
	created, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "vm"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	h.hostID, h.sandbox = created.Host.ID, created.Sandbox.ID
	return h
}

// destroyVM makes the machine vanish: its process, its disk and its record at
// the provider. The hub isn't told, and finds out by asking the provider, as it
// does from time to time.
func (h *hubWithVM) destroyVM(t *testing.T) {
	t.Helper()
	h.vm.kill()
	if err := os.RemoveAll(h.vm.dir); err != nil {
		t.Fatal(err)
	}
	h.cloud.mu.Lock()
	delete(h.cloud.sandboxes, h.sandbox)
	h.cloud.mu.Unlock()
	if _, err := h.cloud.Get(t.Context(), nil, h.sandbox); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("the provider still has the sandbox: %v", err)
	}
	eventually(t, vmPatience, func() bool {
		if _, err := h.cli.SandboxList(t.Context(), protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true}); err != nil {
			return false
		}
		host, err := h.hub.Store().GetHost(t.Context(), h.hostID)
		return err == nil && host.Sandbox != nil && host.Sandbox.SandboxState == sandbox.StateDeleted
	}, "the hub did not notice that the sandbox is gone")
}
