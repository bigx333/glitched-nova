package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// mockSandboxAdapter implements sandbox.Adapter, sandbox.Forker, and sandbox.Snapshotter
// for deterministic E2E server tests without external network or Docker dependencies.
type mockSandboxAdapter struct {
	edgesMu  sync.Mutex
	edges    map[string]*httptest.Server // the proxies of edgeEndpoint, by the address behind them
	onFile   atomic.Pointer[func()]      // runs before an attachment goes through one of them
	onStart  atomic.Pointer[func()]      // runs before a sandbox wakes
	onDelete atomic.Pointer[func()]      // runs when the provider receives a delete
	onStop   atomic.Pointer[func()]      // runs in the middle of a stop

	mu               sync.Mutex
	providerID       protocol.SandboxProviderID
	targetServer     *server.Server
	targetServers    []*server.Server
	sandboxTargets   map[string]*server.Server
	sandboxes        map[string]protocol.SandboxInstance
	snapshots        []protocol.SandboxSnapshot
	startCalls       atomic.Int32
	knocks           atomic.Int32 // requests to the machines, through edgeEndpoint
	stopCalls        atomic.Int32
	failStop         atomic.Bool
	failGet          atomic.Bool
	missed           atomic.Pointer[func()] // runs once, after Get found nothing
	failDelete       atomic.Bool
	deleteTimeout    atomic.Bool
	deleteCalls      atomic.Int32
	execCalls        atomic.Int32
	deletedIDs       []string
	lastCreateParams protocol.SandboxCreateParams
	nextSeq          int
	stagedTokens     map[string]string // by sandbox
	activeTokens     map[string]string // their records in novad's store
}

// stubNovadBinary writes a fake novad binary so BootstrapNovad uploads it
// instead of cross-compiling cmd/novad or downloading libSqlitecore.
func stubNovadBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(path, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatalf("write stub novad binary: %v", err)
	}
	return path
}

func newMockSandboxAdapter(t *testing.T, providerID protocol.SandboxProviderID, target *server.Server) *mockSandboxAdapter {
	t.Helper()
	m := &mockSandboxAdapter{
		edges:          make(map[string]*httptest.Server),
		providerID:     providerID,
		targetServer:   target,
		sandboxTargets: make(map[string]*server.Server),
		sandboxes:      make(map[string]protocol.SandboxInstance),
		stagedTokens:   make(map[string]string),
		activeTokens:   make(map[string]string),
	}
	t.Cleanup(func() {
		m.edgesMu.Lock()
		defer m.edgesMu.Unlock()
		for _, edge := range m.edges {
			edge.Close()
		}
	})
	return m
}

func (m *mockSandboxAdapter) targetForSandboxLocked(id string) *server.Server {
	if srv, ok := m.sandboxTargets[id]; ok && srv != nil {
		return srv
	}
	return m.targetServer
}

func (m *mockSandboxAdapter) ID() protocol.SandboxProviderID { return m.providerID }

func seedMockBoatOAuth(t *testing.T, secrets *sandbox.SecretStore, token string) {
	t.Helper()
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		sandbox.CredAuthMethod:   "oauth",
		sandbox.CredAccessToken:  token,
		sandbox.CredRefreshToken: "ref_" + token,
		sandbox.CredOAuthLogin:   "boat-tester",
		sandbox.CredOAuthEmail:   "tester@boat.dev",
	}); err != nil {
		t.Fatalf("seedMockBoatOAuth: %v", err)
	}
}

func (m *mockSandboxAdapter) Info() protocol.SandboxProviderInfo {
	isBoat := m.providerID == protocol.SandboxProviderBoat
	return protocol.SandboxProviderInfo{
		ID:          m.providerID,
		Name:        "Boat.dev (Mock)",
		Description: "Mock cloud sandbox adapter for E2E tests",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     !isBoat,
			SupportsOAuth:      isBoat,
			SupportsStopResume: true,
			SupportsFork:       true,
			SupportsSnapshots:  true,
			SupportsPortProxy:  true,
			Sizes: []protocol.SandboxSizeSpec{
				{ID: "small", Label: "Small", VCPU: 2, MemoryMB: 2048},
				{ID: "default", Label: "Default", VCPU: 4, MemoryMB: 4096, Default: true},
			},
		},
	}
}

func (m *mockSandboxAdapter) ValidateCredentials(_ context.Context, creds map[string]string) (protocol.SandboxCredentialStatus, error) {
	key := strings.TrimSpace(creds[sandbox.CredAPIKey])
	if m.providerID == protocol.SandboxProviderBoat {
		key = sandbox.BoatBearerToken(creds)
	}
	if key == "" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Error:      "missing credentials",
		}, sandbox.ErrMissingCredentials
	}
	if key == "bad-key" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Error:      "unauthorized",
		}, sandbox.ErrUnauthorized
	}
	valid := true
	hint := sandbox.MaskSecret(key)
	source := "file"
	authMethod := "api_key"
	if m.providerID == protocol.SandboxProviderBoat {
		hint = "boat-tester (tester@boat.dev)"
		source = "oauth"
		authMethod = "oauth"
	}
	return protocol.SandboxCredentialStatus{
		Configured: true,
		Source:     source,
		AuthMethod: authMethod,
		MaskedHint: hint,
		Valid:      &valid,
	}, nil
}

func (m *mockSandboxAdapter) Create(_ context.Context, _ map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastCreateParams = params
	m.nextSeq++
	id := fmt.Sprintf("sbx-%d", m.nextSeq)
	name := strings.TrimSpace(params.Name)
	if name == "" {
		name = "mock-" + id
	}
	size := params.Size
	if size == "" {
		size = "default"
	}
	target := m.targetServer
	if len(m.targetServers) > 0 {
		target = m.targetServers[0]
		m.targetServers = m.targetServers[1:]
		if m.sandboxTargets == nil {
			m.sandboxTargets = make(map[string]*server.Server)
		}
		m.sandboxTargets[id] = target
	}
	now := time.Now().UTC()
	inst := protocol.SandboxInstance{
		ID:         id,
		ProviderID: m.providerID,
		Name:       name,
		State:      sandbox.StateRunning,
		Size:       size,
		Image:      params.Image,
		SnapshotID: params.SnapshotID,
		Platform:   runtime.GOOS,
		Arch:       runtime.GOARCH,
		WorkDir:    "/workspace",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if target != nil {
		ep := m.edgeEndpoint(target.URL())
		inst.HTTPURL, inst.WSURL = ep.HTTPURL, ep.WSURL
	}
	m.sandboxes[id] = inst
	return inst, nil
}

func (m *mockSandboxAdapter) List(_ context.Context, _ map[string]string) ([]protocol.SandboxInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.SandboxInstance, 0, len(m.sandboxes))
	for _, sb := range m.sandboxes {
		out = append(out, sb)
	}
	return out, nil
}

func (m *mockSandboxAdapter) Get(_ context.Context, _ map[string]string, id string) (protocol.SandboxInstance, error) {
	if m.failGet.Load() {
		return protocol.SandboxInstance{}, errors.New("provider unreachable")
	}
	m.mu.Lock()
	sb, ok := m.sandboxes[id]
	m.mu.Unlock()
	if !ok {
		if f := m.missed.Swap(nil); f != nil {
			(*f)()
		}
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	return sb, nil
}

func (m *mockSandboxAdapter) Start(_ context.Context, _ map[string]string, id string) (protocol.SandboxInstance, error) {
	m.startCalls.Add(1)
	if wait := m.onStart.Load(); wait != nil {
		(*wait)()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb, ok := m.sandboxes[id]
	if !ok {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	sb.State = sandbox.StateRunning
	sb.UpdatedAt = time.Now().UTC()
	m.sandboxes[id] = sb
	return sb, nil
}

func (m *mockSandboxAdapter) Stop(ctx context.Context, _ map[string]string, id string) (protocol.SandboxInstance, error) {
	m.stopCalls.Add(1)
	if f := m.onStop.Load(); f != nil {
		(*f)()
	}
	if err := ctx.Err(); err != nil {
		return protocol.SandboxInstance{}, err
	}
	if m.failStop.Load() {
		return protocol.SandboxInstance{}, errors.New("engine unreachable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb, ok := m.sandboxes[id]
	if !ok {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	sb.State = sandbox.StateStopped
	sb.UpdatedAt = time.Now().UTC()
	m.sandboxes[id] = sb
	return sb, nil
}

func (m *mockSandboxAdapter) Delete(_ context.Context, _ map[string]string, id string) error {
	if f := m.onDelete.Load(); f != nil {
		(*f)()
	}
	if m.deleteTimeout.Load() {
		return context.DeadlineExceeded
	}
	if m.failDelete.Load() {
		return &sandbox.APIError{Provider: m.providerID, StatusCode: 403, Message: "provider unavailable"}
	}
	m.deleteCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedIDs = append(m.deletedIDs, id)
	if _, ok := m.sandboxes[id]; !ok {
		return sandbox.ErrSandboxNotFound
	}
	delete(m.sandboxes, id)
	return nil
}

var stepMark = regexp.MustCompile(`^echo (nova-step-\S+)\n`)

func (m *mockSandboxAdapter) Exec(ctx context.Context, _ map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	m.execCalls.Add(1)
	if mark := stepMark.FindStringSubmatch(params.Command); mark != nil { // sandbox.execTogether
		var out strings.Builder
		for _, step := range strings.Split(params.Command, "echo "+mark[1]+"\n")[1:] {
			one := params
			if one.Command = step; !strings.Contains(step, `"$`+lifecycle.EnvRemoteToken+`" > `) {
				one.Env = nil
			} else if params.Env[lifecycle.EnvRemoteToken] == "" {
				return protocol.SandboxExecResult{}, errors.New("no token")
			}
			if strings.Contains(step, "\ncat ") && strings.Contains(step, "/host-id") {
				one.Command = "cat /host-id"
			}
			res, err := m.Exec(ctx, nil, id, one)
			m.execCalls.Add(-1)
			if err != nil {
				return res, err
			}
			fmt.Fprintf(&out, "%[1]s\n%[2]s%[1]s %[3]d\n", mark[1], res.Stdout, res.ExitCode)
			if res.ExitCode != 0 {
				break
			}
		}
		return protocol.SandboxExecResult{Stdout: out.String()}, nil
	}
	m.mu.Lock()
	_, ok := m.sandboxes[id]
	target := m.targetForSandboxLocked(id)
	m.mu.Unlock()
	if !ok {
		return protocol.SandboxExecResult{}, sandbox.ErrSandboxNotFound
	}
	if token := params.Env[lifecycle.EnvRemoteToken]; token != "" {
		m.mu.Lock()
		m.stagedTokens[id] = token
		m.mu.Unlock()
		return protocol.SandboxExecResult{Stdout: "nova-token-staged\n"}, nil // as the command that writes it
	}
	if strings.Contains(params.Command, `nohup "$NOVAD_BIN" daemon`) && target != nil {
		if err := m.startWithStagedToken(ctx, id, target.Store()); err != nil {
			return protocol.SandboxExecResult{}, err
		}
	}
	if strings.Contains(params.Command, ".result") {
		return protocol.SandboxExecResult{Stdout: "replaced"}, nil // as the new novad
	}
	if strings.HasPrefix(params.Command, "cat ") && strings.HasSuffix(params.Command, "/host-id") && target != nil {
		return protocol.SandboxExecResult{Stdout: target.HostID() + "\n"}, nil
	}
	if strings.HasPrefix(params.Command, "curl -q -fsS -m 4") && target != nil { // sandbox.AskNovad
		resp, err := http.Get(target.URL() + "/healthz")
		if err != nil {
			return protocol.SandboxExecResult{ExitCode: 7}, nil
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return protocol.SandboxExecResult{Stdout: string(body)}, err
	}
	if strings.Contains(params.Command, askPort) {
		if target == nil {
			return protocol.SandboxExecResult{Stdout: "nova-port:nobody\n"}, nil
		}
		return protocol.SandboxExecResult{Stdout: "nova-port:novad\n"}, nil
	}
	return protocol.SandboxExecResult{
		ExitCode: 0,
		Stdout:   "exec:" + params.Command,
	}, nil
}

func (m *mockSandboxAdapter) Endpoint(_ context.Context, _ map[string]string, id string, _ int) (sandbox.EndpointInfo, error) {
	m.mu.Lock()
	_, ok := m.sandboxes[id]
	target := m.targetForSandboxLocked(id)
	m.mu.Unlock()
	if !ok {
		return sandbox.EndpointInfo{}, sandbox.ErrSandboxNotFound
	}
	if target == nil {
		return sandbox.EndpointInfo{}, errors.New("no target server configured")
	}
	ep := m.edgeEndpoint(target.URL())
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stagedTokens[id] == "" { // No bootstrap gave novad a token, so the provider has to log in.
		ep.Headers["X-Nova-Token"] = target.Tokens().Full
	}
	return ep, nil
}

// startWithStagedToken makes the sandbox's novad take its staged token instead
// of the one before, as a launch does. Sandboxes can share one novad here.
func (m *mockSandboxAdapter) startWithStagedToken(ctx context.Context, id string, novad *store.Store) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, active, err := novad.ValidateRemoteToken(ctx, m.stagedTokens[id]); err != nil || active {
		return err
	}
	if old := m.activeTokens[id]; old != "" {
		if err := novad.RevokeRemoteToken(ctx, old); err != nil {
			return err
		}
	}
	rec, err := novad.CreateRemoteToken(ctx, "bootstrap", m.stagedTokens[id], protocol.ScopeFull)
	m.activeTokens[id] = rec.ID
	return err
}

// edgeEndpoint is the address of novad behind the provider's proxy. That lets
// only requests with its own cookie through, which is no login for novad.
func (m *mockSandboxAdapter) edgeEndpoint(novadURL string) sandbox.EndpointInfo {
	const cookie = "_port_auth=made-up"
	m.edgesMu.Lock()
	defer m.edgesMu.Unlock()
	edge := m.edges[novadURL]
	if edge == nil {
		target, err := url.Parse(novadURL)
		if err != nil {
			panic(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ErrorLog = log.New(io.Discard, "", 0)
		edge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m.knocks.Add(1)
			if r.Header.Get("Cookie") != cookie {
				http.Error(w, "the provider wants its cookie", http.StatusUnauthorized)
				return
			}
			if wait := m.onFile.Load(); wait != nil && strings.HasPrefix(r.URL.Path, "/api/attachments") {
				(*wait)()
			}
			proxy.ServeHTTP(w, r)
		}))
		m.edges[novadURL] = edge
	}
	return sandbox.EndpointInfo{
		Transport: sandbox.EndpointDirect, HTTPURL: edge.URL, WSURL: "ws" + strings.TrimPrefix(edge.URL, "http") + "/ws",
		Headers: map[string]string{"Cookie": cookie},
	}
}

func (m *mockSandboxAdapter) Fork(_ context.Context, _ map[string]string, id, name string) (protocol.SandboxInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orig, ok := m.sandboxes[id]
	if !ok {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	m.nextSeq++
	forkID := fmt.Sprintf("sbx-%d", m.nextSeq)
	cp := orig
	cp.ID = forkID
	cp.HostID = ""
	if strings.TrimSpace(name) != "" {
		cp.Name = name
	} else {
		cp.Name = orig.Name + "-fork"
	}
	cp.CreatedAt = time.Now().UTC()
	cp.UpdatedAt = cp.CreatedAt
	if len(m.targetServers) > 0 {
		target := m.targetServers[0]
		m.targetServers = m.targetServers[1:]
		m.sandboxTargets[forkID] = target
		cp.HTTPURL, cp.WSURL = target.URL(), target.WSURL()
	}
	m.sandboxes[forkID] = cp
	return cp, nil
}

func (m *mockSandboxAdapter) CreateSnapshot(_ context.Context, _ map[string]string, sandboxID, name string) (protocol.SandboxSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sandboxes[sandboxID]; !ok {
		return protocol.SandboxSnapshot{}, sandbox.ErrSandboxNotFound
	}
	snap := protocol.SandboxSnapshot{
		ID:         "snap-" + name,
		ProviderID: m.providerID,
		SandboxID:  sandboxID,
		Name:       name,
		Status:     "ready",
		CreatedAt:  time.Now().UTC(),
	}
	m.snapshots = append(m.snapshots, snap)
	return snap, nil
}

func (m *mockSandboxAdapter) ListSnapshots(_ context.Context, _ map[string]string) ([]protocol.SandboxSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]protocol.SandboxSnapshot(nil), m.snapshots...), nil
}

func initMultiHostClonedRepos(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	bare := filepath.Join(base, "origin.git")
	repoA := filepath.Join(base, "repo-hub-a")
	repoB := filepath.Join(base, "repo-peer-b")

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Nova Test",
			"GIT_AUTHOR_EMAIL=test@nova.local",
			"GIT_COMMITTER_NAME=Nova Test",
			"GIT_COMMITTER_EMAIL=test@nova.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}

	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(bare, "init", "--bare", "-b", "main")
	if err := os.MkdirAll(repoA, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repoA, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("# MultiHost Repo\n\nLine 1.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoA, "add", "README.md")
	runGit(repoA, "commit", "-m", "initial commit")
	runGit(repoA, "remote", "add", "origin", bare)
	runGit(repoA, "push", "-u", "origin", "main")

	runGit(base, "clone", bare, repoB)
	return repoA, repoB
}

func TestMultiHost_HealthzAuthHeadersAndFailClosedNonLoopback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Fail-closed: non-loopback address without remote auth MUST fail on Start.
	unauthSrv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "0.0.0.0:0",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New unauth non-loopback: %v", err)
	}
	if err := unauthSrv.Start(ctx); err == nil {
		_ = unauthSrv.Shutdown(ctx)
		t.Fatalf("expected non-loopback Start without remote auth to fail closed")
	}

	// 2. RemoteToken configured: accepts BOTH Authorization: Bearer AND X-Nova-Token
	//    (including X-Nova-Token alongside a foreign proxy Authorization header).
	remoteSecret := "static-remote-secret-token-xyz"
	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:     dataDir,
		ListenAddr:  "127.0.0.1:0",
		RemoteToken: remoteSecret,
		Version:     "0.2.0-test",
		Registry:    provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	// Verify /healthz returns persistent HostID, Platform, Arch, and Capabilities.
	resp, err := http.Get(srv.URL() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	var health protocol.HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	resp.Body.Close()

	diskHostID, err := lifecycle.ReadHostID(dataDir)
	if err != nil {
		t.Fatalf("ReadHostID: %v", err)
	}
	if health.HostID == "" || health.HostID != diskHostID || health.HostID != srv.HostID() {
		t.Fatalf("unexpected health.HostID=%q disk=%q srv=%q", health.HostID, diskHostID, srv.HostID())
	}
	if health.Platform != runtime.GOOS || health.Arch != runtime.GOARCH || len(health.Capabilities) == 0 {
		t.Fatalf("unexpected health metadata: %+v", health)
	}

	// Connect via X-Nova-Token while Authorization holds a separate reverse-proxy token!
	cfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           remoteSecret,
		TokenHeader:     "X-Nova-Token",
		ExtraHeaders:    map[string]string{"Authorization": "Bearer edge-proxy-token"},
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{
		StaticConfig: &cfg,
		TokenHeader:  "X-Nova-Token",
		ExtraHeaders: map[string]string{"Authorization": "Bearer edge-proxy-token"},
	})
	if err != nil {
		t.Fatalf("client.New X-Nova-Token: %v", err)
	}
	defer func() { _ = cli.Close() }()
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect with X-Nova-Token failed: %v", err)
	}
	info, err := cli.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo: %v", err)
	}
	if info.HostID != srv.HostID() || info.Platform != runtime.GOOS {
		t.Fatalf("unexpected DaemonInfo: %+v", info)
	}

	// Verify HTTP /api/ws-ticket also accepts X-Nova-Token.
	ticketReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL()+"/api/ws-ticket", nil)
	ticketReq.Header.Set("Authorization", "Bearer foreign-proxy-token")
	ticketReq.Header.Set("X-Nova-Token", remoteSecret)
	ticketResp, err := http.DefaultClient.Do(ticketReq)
	if err != nil {
		t.Fatalf("POST /api/ws-ticket: %v", err)
	}
	ticketResp.Body.Close()
	if ticketResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for X-Nova-Token /api/ws-ticket, got %d", ticketResp.StatusCode)
	}
}

func TestMultiHost_TwoDaemonE2E_PairingProxySandboxAndMoveHost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start Peer B (remote machine daemon) and Peer C (backing our mock sandbox host).
	peerB := startTestServer(t)
	peerC := startTestServer(t)

	// Start Hub A with a mock sandbox adapter backed by Peer C and isolated SecretStore.
	hubDir := t.TempDir()
	mockAdapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peerC)
	// The fork must have its own daemon. Deleting it successfully keeps
	// that daemon closed and must leave the original available.
	mockAdapter.targetServers = []*server.Server{peerC, startTestSandbox(t)}
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	sbReg := sandbox.NewRegistry(sbSecrets, mockAdapter)

	hubA, err := server.New(server.Config{
		DataDir:         hubDir,
		ListenAddr:      "127.0.0.1:0",
		Version:         "0.2.0-hub",
		BuildID:         "build-hub",
		Registry:        provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:       sbReg,
		NovadBinaryPath: stubNovadBinary(t),
	})
	if err != nil {
		t.Fatalf("server.New Hub A: %v", err)
	}
	if err := hubA.Start(ctx); err != nil {
		t.Fatalf("server.Start Hub A: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = hubA.Shutdown(shutCtx)
	})

	hubClient := newConnectedClient(t, hubA, hubA.Tokens().Full, protocol.ScopeFull)
	peerBClient := newConnectedClient(t, peerB, peerB.Tokens().Full, protocol.ScopeFull)

	// --- 1. Pairing E2E: host.pairCreate on Peer B -> POST /api/pair/redeem via Hub A ---
	pairCode, err := peerBClient.HostPairCreate(ctx, protocol.HostPairCreateParams{
		Label:      "Hub A Pairing",
		TTLSeconds: 300,
	})
	if err != nil {
		t.Fatalf("Peer B HostPairCreate: %v", err)
	}
	if !strings.HasPrefix(pairCode.Code, "NOVA-") || pairCode.HostID != peerB.HostID() {
		t.Fatalf("unexpected pairing code: %+v", pairCode)
	}

	// Redeem via Hub A's host.add with pairCode (calls POST /api/pair/redeem on Peer B).
	pairedHost, err := hubClient.HostAdd(ctx, protocol.HostAddParams{
		Name:      "Peer B Machine",
		Transport: protocol.HostTransportDirect,
		Address:   peerB.URL(),
		PairCode:  strings.ToLower(pairCode.Code),
	})
	if err != nil {
		t.Fatalf("Hub A HostAdd(pairCode): %v", err)
	}
	if pairedHost.ID != peerB.HostID() || !pairedHost.HasToken {
		t.Fatalf("unexpected pairedHost: %+v", pairedHost)
	}

	// Single-use guarantee: re-redeeming the exact same code via HTTP MUST fail (409 Conflict).
	replayBody, _ := json.Marshal(protocol.HostPairRedeemParams{Code: pairCode.Code})
	replayResp, err := http.Post(peerB.URL()+"/api/pair/redeem", "application/json", bytes.NewReader(replayBody))
	if err != nil {
		t.Fatalf("replay POST /api/pair/redeem: %v", err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on pairing code replay, got %d", replayResp.StatusCode)
	}

	// Also verify direct host.pairRedeem RPC works for a fresh code on Peer B.
	pairCode2, err := peerBClient.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "Direct RPC Pair"})
	if err != nil {
		t.Fatalf("Peer B HostPairCreate #2: %v", err)
	}
	redeemRes, err := peerBClient.HostPairRedeem(ctx, protocol.HostPairRedeemParams{Code: pairCode2.Code, Label: "RPC Peer"})
	if err != nil {
		t.Fatalf("Peer B HostPairRedeem RPC: %v", err)
	}
	if redeemRes.Token == "" || redeemRes.HostID != peerB.HostID() {
		t.Fatalf("unexpected HostPairRedeem result: %+v", redeemRes)
	}

	// --- 2. host.test + host.connect + host.list ---
	testRes, err := hubClient.HostTest(ctx, protocol.HostTestParams{ID: pairedHost.ID})
	if err != nil {
		t.Fatalf("Hub A HostTest Peer B: %v", err)
	}
	if !testRes.OK || testRes.HostID != peerB.HostID() {
		t.Fatalf("unexpected HostTest result: %+v", testRes)
	}

	connectedHost, err := hubClient.HostConnect(ctx, pairedHost.ID)
	if err != nil {
		t.Fatalf("Hub A HostConnect Peer B: %v", err)
	}
	if connectedHost.Status != protocol.HostStatusOnline {
		t.Fatalf("expected Peer B online, got %s", connectedHost.Status)
	}

	hostList, err := hubClient.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatalf("Hub A HostList: %v", err)
	}
	if len(hostList.Hosts) != 2 || !hostList.Hosts[0].IsLocal || hostList.Hosts[1].ID != peerB.HostID() {
		t.Fatalf("unexpected HostList: %+v", hostList.Hosts)
	}

	// --- 3. Proxied remote project.create / thread.create / message.send / fs.list / terminal.* + aggregation ---
	repoA, repoB := initMultiHostClonedRepos(t)

	localProj, err := hubClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "SharedRepoLocal",
		RootPath: repoA,
	})
	if err != nil {
		t.Fatalf("ProjectCreate local: %v", err)
	}
	remoteProj, err := hubClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   peerB.HostID(),
		Name:     "SharedRepoRemote",
		RootPath: repoB,
	})
	if err != nil {
		t.Fatalf("ProjectCreate remote: %v", err)
	}
	if remoteProj.HostID != peerB.HostID() {
		t.Fatalf("expected remoteProj.HostID=%s, got %q", peerB.HostID(), remoteProj.HostID)
	}

	// Aggregated project.list returns BOTH local and remote projects!
	allProjs, err := hubClient.ProjectList(ctx, protocol.ProjectListParams{})
	if err != nil {
		t.Fatalf("ProjectList aggregated: %v", err)
	}
	if len(allProjs.Projects) < 2 {
		t.Fatalf("expected >=2 aggregated projects, got %d: %+v", len(allProjs.Projects), allProjs.Projects)
	}
	if !slices.Equal(allProjs.Answered, []string{peerB.HostID()}) {
		t.Fatalf("Peer B answered, but the hub names %q", allProjs.Answered)
	}

	// Aggregated provider.list returns providers from BOTH local and Peer B!
	allProvs, err := hubClient.ProviderList(ctx)
	if err != nil {
		t.Fatalf("ProviderList aggregated: %v", err)
	}
	seenLocalProv, seenRemoteProv := false, false
	for _, pr := range allProvs.Providers {
		if pr.HostID == "local" {
			seenLocalProv = true
		}
		if pr.HostID == peerB.HostID() {
			seenRemoteProv = true
		}
	}
	if !seenLocalProv || !seenRemoteProv {
		t.Fatalf("expected both local and remote providers in aggregated provider.list, got %+v", allProvs.Providers)
	}

	// Remote thread.create via Hub A.
	remoteThread, err := hubClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       peerB.HostID(),
		ProjectID:    remoteProj.ID,
		Title:        "Remote Peer B Thread",
		ProviderID:   "mock",
		ModelID:      "mock-fast",
		WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatalf("ThreadCreate remote: %v", err)
	}
	if remoteThread.HostID != peerB.HostID() {
		t.Fatalf("expected remoteThread.HostID=%s, got %q", peerB.HostID(), remoteThread.HostID)
	}

	// Aggregated thread.list includes remote thread stamped with Peer B's HostID.
	allThreads, err := hubClient.ThreadList(ctx, protocol.ThreadListParams{})
	if err != nil {
		t.Fatalf("ThreadList aggregated: %v", err)
	}
	foundRemote := false
	for _, th := range allThreads.Threads {
		if th.ID == remoteThread.ID && th.HostID == peerB.HostID() {
			foundRemote = true
		}
	}
	if !foundRemote {
		t.Fatalf("expected remoteThread %s in aggregated thread.list, got %+v", remoteThread.ID, allThreads.Threads)
	}

	// Transparent message.send & message.list on remoteThread (no explicit HostID!).
	sendRes, err := hubClient.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: remoteThread.ID,
		Text:     "Hello from Hub A to Peer B",
	})
	if err != nil {
		t.Fatalf("MessageSend remote: %v", err)
	}
	if sendRes.Message == nil {
		t.Fatalf("expected message returned from remote MessageSend")
	}
	msgList, err := hubClient.MessageList(ctx, protocol.MessageListParams{ThreadID: remoteThread.ID, Limit: 20})
	if err != nil {
		t.Fatalf("MessageList remote: %v", err)
	}
	if len(msgList.Messages) == 0 {
		t.Fatalf("expected remote messages, got 0")
	}

	// Proxied fs.list on Peer B.
	fsRes, err := hubClient.FSList(ctx, protocol.FSListParams{
		HostID:   peerB.HostID(),
		RootPath: repoB,
		Depth:    1,
	})
	if err != nil {
		t.Fatalf("FSList remote: %v", err)
	}
	foundReadme := false
	for _, e := range fsRes.Entries {
		if e.Name == "README.md" {
			foundReadme = true
		}
	}
	if !foundReadme {
		t.Fatalf("expected README.md from remote fs.list, got %+v", fsRes.Entries)
	}

	// Proxied terminal.create + terminal.attach + terminal.write + terminal.resize + terminal.close!
	termSess, err := hubClient.TerminalCreate(ctx, protocol.TerminalCreateParams{
		HostID:   peerB.HostID(),
		ThreadID: remoteThread.ID,
		Cwd:      repoB,
		Cols:     80,
		Rows:     24,
	})
	if err != nil {
		t.Fatalf("TerminalCreate remote: %v", err)
	}
	if termSess.HostID != peerB.HostID() {
		t.Fatalf("expected termSess.HostID=%s, got %q", peerB.HostID(), termSess.HostID)
	}
	termStream, err := hubClient.TerminalAttach(ctx, protocol.TerminalAttachParams{
		TerminalID: termSess.ID,
		Cols:       80,
		Rows:       24,
	})
	if err != nil {
		t.Fatalf("TerminalAttach remote: %v", err)
	}
	if _, err := hubClient.TerminalWrite(ctx, protocol.TerminalWriteParams{
		TerminalID: termSess.ID,
		DataBase64: base64.StdEncoding.EncodeToString([]byte("echo MULTIHOST_PTY_OK\n")),
	}); err != nil {
		t.Fatalf("TerminalWrite remote: %v", err)
	}
	if _, err := hubClient.TerminalResize(ctx, protocol.TerminalResizeParams{
		TerminalID: termSess.ID,
		Cols:       100,
		Rows:       30,
	}); err != nil {
		t.Fatalf("TerminalResize remote: %v", err)
	}
	ptyDeadline := time.Now().Add(5 * time.Second)
	var ptyBuf strings.Builder
	for time.Now().Before(ptyDeadline) {
		readCtx, readCancel := context.WithTimeout(ctx, 1*time.Second)
		var ev protocol.TerminalEvent
		ok, _ := termStream.NextContext(readCtx, &ev)
		readCancel()
		if !ok {
			break
		}
		if ev.DataBase64 != "" {
			if raw, derr := base64.StdEncoding.DecodeString(ev.DataBase64); derr == nil {
				ptyBuf.Write(raw)
			}
		}
		if strings.Contains(ptyBuf.String(), "MULTIHOST_PTY_OK") {
			break
		}
	}
	_ = termStream.Cancel()
	if !strings.Contains(ptyBuf.String(), "MULTIHOST_PTY_OK") {
		t.Fatalf("expected echoed marker from proxied remote PTY, got %q", ptyBuf.String())
	}
	if _, err := hubClient.TerminalClose(ctx, termSess.ID); err != nil {
		t.Fatalf("TerminalClose remote: %v", err)
	}

	// --- 4. Sandbox RPCs + HostKindSandbox auto-registration + wake-on-demand ---
	sbProvs, err := hubClient.SandboxProviders(ctx)
	if err != nil {
		t.Fatalf("SandboxProviders: %v", err)
	}
	if len(sbProvs.Providers) != 1 || sbProvs.Providers[0].ID != protocol.SandboxProviderBoat {
		t.Fatalf("unexpected SandboxProviders: %+v", sbProvs.Providers)
	}

	seedMockBoatOAuth(t, sbSecrets, "boat_live_secret_1234567890")
	credStatus, err := hubClient.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		Extra:      map[string]string{sandbox.CredOrg: "e2e-org"},
	})
	if err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}
	if !credStatus.Configured || credStatus.AuthMethod != "oauth" || strings.Contains(credStatus.MaskedHint, "1234567890") {
		t.Fatalf("expected configured redacted credential status, got %+v", credStatus)
	}

	testedCreds, err := hubClient.SandboxTestCredentials(ctx, protocol.SandboxTestCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
	})
	if err != nil || !testedCreds.Configured {
		t.Fatalf("SandboxTestCredentials failed: status=%+v err=%v", testedCreds, err)
	}

	createdSB, err := hubClient.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:    protocol.SandboxProviderBoat,
		Name:          "e2e-boat-box",
		Size:          "small",
		SkipBootstrap: true,
	})
	if err != nil {
		t.Fatalf("SandboxCreate: %v", err)
	}
	if createdSB.Sandbox.ID == "" || createdSB.Host == nil || createdSB.Host.Kind != protocol.HostKindSandbox {
		t.Fatalf("expected sandbox + HostKindSandbox record, got %+v", createdSB)
	}

	// Stop sandbox -> host status transitions to stopped.
	if _, err := hubClient.SandboxStop(ctx, protocol.SandboxActionParams{
		SandboxID: createdSB.Sandbox.ID,
	}); err != nil {
		t.Fatalf("SandboxStop: %v", err)
	}
	stoppedHost, err := hubClient.HostGet(ctx, protocol.HostGetParams{ID: createdSB.Host.ID})
	if err != nil {
		t.Fatalf("HostGet stopped sandbox: %v", err)
	}
	if stoppedHost.Status != protocol.HostStatusStopped {
		t.Fatalf("expected sandbox host stopped, got %s", stoppedHost.Status)
	}

	// Connecting to a stopped sandbox transparently wakes it via SandboxWaker!
	wokenHost, err := hubClient.HostConnect(ctx, createdSB.Host.ID)
	if err != nil {
		t.Fatalf("HostConnect stopped sandbox (auto-wake): %v", err)
	}
	if wokenHost.Status != protocol.HostStatusOnline || mockAdapter.startCalls.Load() < 1 {
		t.Fatalf("expected sandbox woken and online, got status=%s starts=%d", wokenHost.Status, mockAdapter.startCalls.Load())
	}

	// Exercise SandboxStart, SandboxExec, SandboxSnapshotCreate/List, SandboxFork, SandboxDelete.
	if _, err := hubClient.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: createdSB.Sandbox.ID}); err != nil {
		t.Fatalf("SandboxStart: %v", err)
	}
	execRes, err := hubClient.SandboxExec(ctx, protocol.SandboxExecParams{
		SandboxID: createdSB.Sandbox.ID,
		Command:   "uname -a",
	})
	if err != nil || execRes.ExitCode != 0 || execRes.Stdout != "exec:uname -a" {
		t.Fatalf("unexpected SandboxExec result: %+v err=%v", execRes, err)
	}
	snap, err := hubClient.SandboxSnapshotCreate(ctx, protocol.SandboxSnapshotCreateParams{
		SandboxID: createdSB.Sandbox.ID,
		Name:      "base-v1",
	})
	if err != nil || snap.Name != "base-v1" {
		t.Fatalf("unexpected SandboxSnapshotCreate: %+v err=%v", snap, err)
	}
	snapList, err := hubClient.SandboxSnapshotList(ctx, protocol.SandboxSnapshotListParams{
		ProviderID: protocol.SandboxProviderBoat,
	})
	if err != nil || len(snapList.Snapshots) != 1 {
		t.Fatalf("unexpected SandboxSnapshotList: %+v err=%v", snapList, err)
	}
	forkedSB, err := hubClient.SandboxFork(ctx, protocol.SandboxForkParams{
		SandboxID: createdSB.Sandbox.ID,
		Name:      "e2e-boat-fork",
	})
	if err != nil || forkedSB.Sandbox.ID == "" || forkedSB.Host == nil {
		t.Fatalf("unexpected SandboxFork: %+v err=%v", forkedSB, err)
	}
	if _, err := hubClient.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: forkedSB.Sandbox.ID, Confirm: true}); err != nil {
		t.Fatalf("SandboxDelete fork: %v", err)
	}
	if _, err := hubClient.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: createdSB.Sandbox.ID, Confirm: true}); err != nil {
		t.Fatalf("SandboxDelete primary: %v", err)
	}
	sbListAfter, err := hubClient.SandboxList(ctx, protocol.SandboxListParams{})
	if err != nil || len(sbListAfter.Sandboxes) != 0 {
		t.Fatalf("expected 0 sandboxes after delete, got %+v err=%v", sbListAfter, err)
	}

	// --- 5. thread.moveHost E2E (Hub A -> Peer B with dirty patch + todos + archiveSource) ---
	localThread, err := hubClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    localProj.ID,
		Title:        "Migrate To Peer B",
		ProviderID:   "mock",
		ModelID:      "mock-fast",
		WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatalf("ThreadCreate local for moveHost: %v", err)
	}
	todos := []protocol.TodoItem{
		{ID: "todo-1", Title: "Verify remote build", Status: "pending"},
	}
	if _, err := hubClient.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:    localThread.ID,
		Todos: &todos,
	}); err != nil {
		t.Fatalf("ThreadUpdate todos: %v", err)
	}
	modifiedReadme := "# MultiHost Repo\n\nLine 1.\nAdded on Hub A before handoff.\n"
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte(modifiedReadme), 0o644); err != nil {
		t.Fatalf("edit repoA README.md: %v", err)
	}

	moveRes, err := hubClient.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{
		ThreadID:          localThread.ID,
		TargetHostID:      peerB.HostID(),
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	})
	if err != nil {
		t.Fatalf("ThreadMoveHost: %v", err)
	}
	if moveRes.TargetHostID != peerB.HostID() || !moveRes.PatchApplied || moveRes.TargetThread.ID == "" {
		t.Fatalf("unexpected ThreadMoveHost result: %+v", moveRes)
	}
	if len(moveRes.TargetThread.Todos) != 1 || moveRes.TargetThread.Todos[0].Title != "Verify remote build" {
		t.Fatalf("expected transferred todos on target thread, got %+v", moveRes.TargetThread.Todos)
	}

	peerReadme, err := os.ReadFile(filepath.Join(repoB, "README.md"))
	if err != nil {
		t.Fatalf("read repoB README.md: %v", err)
	}
	if string(peerReadme) != modifiedReadme {
		t.Fatalf("expected dirty patch applied on Peer B:\ngot:  %q\nwant: %q", string(peerReadme), modifiedReadme)
	}

	archivedSrc, err := hubClient.ThreadGet(ctx, localThread.ID)
	if err != nil || !archivedSrc.Archived {
		t.Fatalf("expected source thread archived after moveHost, got %+v err=%v", archivedSrc, err)
	}
}

func TestMultiHost_PromptsAndPublishRealtime(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Verify base & Captain system prompts document multi-host and sandbox MCP tools.
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:        "Regular Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	preview, err := cli.ThreadContextPreview(ctx, th.ID)
	if err != nil {
		t.Fatalf("ThreadContextPreview regular: %v", err)
	}
	for _, want := range []string{"host_list", "sandbox_providers", "sandbox_list", "sandbox_create", "sandbox_start", "sandbox_stop", "host_id"} {
		if !strings.Contains(preview.SystemPrompt, want) {
			t.Fatalf("base system prompt missing %q:\n%s", want, preview.SystemPrompt)
		}
	}

	capProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Fleet Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	capTh := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Fleet Captain",
		ProjectID: capProj.ID,
		Meta:      protocol.CaptainMeta{Alias: "fleet"},
	})
	capPreview, err := cli.ThreadContextPreview(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("ThreadContextPreview captain: %v", err)
	}
	for _, want := range []string{"crew_spawn", "host_id", "sandbox_create", "host_list"} {
		if !strings.Contains(capPreview.SystemPrompt, want) {
			t.Fatalf("captain system prompt missing %q:\n%s", want, capPreview.SystemPrompt)
		}
	}

	// Verify Engine.PublishRealtime delivers peer-stamped hints to SubscribeEvents(HostID).
	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		HostID: "remote-peer-42",
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	// Wait until the server registers the subscription on EventPubSub.
	subDeadline := time.Now().Add(2 * time.Second)
	for srv.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	srv.Engine().PublishRealtime(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{
			Table:     protocol.TableThreads,
			Op:        protocol.HintInsert,
			EntityID:  "remote-th-1",
			Scopes:    protocol.HintScopes{HostID: "remote-peer-42", ThreadID: "remote-th-1"},
			Timestamp: time.Now().UTC(),
		},
	})

	readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
	defer readCancel()
	var got protocol.RealtimeEvent
	ok, err := evStream.NextContext(readCtx, &got)
	if !ok || err != nil {
		t.Fatalf("expected fanned-in RealtimeEvent, got ok=%v err=%v", ok, err)
	}
	if got.Hint == nil || got.Hint.EntityID != "remote-th-1" || got.Hint.Scopes.HostID != "remote-peer-42" {
		t.Fatalf("unexpected fanned-in event: %+v", got)
	}
}

type startingSandboxAdapter struct {
	*mockSandboxAdapter
	pollsBeforeReady int
	getCalls         atomic.Int32
	execCalls        atomic.Int32
	failExec         bool
	terminalState    string
}

func (a *startingSandboxAdapter) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	inst, err := a.mockSandboxAdapter.Create(ctx, creds, params)
	if err != nil {
		return inst, err
	}
	inst.State = sandbox.StateStarting
	a.mu.Lock()
	a.sandboxes[inst.ID] = inst
	a.mu.Unlock()
	return inst, nil
}

func (a *startingSandboxAdapter) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	n := int(a.getCalls.Add(1))
	a.mu.Lock()
	defer a.mu.Unlock()
	sb, ok := a.sandboxes[id]
	if !ok {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	if a.terminalState != "" && n >= 1 {
		sb.State = a.terminalState
		sb.LastError = "vm boot crashed"
		a.sandboxes[id] = sb
		return sb, nil
	}
	if n >= a.pollsBeforeReady {
		sb.State = sandbox.StateRunning
		a.sandboxes[id] = sb
	}
	return sb, nil
}

func (a *startingSandboxAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	a.execCalls.Add(1)
	if a.failExec {
		return protocol.SandboxExecResult{ExitCode: 1, Stderr: "novad launch exploded"}, nil
	}
	return a.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

func TestBoatDefaultSizeSkipsSnapshotBuilder(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("fake novad"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", bin)
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", bin)

	type create struct{ Type, From string }
	var mu sync.Mutex
	var requests []create
	boat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /saved-snapshots":
			fmt.Fprint(w, `{"ok":true,"snapshots":[]}`)
		case "GET /me":
			fmt.Fprint(w, `{"ok":true,"user":{"id":"tester"}}`)
		case "POST /sandboxes":
			var req create
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()
			if req.From != "" {
				// Stop at the final request, before bootstrapping the sandbox.
				http.Error(w, "stop before bootstrap", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"builder","state":"ready"}}`)
		case "POST /saved-snapshots":
			fmt.Fprint(w, `{"ok":true,"snapshot":{"status":"ready"}}`)
		case "PUT /sandboxes/builder/files", "POST /sandboxes/builder/commands", "DELETE /sandboxes/builder":
			fmt.Fprint(w, `{"ok":true,"exitCode":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer boat.Close()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, secrets, "boat_builder")
	reg := sandbox.NewRegistry(secrets, &sandbox.BoatAdapter{BaseURL: boat.URL, HTTPClient: boat.Client()})
	reg.AllowBaseEnvInTests = true
	hub := startGitEnvServer(t, server.Config{Sandboxes: reg})
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxDefaultSizes":{"boat":"xlarge"}}`)}); err != nil {
		t.Fatal(err)
	}
	_, err := cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat})
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 || requests[0] != (create{Type: "default"}) || requests[1].Type != "xlarge" || !strings.HasPrefix(requests[1].From, "nova-base-") {
		t.Fatalf("builder and final sandbox requests = %+v, create error = %v", requests, err)
	}
}

func TestSandboxCreateDefaultSize(t *testing.T) {
	const docker = protocol.SandboxProviderDocker
	h := newSandboxHub(t, docker, false)
	info, err := h.cli.DaemonInfo(t.Context())
	if err != nil || !slices.Contains(info.Capabilities, protocol.CapabilitySandboxDefaultSizes) {
		t.Fatalf("hub did not advertise sandbox default sizes: %+v, %v", info, err)
	}
	checkSize := func(want string) {
		t.Helper()
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		if got := h.adapter.lastCreateParams.Size; got != want {
			t.Errorf("provider received size %q, want %q", got, want)
		}
	}
	save := func(patch string) {
		t.Helper()
		if _, err := h.cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(patch)}); err != nil {
			t.Fatal(err)
		}
	}
	create := func(size, want string) {
		t.Helper()
		if _, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: docker, Size: size}); err != nil {
			t.Fatal(err)
		}
		checkSize(want)
	}

	checkSize("") // The original sandbox used the provider's own default.
	save(`{"sandboxDefaultSizes":{"boat":"small"}}`)
	create("", "")
	save(`{"sandboxDefaultSizes":{"docker":"small"}}`)
	h.restart()
	create("", "small")
	create("default", "default")
	save(`{"sandboxDefaultSizes":{"docker":"retired"}}`)
	create("", "")
	if old, err := h.hub.Store().GetSandbox(t.Context(), h.sbID); err != nil || old.Size != "default" {
		t.Fatalf("original sandbox size = %q, %v", old.Size, err)
	}
}

func TestSandboxCreateWaitsForRunningAndSurfacesBootstrapFailure(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Spin up a peer novad server to answer /healthz during BootstrapNovad.
	peer, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-peer",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("peer server.New: %v", err)
	}
	if err := peer.Start(ctx); err != nil {
		t.Fatalf("peer server.Start: %v", err)
	}
	t.Cleanup(func() { _ = peer.Shutdown(context.Background()) })

	// 1. Sandbox starts in StateStarting, transitions to StateRunning after 2 Get() polls,
	//    and then BootstrapNovad succeeds.
	okAdapter := &startingSandboxAdapter{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		pollsBeforeReady:   2,
	}
	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	sbReg := sandbox.NewRegistry(sbSecrets, okAdapter)
	hub, err := server.New(server.Config{
		DataDir:         hubDir,
		ListenAddr:      "127.0.0.1:0",
		Version:         "0.2.0-hub",
		Registry:        provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:       sbReg,
		NovadBinaryPath: stubNovadBinary(t),
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_test_token_1234")

	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "boat-starting-box",
	})
	if err != nil {
		t.Fatalf("SandboxCreate waiting for running: %v", err)
	}
	if okAdapter.getCalls.Load() < 2 {
		t.Fatalf("expected >=2 Get polls waiting for running, got %d", okAdapter.getCalls.Load())
	}
	if okAdapter.execCalls.Load() == 0 {
		t.Fatalf("expected BootstrapNovad to run Exec calls after sandbox reached running")
	}
	if created.Sandbox.State != sandbox.StateRunning {
		t.Fatalf("expected sandbox state running, got %q", created.Sandbox.State)
	}
	if created.Host == nil || !created.Host.HasToken {
		t.Fatalf("expected host persisted with HasToken=true, got %+v", created.Host)
	}

	// 2. When BootstrapNovad fails, SandboxCreate MUST return a clear RPC error instead of
	//    swallowing it, AND must still persist the sandbox so the user can see/delete it.
	okAdapter.failExec = true
	okAdapter.getCalls.Store(0)
	okAdapter.execCalls.Store(0)

	_, bootErr := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "boat-broken-bootstrap",
	})
	if bootErr == nil {
		t.Fatalf("expected SandboxCreate to fail when BootstrapNovad fails, got nil")
	}
	if !strings.Contains(bootErr.Error(), "failed to set up novad") {
		t.Fatalf("expected clear bootstrap error message, got: %v", bootErr)
	}

	// Verify the failed-bootstrap sandbox was still persisted in store for visibility/deletion.
	listed, err := cli.SandboxList(ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat})
	if err != nil {
		t.Fatalf("SandboxList after failed bootstrap: %v", err)
	}
	foundBroken := false
	for _, sb := range listed.Sandboxes {
		if sb.Name == "boat-broken-bootstrap" {
			foundBroken = true
			if sb.LastError == "" {
				t.Fatalf("expected persisted failed sandbox to record LastError")
			}
		}
	}
	if !foundBroken {
		t.Fatalf("expected failed-bootstrap sandbox to be persisted in store, got %+v", listed.Sandboxes)
	}
}

func TestSandboxCreateEphemeralFailureCleansUpRemoteAndStore(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	peer := startTestServer(t)
	adapter := &startingSandboxAdapter{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		pollsBeforeReady:   1,
		failExec:           true,
	}

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	sbReg := sandbox.NewRegistry(sbSecrets, adapter)
	hub, err := server.New(server.Config{
		DataDir:    hubDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-hub",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:  sbReg,
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_ephemeral_test_1234")

	dummyBin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(dummyBin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatalf("write dummy novad bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", dummyBin)

	// 1. Ephemeral bootstrap failure: deletes remote sandbox, persists NO sandbox/host rows, returns clear error.
	_, bootErr := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "ephemeral-broken-bootstrap",
		Ephemeral:  true,
	})
	if bootErr == nil {
		t.Fatalf("expected ephemeral SandboxCreate to fail when BootstrapNovad fails")
	}
	if !strings.Contains(bootErr.Error(), "failed to set up novad") || !strings.Contains(bootErr.Error(), "novad launch exploded") {
		t.Fatalf("expected clear bootstrap error with diagnostic, got: %v", bootErr)
	}
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected adapter.Delete to be called once on ephemeral bootstrap failure, got %d", adapter.deleteCalls.Load())
	}
	if listed, err := cli.SandboxList(ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat}); err != nil || len(listed.Sandboxes) != 0 {
		t.Fatalf("expected 0 persisted sandboxes after ephemeral bootstrap failure, got %+v err=%v", listed, err)
	}
	if hostsRes, err := cli.HostList(ctx, protocol.HostListParams{}); err != nil || len(hostsRes.Hosts) != 1 || !hostsRes.Hosts[0].IsLocal {
		t.Fatalf("expected only local host after ephemeral bootstrap failure, got %+v err=%v", hostsRes, err)
	}
	if _, statErr := os.Stat(filepath.Join(hubDir, "host-secrets.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no persisted host secrets after ephemeral failure, statErr=%v", statErr)
	}

	// 2. Ephemeral waitForSandboxRunning failure also cleans up remote sandbox and leaves no rows.
	adapter.failExec = false
	adapter.terminalState = sandbox.StateError
	adapter.getCalls.Store(0)

	_, waitErr := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "ephemeral-boot-crash",
		Ephemeral:  true,
	})
	if waitErr == nil {
		t.Fatalf("expected ephemeral SandboxCreate to fail when sandbox enters error state")
	}
	if !strings.Contains(waitErr.Error(), "failed to reach running state") || !strings.Contains(waitErr.Error(), "vm boot crashed") {
		t.Fatalf("expected clear wait failure error, got: %v", waitErr)
	}
	if adapter.deleteCalls.Load() != 2 {
		t.Fatalf("expected adapter.Delete to be called for crashed ephemeral sandbox, got %d", adapter.deleteCalls.Load())
	}
	if listed, err := cli.SandboxList(ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat}); err != nil || len(listed.Sandboxes) != 0 {
		t.Fatalf("expected 0 persisted sandboxes after ephemeral wait failure, got %+v err=%v", listed, err)
	}
	if hostsRes, err := cli.HostList(ctx, protocol.HostListParams{}); err != nil || len(hostsRes.Hosts) != 1 || !hostsRes.Hosts[0].IsLocal {
		t.Fatalf("expected only local host after ephemeral wait failure, got %+v err=%v", hostsRes, err)
	}

	// 3. Server SkipSandboxBootstrap forwards SkipBootstrap: true on params passed to adapter.Create.
	skipAdapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer)
	skipHubDir := t.TempDir()
	skipSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         skipHubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	skipHub, err := server.New(server.Config{
		DataDir:              skipHubDir,
		ListenAddr:           "127.0.0.1:0",
		Version:              "0.2.0-hub",
		Registry:             provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:            sandbox.NewRegistry(skipSecrets, skipAdapter),
		SkipSandboxBootstrap: true,
	})
	if err != nil {
		t.Fatalf("skipHub server.New: %v", err)
	}
	if err := skipHub.Start(ctx); err != nil {
		t.Fatalf("skipHub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = skipHub.Shutdown(context.Background()) })

	skipCli := newConnectedClient(t, skipHub, skipHub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, skipSecrets, "boat_live_skip_test_1234")
	if _, err := skipCli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "skip-bootstrap-box",
	}); err != nil {
		t.Fatalf("skipCli SandboxCreate: %v", err)
	}
	skipAdapter.mu.Lock()
	forwardedSkip := skipAdapter.lastCreateParams.SkipBootstrap
	skipAdapter.mu.Unlock()
	if !forwardedSkip {
		t.Fatalf("expected SkipSandboxBootstrap=true to set SkipBootstrap=true on create params passed to registry")
	}
	if skipAdapter.execCalls.Load() != 0 {
		t.Fatalf("expected no BootstrapNovad Exec calls when SkipSandboxBootstrap=true, got %d", skipAdapter.execCalls.Load())
	}
}

func TestEphemeralSandbox_ThreadDeleteTeardownAndNonEphemeralPreservation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peerEph := startTestServer(t)
	peerManual := startTestServer(t)
	peerDead := startTestServer(t)

	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)
	adapter.targetServers = []*server.Server{peerEph, peerManual, peerDead}

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:              hubDir,
		ListenAddr:           "127.0.0.1:0",
		Version:              "0.2.0-hub",
		Registry:             provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:            sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap: true,
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_lifecycle_1234")

	// 1. Ephemeral sandbox with 2 threads: deleting 1st preserves sandbox, deleting 2nd tears it down.
	ephSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "eph-two-threads",
		Ephemeral:  true,
	})
	if err != nil || ephSB.Host == nil {
		t.Fatalf("SandboxCreate ephemeral: %+v err=%v", ephSB, err)
	}
	t1, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       ephSB.Host.ID,
		Title:        "Eph Thread 1",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t1: %v", err)
	}
	t2, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       ephSB.Host.ID,
		Title:        "Eph Thread 2",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t2: %v", err)
	}

	// Only both of them take the sandbox along, and one question can say so first.
	for want, ids := range [][]string{{t1.ID}, {t1.ID, t2.ID}} {
		var goes protocol.ThreadDeletePreviewResult
		if err := cli.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: ids}, &goes); err != nil || len(goes.Sandboxes) != want {
			t.Fatalf("with %d threads: %+v, %v", len(ids), goes, err)
		}
	}
	if _, err := cli.ThreadDelete(ctx, t1.ID); err != nil {
		t.Fatalf("ThreadDelete t1: %v", err)
	}
	if adapter.deleteCalls.Load() != 0 {
		t.Fatalf("expected ephemeral sandbox to stay alive while t2 remains, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID}); err != nil {
		t.Fatalf("expected ephemeral host to remain while t2 exists, err=%v", err)
	}

	// The last one takes the sandbox along, so it needs a confirmation.
	_, refusal := cli.ThreadDelete(ctx, t2.ID)
	yes := agreedThreadDelete(t, t2.ID, refusal)
	if _, err := cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: t2.ID, DeleteSandbox: true, Agreed: []string{"sandbox-delete:another"}}); len(protocol.SandboxDeletesToConfirm(err)) != 1 {
		t.Fatalf("a yes for another sandbox: %v", err)
	}
	if adapter.deleteCalls.Load() != 0 {
		t.Fatalf("sandbox deleted without confirmation")
	}
	if _, err := cli.ThreadDeleteWith(ctx, yes); err != nil {
		t.Fatalf("ThreadDelete t2: %v", err)
	}
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected ephemeral sandbox to tear down after last thread deleted, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID}); err == nil {
		t.Fatalf("expected ephemeral host %s to be removed after last thread deleted", ephSB.Host.ID)
	}
	if sbList, err := cli.SandboxList(ctx, protocol.SandboxListParams{}); err != nil || len(sbList.Sandboxes) != 0 {
		t.Fatalf("expected 0 sandboxes after ephemeral teardown, got %+v err=%v", sbList, err)
	}

	// 2. Non-ephemeral sandbox: deleting its last thread MUST NOT tear down the sandbox.
	manualSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "manual-box",
		Ephemeral:  false,
	})
	if err != nil || manualSB.Host == nil {
		t.Fatalf("SandboxCreate manual: %+v err=%v", manualSB, err)
	}
	t3, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       manualSB.Host.ID,
		Title:        "Manual Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t3: %v", err)
	}
	if _, err := cli.ThreadDelete(ctx, t3.ID); err != nil {
		t.Fatalf("ThreadDelete t3: %v", err)
	}
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected non-ephemeral sandbox NOT to be deleted, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: manualSB.Host.ID}); err != nil {
		t.Fatalf("expected non-ephemeral host to remain after thread delete, err=%v", err)
	}

	// 3. An unreachable daemon can still have a running machine. Only a confirmed stop permits teardown.
	deadSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "eph-dead-box",
		Ephemeral:  true,
	})
	if err != nil || deadSB.Host == nil {
		t.Fatalf("SandboxCreate deadSB: %+v err=%v", deadSB, err)
	}
	t4, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       deadSB.Host.ID,
		Title:        "Dead Sandbox Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t4: %v", err)
	}
	// Shut down backing peer so proxying ThreadDelete fails.
	_ = peerDead.Shutdown(ctx)

	_, err = cli.ThreadDelete(ctx, t4.ID)
	ask := protocol.SandboxDeletesToConfirm(err)
	if len(ask) != 1 || !ask[0].WorkingUnknown || !ask[0].MayLoseMessages() {
		t.Fatalf("ThreadDelete on a dead sandbox = %v, want a warning about lost messages and possible work", err)
	}
	_, err = cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: t4.ID, DeleteSandbox: true, AllowHistoryLoss: true})
	if err == nil || len(protocol.SandboxDeletesToConfirm(err)) != 0 || !strings.Contains(err.Error(), "Update the app") {
		t.Fatalf("an older app should stop asking: %v", err)
	}
	if _, err := cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: t4.ID, Agreed: []string{ask[0].AgreeID()}}); err == nil || !strings.Contains(err.Error(), "Stop the sandbox first") || adapter.deleteCalls.Load() != 1 {
		t.Fatalf("deleted an unreachable running sandbox: %v", err)
	}
	// What the message says works without a connection to it.
	if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{HostID: deadSB.Host.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = cli.ThreadDelete(ctx, t4.ID)
	if _, err := cli.ThreadDeleteWith(ctx, agreedThreadDelete(t, t4.ID, err)); err != nil {
		t.Fatalf("deleting the last thread after a confirmed stop: %v", err)
	}
	if adapter.deleteCalls.Load() != 2 {
		t.Fatalf("expected dead ephemeral sandbox to be torn down, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: deadSB.Host.ID}); err == nil {
		t.Fatalf("expected dead ephemeral host %s to be removed", deadSB.Host.ID)
	}
}

func TestEphemeralSandbox_ThreadArchiveStopsAndWakeReBootstraps(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peerEph := startTestServer(t)
	peerManual := startTestServer(t)

	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)
	adapter.targetServers = []*server.Server{peerEph, peerManual}

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:    hubDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-hub",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:  sandbox.NewRegistry(sbSecrets, adapter),
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	dummyBin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(dummyBin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatalf("write dummy novad bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", dummyBin)

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_archive_wake_1234")

	// Create an ephemeral sandbox with 2 threads.
	ephSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "eph-archive-box",
		Ephemeral:  true,
	})
	if err != nil || ephSB.Host == nil {
		t.Fatalf("SandboxCreate ephemeral: %+v err=%v", ephSB, err)
	}
	t1, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       ephSB.Host.ID,
		Title:        "Archive Thread 1",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t1: %v", err)
	}
	t2, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       ephSB.Host.ID,
		Title:        "Archive Thread 2",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t2: %v", err)
	}

	// Archiving 1 of 2 active threads MUST NOT stop the ephemeral sandbox.
	archived1, err := cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: t1.ID, Value: true})
	if err != nil || !archived1.Archived {
		t.Fatalf("ThreadArchive t1: %+v err=%v", archived1, err)
	}
	if adapter.stopCalls.Load() != 0 {
		t.Fatalf("expected sandbox to keep running while t2 is active, got stopCalls=%d", adapter.stopCalls.Load())
	}

	// Archiving the last active thread MUST stop the ephemeral sandbox and update host/sandbox state.
	archived2, err := cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: t2.ID, Value: true})
	if err != nil || !archived2.Archived {
		t.Fatalf("ThreadArchive t2: %+v err=%v", archived2, err)
	}
	if adapter.stopCalls.Load() != 1 {
		t.Fatalf("expected ephemeral sandbox to stop when 0 active threads remain, got stopCalls=%d", adapter.stopCalls.Load())
	}
	stoppedHost, err := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID})
	if err != nil {
		t.Fatalf("HostGet stopped ephemeral host: %v", err)
	}
	if stoppedHost.Status != protocol.HostStatusStopped {
		t.Fatalf("expected ephemeral host status stopped, got %s", stoppedHost.Status)
	}
	if stoppedHost.Sandbox == nil || len(stoppedHost.Sandbox.CachedThreads) == 0 {
		t.Fatalf("expected stopped ephemeral host to retain cached thread history, got %+v", stoppedHost.Sandbox)
	}
	cachedIDs := make(map[string]bool, len(stoppedHost.Sandbox.CachedThreads))
	for _, cached := range stoppedHost.Sandbox.CachedThreads {
		cachedIDs[cached.ID] = true
	}
	if !cachedIDs[t1.ID] || !cachedIDs[t2.ID] {
		t.Fatalf("expected archived threads cached on stopped host, got %+v", stoppedHost.Sandbox.CachedThreads)
	}
	sbList, err := cli.SandboxList(ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat})
	if err != nil || len(sbList.Sandboxes) != 1 || sbList.Sandboxes[0].State != sandbox.StateStopped {
		t.Fatalf("expected sandbox state stopped, got %+v err=%v", sbList, err)
	}

	// Unarchiving t2 transparently wakes the stopped ephemeral sandbox via wakeSandboxHost,
	// which MUST re-bootstrap novad (Exec calls) and bring the host back online!
	adapter.startCalls.Store(0)
	adapter.execCalls.Store(0)

	reopened, err := cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: t2.ID, Value: false})
	if err != nil || reopened.Archived {
		t.Fatalf("ThreadArchive(false) to wake stopped ephemeral sandbox: %+v err=%v", reopened, err)
	}
	if adapter.startCalls.Load() < 1 {
		t.Fatalf("expected wakeSandboxHost to call adapter.Start, got %d", adapter.startCalls.Load())
	}
	if adapter.execCalls.Load() < 1 {
		t.Fatalf("expected wakeSandboxHost to re-bootstrap novad via Exec, got %d", adapter.execCalls.Load())
	}
	wokenHost, err := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID})
	if err != nil {
		t.Fatalf("HostGet woken host: %v", err)
	}
	if wokenHost.Status != protocol.HostStatusOnline || !wokenHost.HasToken {
		t.Fatalf("expected woken host online with HasToken=true, got %+v", wokenHost)
	}

	// Non-ephemeral sandbox: archiving its only thread MUST NOT stop the sandbox.
	manualSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:    protocol.SandboxProviderBoat,
		Name:          "manual-archive-box",
		Ephemeral:     false,
		SkipBootstrap: true,
	})
	if err != nil || manualSB.Host == nil {
		t.Fatalf("SandboxCreate manual: %+v err=%v", manualSB, err)
	}
	t3, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       manualSB.Host.ID,
		Title:        "Manual Archive Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate t3: %v", err)
	}
	if _, err := cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: t3.ID, Value: true}); err != nil {
		t.Fatalf("ThreadArchive t3: %v", err)
	}
	if adapter.stopCalls.Load() != 1 {
		t.Fatalf("expected non-ephemeral sandbox NOT to stop on archive, got stopCalls=%d", adapter.stopCalls.Load())
	}
}

func TestMultiHost_SandboxCreateEagerConnectAndCaptainFullProxy(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Spin up a backing peer novad server representing a freshly bootstrapped sandbox.
	peer := startTestSandbox(t)
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer)

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:    hubDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-hub",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:  sandbox.NewRegistry(sbSecrets, adapter),
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	dummyBin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(dummyBin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatalf("write dummy novad bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", dummyBin)

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_captain_multihost_1234")

	// 1. Fresh bootstrapped sandbox host connects eagerly and reports online immediately.
	createdSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "captain-box",
	})
	if err != nil || createdSB.Host == nil {
		t.Fatalf("SandboxCreate: %+v err=%v", createdSB, err)
	}
	sbHostID := createdSB.Host.ID
	if createdSB.Host.Status != protocol.HostStatusOnline {
		t.Fatalf("expected freshly bootstrapped sandbox host to connect eagerly and return status=online, got %s", createdSB.Host.Status)
	}

	// Subscribe to realtime events for this newly connected sandbox host BEFORE creating a Captain.
	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		HostID: sbHostID,
	})
	if err != nil {
		t.Fatalf("SubscribeEvents(%s): %v", sbHostID, err)
	}
	defer func() { _ = evStream.Cancel() }()

	// Wait briefly for subscription registration on the Hub pubsub.
	subDeadline := time.Now().Add(2 * time.Second)
	for hub.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Remote CaptainCreate -> immediately visible in CaptainList AND emits fanned-in realtime hint.
	remoteProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   sbHostID,
		Name:     "Sandbox Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate remote: %v", err)
	}
	cap1, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:       sbHostID,
		ProjectID:    remoteProj.ID,
		Title:        "Sandbox Captain Alpha",
		WorktreeMode: "checkout",
		ProviderID:   "mock",
		ModelID:      "mock-fast",
		Meta:         protocol.CaptainMeta{Alias: "alpha"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate remote: %v", err)
	}
	if cap1.HostID != sbHostID || cap1.Kind != protocol.ThreadKindCaptain {
		t.Fatalf("unexpected remote captain: %+v", cap1)
	}

	// Verify realtime hint from the sandbox daemon reached Hub subscribers stamped with sbHostID.
	readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
	var gotHint protocol.RealtimeEvent
	ok, err := evStream.NextContext(readCtx, &gotHint)
	readCancel()
	if !ok || err != nil || gotHint.Hint == nil || gotHint.Hint.Scopes.HostID != sbHostID {
		t.Fatalf("expected fanned-in realtime hint for %s, got ok=%v err=%v ev=%+v", sbHostID, ok, err, gotHint)
	}

	capList, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatalf("CaptainList: %v", err)
	}
	foundCap := false
	for _, c := range capList.Captains {
		if c.ID == cap1.ID && c.HostID == sbHostID {
			foundCap = true
		}
	}
	if !foundCap {
		t.Fatalf("expected remote captain %s (host=%s) in CaptainList, got %+v", cap1.ID, sbHostID, capList.Captains)
	}

	// 3. Remote CaptainUpdate proxies cleanly and stamps HostID.
	newTitle := "Sandbox Captain Alpha Prime"
	newMeta := protocol.CaptainMeta{Alias: "alpha-prime", Description: "Updated remotely"}
	updatedCap, err := cli.CaptainUpdate(ctx, protocol.CaptainUpdateParams{
		ID:    cap1.ID,
		Title: &newTitle,
		Meta:  newMeta,
	})
	if err != nil {
		t.Fatalf("CaptainUpdate remote: %v", err)
	}
	if updatedCap.HostID != sbHostID || updatedCap.Title != newTitle {
		t.Fatalf("unexpected remote CaptainUpdate result: %+v", updatedCap)
	}

	// 4. Remote CaptainCrewAdd / CaptainCrewList / CaptainPromoteThread / CaptainCrewMove / CaptainCrewRemove / CaptainDemote.
	crew1, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       sbHostID,
		Title:        "Remote Crew 1",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate crew1: %v", err)
	}
	// New crew can't run on their Captain's sandbox, but crew from before that
	// rule still can.
	_, err = cli.ThreadCreate(ctx, protocol.ThreadCreateParams{CaptainID: cap1.ID, Title: "Remote Crew 2", WorktreeMode: "scratch"})
	wantRefusal(t, "ThreadCreate crew2 via CaptainID", err, protocol.ErrCodeForbidden, "Captain's own VM")
	if _, err := peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{CaptainID: cap1.ID, Title: "Remote Crew 2", WorktreeMode: "scratch"}); err != nil {
		t.Fatalf("CreateThread crew2: %v", err)
	}
	_, err = cli.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: cap1.ID, ThreadID: crew1.ID})
	wantRefusal(t, "CaptainCrewAdd remote", err, protocol.ErrCodeForbidden, "Captain's own VM")
	if err := peer.Store().AddCaptainCrew(ctx, cap1.ID, crew1.ID); err != nil {
		t.Fatalf("AddCaptainCrew: %v", err)
	}

	crewList, err := cli.CaptainCrewList(ctx, cap1.ID)
	if err != nil {
		t.Fatalf("CaptainCrewList remote: %v", err)
	}
	if len(crewList.Threads) != 2 {
		t.Fatalf("expected 2 remote crew threads, got %+v", crewList.Threads)
	}
	for _, ct := range crewList.Threads {
		if ct.HostID != sbHostID {
			t.Fatalf("expected stamped HostID=%s on remote crew thread %s, got %q", sbHostID, ct.ID, ct.HostID)
		}
	}

	// Promote another remote thread to a second Captain and move crew1 to it.
	cap2Thread, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       sbHostID,
		ProjectID:    remoteProj.ID,
		Title:        "Promoted Remote Captain",
		WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatalf("ThreadCreate cap2Thread: %v", err)
	}
	cap2, err := cli.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{
		ThreadID: cap2Thread.ID,
		Meta:     protocol.CaptainMeta{Alias: "beta"},
	})
	if err != nil {
		t.Fatalf("CaptainPromoteThread remote: %v", err)
	}
	if cap2.HostID != sbHostID || cap2.Kind != protocol.ThreadKindCaptain {
		t.Fatalf("unexpected remote CaptainPromoteThread result: %+v", cap2)
	}

	move := protocol.CaptainCrewMoveParams{FromCaptainID: cap1.ID, ToCaptainID: cap2.ID, ThreadID: crew1.ID}
	_, err = cli.CaptainCrewMove(ctx, move)
	wantRefusal(t, "CaptainCrewMove remote", err, protocol.ErrCodeForbidden, "Captain's own VM")
	if err := peer.Store().MoveCaptainCrew(ctx, move); err != nil {
		t.Fatalf("MoveCaptainCrew: %v", err)
	}
	cap2Crew, err := cli.CaptainCrewList(ctx, cap2.ID)
	if err != nil {
		t.Fatalf("CaptainCrewList cap2: %v", err)
	}
	if len(cap2Crew.Threads) != 1 || cap2Crew.Threads[0].ID != crew1.ID {
		t.Fatalf("expected crew1 moved to cap2, got %+v", cap2Crew.Threads)
	}

	if _, err := cli.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{
		CaptainID: cap2.ID,
		ThreadID:  crew1.ID,
	}); err != nil {
		t.Fatalf("CaptainCrewRemove remote: %v", err)
	}
	cap2CrewAfter, err := cli.CaptainCrewList(ctx, cap2.ID)
	if err != nil {
		t.Fatalf("CaptainCrewList cap2 after remove: %v", err)
	}
	if len(cap2CrewAfter.Threads) != 0 {
		t.Fatalf("expected 0 crew on cap2 after remove, got %+v", cap2CrewAfter.Threads)
	}

	demoted, err := cli.CaptainDemote(ctx, cap2.ID)
	if err != nil {
		t.Fatalf("CaptainDemote remote: %v", err)
	}
	if demoted.HostID != sbHostID || demoted.Kind == protocol.ThreadKindCaptain {
		t.Fatalf("unexpected remote CaptainDemote result: %+v", demoted)
	}

	// 5. Remote Captain Drive RPCs (NOTES.md / AGENTS.md / CREW.md) proxy cleanly to the sandbox daemon.
	vol, err := cli.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: cap1.ID,
		Name:    "Captain Notes",
	})
	if err != nil {
		t.Fatalf("DriveVolumeCreate remote captain: %v", err)
	}
	if _, err := cli.DriveWrite(ctx, protocol.DriveWriteParams{
		VolumeID: vol.ID,
		Path:     "NOTES.md",
		Content:  "# Captain Alpha Notes\nRemote sandbox OK.\n",
		Message:  "init notes",
	}); err != nil {
		t.Fatalf("DriveWrite remote captain: %v", err)
	}
	volsRes, err := cli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: cap1.ID,
	})
	if err != nil || len(volsRes.Volumes) != 2 {
		t.Fatalf("DriveVolumeList remote captain (expected auto-created + explicit volume): %+v err=%v", volsRes, err)
	}
	foundExplicitVol := false
	for _, v := range volsRes.Volumes {
		if v.ID == vol.ID {
			foundExplicitVol = true
			break
		}
	}
	if !foundExplicitVol {
		t.Fatalf("DriveVolumeList remote captain missing explicit volume %q: %+v", vol.ID, volsRes)
	}
	treeRes, err := cli.DriveTree(ctx, protocol.DriveTreeParams{VolumeID: vol.ID})
	if err != nil || len(treeRes.Entries) != 1 || treeRes.Entries[0].Path != "NOTES.md" {
		t.Fatalf("DriveTree remote captain: %+v err=%v", treeRes, err)
	}
	readRes, err := cli.DriveRead(ctx, protocol.DriveReadParams{VolumeID: vol.ID, Path: "NOTES.md"})
	if err != nil || !strings.Contains(readRes.Content, "Remote sandbox OK.") {
		t.Fatalf("DriveRead remote captain: %+v err=%v", readRes, err)
	}
	versRes, err := cli.DriveVersions(ctx, vol.ID)
	if err != nil || len(versRes.Versions) == 0 {
		t.Fatalf("DriveVersions remote captain: %+v err=%v", versRes, err)
	}
}

func TestEphemeralSandbox_NewbornCaptainAutoStartFailureTeardown(t *testing.T) {
	// Not parallel: it relies on short fixed delays, which a busy machine stretches.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peerEph := startTestSandbox(t)
	peerManual := startTestSandbox(t)

	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)
	adapter.targetServers = []*server.Server{peerEph, peerManual}

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:              hubDir,
		ListenAddr:           "127.0.0.1:0",
		Version:              "0.2.0-hub",
		Registry:             provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:            sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap: true,
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_newborn_teardown_1234")

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	subDeadline := time.Now().Add(2 * time.Second)
	for hub.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 1. Ephemeral sandbox: failed newborn Captain auto-deletes itself AND tears down the empty ephemeral sandbox.
	ephSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "eph-broken-captain",
		Ephemeral:  true,
	})
	if err != nil || ephSB.Host == nil {
		t.Fatalf("SandboxCreate ephemeral: %+v err=%v", ephSB, err)
	}

	ephProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   ephSB.Host.ID,
		Name:     "Ephemeral Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate ephemeral: %v", err)
	}
	capEph, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:     ephSB.Host.ID,
		ProjectID:  ephProj.ID,
		Title:      "Sandbox Newborn",
		ProviderID: "nonexistent-sandbox-provider",
		ModelID:    "nonexistent-model",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate remote ephemeral: %v", err)
	}

	// Wait for Hub to receive the error notification delta and tear down the ephemeral sandbox.
	var (
		gotNotif     bool
		gotThreadDel bool
		doneCh       = make(chan struct{})
	)
	go func() {
		defer close(doneCh)
		for !(gotNotif && gotThreadDel) {
			var ev protocol.RealtimeEvent
			ok, _ := evStream.NextContext(ctx, &ev)
			if !ok {
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaNotification && ev.Delta.Notification != nil {
				n := ev.Delta.Notification.Notification
				if n.ThreadID == capEph.ID && n.Kind == "error" && strings.Contains(n.Body, "nonexistent-sandbox-provider") {
					gotNotif = true
				}
			}
			if ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.Op == protocol.HintDelete && ev.Hint.EntityID == capEph.ID {
				gotThreadDel = true
			}
		}
	}()

	select {
	case <-doneCh:
	case <-time.After(6 * time.Second):
		t.Fatalf("timed out waiting for remote newborn captain cleanup events: gotNotif=%v gotThreadDel=%v", gotNotif, gotThreadDel)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if adapter.deleteCalls.Load() == 1 {
			if _, herr := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID}); herr != nil {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected ephemeral sandbox to tear down after failed newborn captain auto-deleted, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, herr := cli.HostGet(ctx, protocol.HostGetParams{ID: ephSB.Host.ID}); herr == nil {
		t.Fatalf("expected ephemeral sandbox host %s to be removed after auto-cleanup", ephSB.Host.ID)
	}
	if sbList, serr := cli.SandboxList(ctx, protocol.SandboxListParams{}); serr != nil || len(sbList.Sandboxes) != 0 {
		t.Fatalf("expected 0 sandboxes after ephemeral teardown, got %+v err=%v", sbList, serr)
	}

	// Error notification must also be persisted in Hub's inbox even after sandbox teardown.
	notifs, err := cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{})
	if err != nil {
		t.Fatalf("SettingsNotificationList on Hub: %v", err)
	}
	foundHubNotif := false
	for _, n := range notifs.Notifications {
		if n.ThreadID == capEph.ID && n.Kind == "error" && strings.Contains(n.Body, "nonexistent-sandbox-provider") {
			foundHubNotif = true
			break
		}
	}
	if !foundHubNotif {
		t.Fatalf("expected error notification mirrored in Hub inbox after sandbox teardown, got %+v", notifs.Notifications)
	}

	// 2. Non-ephemeral sandbox: failed newborn Captain auto-deletes itself, but sandbox stays alive.
	manualSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "manual-broken-captain",
		Ephemeral:  false,
	})
	if err != nil || manualSB.Host == nil {
		t.Fatalf("SandboxCreate manual: %+v err=%v", manualSB, err)
	}
	manualProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   manualSB.Host.ID,
		Name:     "Manual Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate manual: %v", err)
	}
	capManual, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:     manualSB.Host.ID,
		ProjectID:  manualProj.ID,
		Title:      "Manual Sandbox Newborn",
		ProviderID: "nonexistent-manual-provider",
		ModelID:    "nonexistent-model",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate remote manual: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, gerr := cli.ThreadGet(ctx, capManual.ID); gerr != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, gerr := cli.ThreadGet(ctx, capManual.ID); gerr == nil {
		t.Fatalf("expected failed newborn captain %s on non-ephemeral sandbox to be auto-deleted", capManual.ID)
	}
	time.Sleep(150 * time.Millisecond)
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected non-ephemeral sandbox NOT to be torn down, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, herr := cli.HostGet(ctx, protocol.HostGetParams{ID: manualSB.Host.ID}); herr != nil {
		t.Fatalf("expected non-ephemeral sandbox host to remain alive, err=%v", herr)
	}
}

func TestSandboxCreateStreamsSetupProgress(t *testing.T) {
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	peer := startTestServer(t)
	adapter := &startingSandboxAdapter{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		pollsBeforeReady:   2,
	}

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:    hubDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-hub",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:  sandbox.NewRegistry(sbSecrets, adapter),
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_progress_test_1234")

	dummyBin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(dummyBin, []byte("FAKE-NOVAD-PROGRESS"), 0o755); err != nil {
		t.Fatalf("write dummy novad bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", dummyBin)

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	subDeadline := time.Now().Add(2 * time.Second)
	for hub.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	const launchID = "pending-sbx-progress-1"
	var (
		mu       sync.Mutex
		progress []protocol.SetupProgressDelta
	)
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for {
			var ev protocol.RealtimeEvent
			ok, _ := evStream.NextContext(streamCtx, &ev)
			if !ok {
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaSetupProgress && ev.Delta.SetupProgress != nil {
				if ev.Delta.SetupProgress.LaunchID == launchID {
					mu.Lock()
					progress = append(progress, *ev.Delta.SetupProgress)
					mu.Unlock()
				}
			}
		}
	}()

	res, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "progress-sandbox",
		LaunchID:   launchID,
	})
	if err != nil || res == nil || res.Host == nil {
		t.Fatalf("SandboxCreate: res=%+v err=%v", res, err)
	}

	// Wait briefly for buffered realtime events to drain.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(progress)
		lastStep := ""
		if n > 0 {
			lastStep = progress[n-1].Step
		}
		mu.Unlock()
		if lastStep == "connect_host" && n >= 7 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	streamCancel()
	<-streamDone

	mu.Lock()
	got := append([]protocol.SetupProgressDelta(nil), progress...)
	mu.Unlock()

	if len(got) == 0 {
		t.Fatal("expected DeltaSetupProgress events during SandboxCreate, got none")
	}
	for _, ev := range got {
		if ev.LaunchID != launchID {
			t.Fatalf("unexpected LaunchID %q in %+v", ev.LaunchID, ev)
		}
	}

	// Verify ordered progression across wait_running -> bootstrap_novad -> wait_healthz -> connect_host.
	expectedOrder := []struct {
		step  string
		phase string
	}{
		{step: "wait_running", phase: "running"},
		{step: "wait_running", phase: "done"},
		{step: "bootstrap_novad", phase: "running"},
		{step: "bootstrap_novad", phase: "done"},
		{step: "wait_healthz", phase: "running"},
		{step: "wait_healthz", phase: "done"},
		{step: "connect_host", phase: "running"},
	}
	cursor := 0
	for _, ev := range got {
		if cursor < len(expectedOrder) && ev.Step == expectedOrder[cursor].step && ev.Phase == expectedOrder[cursor].phase {
			cursor++
		}
	}
	if cursor != len(expectedOrder) {
		t.Fatalf("expected ordered setup progress %+v, matched %d/%d; got: %+v", expectedOrder, cursor, len(expectedOrder), got)
	}
}

func TestCaptainSandboxLinkedLifecycle(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peer := startTestSandbox(t)
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer)

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:              hubDir,
		ListenAddr:           "127.0.0.1:0",
		Version:              "0.2.0-hub",
		Registry:             provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:            sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap: true,
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	seedMockBoatOAuth(t, sbSecrets, "boat_live_linked_captain_1234")

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	subDeadline := time.Now().Add(2 * time.Second)
	for hub.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	var (
		hintMu        sync.Mutex
		deletedHints  []protocol.HintEvent
		hintCtx, stop = context.WithCancel(ctx)
		hintDone      = make(chan struct{})
	)
	go func() {
		defer close(hintDone)
		for {
			var ev protocol.RealtimeEvent
			ok, _ := evStream.NextContext(hintCtx, &ev)
			if !ok {
				return
			}
			if ev.Hint != nil && ev.Hint.Op == protocol.HintDelete {
				hintMu.Lock()
				deletedHints = append(deletedHints, *ev.Hint)
				hintMu.Unlock()
			}
		}
	}()
	t.Cleanup(func() {
		stop()
		<-hintDone
	})

	// 1. Create a non-ephemeral sandbox and launch a Captain + child crew threads on it.
	createdSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "atlas-box",
		Ephemeral:  false,
	})
	if err != nil || createdSB.Host == nil {
		t.Fatalf("SandboxCreate: %+v err=%v", createdSB, err)
	}
	sbID := createdSB.Sandbox.ID
	sbHostID := createdSB.Host.ID

	sbProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   sbHostID,
		Name:     "Atlas Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate sbProj: %v", err)
	}
	cap1, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:    sbHostID,
		ProjectID: sbProj.ID,
		Title:     "Atlas Captain",
		Meta:      protocol.CaptainMeta{Alias: "atlas"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate cap1: %v", err)
	}
	// Crew from before they had to run elsewhere.
	crew1, err := peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{CaptainID: cap1.ID, Title: "Atlas Crew Worker", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatalf("CreateThread crew1: %v", err)
	}
	crew2, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:         sbHostID,
		ParentThreadID: cap1.ID,
		Title:          "Atlas Side Subagent",
		WorktreeMode:   "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate crew2: %v", err)
	}

	assertConflict := func(label string, err error, wantSubstrs ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected conflict error, got nil", label)
		}
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("%s: expected *protocol.RPCError, got %T (%v)", label, err, err)
		}
		if rpcErr.Code != protocol.ErrCodeConflict {
			t.Fatalf("%s: expected code=%q, got %q (%s)", label, protocol.ErrCodeConflict, rpcErr.Code, rpcErr.Message)
		}
		for _, sub := range wantSubstrs {
			if !strings.Contains(rpcErr.Message, sub) {
				t.Fatalf("%s: expected error %q to contain %q", label, rpcErr.Message, sub)
			}
		}
	}

	// 2. While online, both sandbox.delete and host.remove MUST be rejected with ErrCodeConflict.
	_, err = cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: sbID})
	assertConflict("SandboxDelete online", err, "Atlas Captain", "delete the Captain")

	_, err = cli.HostRemove(ctx, protocol.HostRemoveParams{ID: sbHostID, DeleteSandbox: false})
	assertConflict("HostRemove(DeleteSandbox=false) online", err, "Atlas Captain")

	_, err = cli.HostRemove(ctx, protocol.HostRemoveParams{ID: sbHostID, DeleteSandbox: true})
	assertConflict("HostRemove(DeleteSandbox=true) online", err, "Atlas Captain")

	if adapter.deleteCalls.Load() != 0 {
		t.Fatalf("expected 0 sandbox delete calls while Captain active, got %d", adapter.deleteCalls.Load())
	}

	// 3. Stopping the sandbox MUST NOT bypass the Captain deletion lock (and MUST NOT auto-wake the container).
	if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: sbID}); err != nil {
		t.Fatalf("SandboxStop: %v", err)
	}
	startsBeforeStoppedDelete := adapter.startCalls.Load()

	_, err = cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: sbID})
	assertConflict("SandboxDelete stopped/cached", err, "Atlas Captain")

	_, err = cli.HostRemove(ctx, protocol.HostRemoveParams{ID: sbHostID, DeleteSandbox: true})
	assertConflict("HostRemove stopped/cached", err, "Atlas Captain")

	if adapter.startCalls.Load() != startsBeforeStoppedDelete {
		t.Fatalf("expected stopped sandbox conflict check not to wake container: starts before=%d after=%d", startsBeforeStoppedDelete, adapter.startCalls.Load())
	}

	// 4. Resume sandbox, add a second Captain -> conflict error lists both Captains.
	if _, err := cli.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: sbID}); err != nil {
		t.Fatalf("SandboxStart: %v", err)
	}
	cap2, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:    sbHostID,
		ProjectID: sbProj.ID,
		Title:     "Orion Captain",
		Meta:      protocol.CaptainMeta{Alias: "orion"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate cap2: %v", err)
	}
	_, err = cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: sbID})
	assertConflict("SandboxDelete two captains", err, "2 active Captains", "Atlas Captain", "Orion Captain")

	// Deleting only cap2 keeps the sandbox alive because cap1 is still active.
	if _, err := cli.ThreadDelete(ctx, cap2.ID); err != nil {
		t.Fatalf("ThreadDelete cap2: %v", err)
	}
	if adapter.deleteCalls.Load() != 0 {
		t.Fatalf("expected sandbox kept alive while cap1 remains, got deleteCalls=%d", adapter.deleteCalls.Load())
	}

	// 5. Deleting cap1 (with active child crew1 & crew2!) deletes child crew AND tears down the linked non-ephemeral sandbox + host!
	_, err = cli.ThreadDelete(ctx, cap1.ID)
	assertConflict("ThreadDelete last Captain", err, "atlas-box", "deleteSandbox")
	if adapter.deleteCalls.Load() != 0 {
		t.Fatalf("sandbox deleted without confirmation")
	}
	if _, err := cli.ThreadDeleteWith(ctx, agreedThreadDelete(t, cap1.ID, err)); err != nil {
		t.Fatalf("ThreadDelete cap1: %v", err)
	}
	if adapter.deleteCalls.Load() != 1 {
		t.Fatalf("expected linked sandbox deleted when last Captain deleted, got deleteCalls=%d", adapter.deleteCalls.Load())
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: sbHostID}); err == nil {
		t.Fatalf("expected linked sandbox host %s removed after Captain delete", sbHostID)
	}
	if sbList, err := cli.SandboxList(ctx, protocol.SandboxListParams{}); err != nil || len(sbList.Sandboxes) != 0 {
		t.Fatalf("expected 0 sandboxes after Captain delete, got %+v err=%v", sbList, err)
	}

	// The mock provider leaves the sandbox process around. It must stay
	// closed, with no partial removals, while the hub forgets every chat.
	peerCli := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)
	for _, id := range []string{cap1.ID, crew1.ID, crew2.ID} {
		if _, err := cli.ThreadGet(ctx, id); err == nil {
			t.Fatalf("thread %s is still on the hub", id)
		}
		if _, err := peerCli.ThreadGet(ctx, id); err != nil {
			t.Fatalf("removed thread %s separately from the sandbox: %v", id, err)
		}
	}
	if _, err := peerCli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Late", WorktreeMode: "scratch"}); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
		t.Fatalf("submitted sandbox reopened: %v", err)
	}

	// Verify HintDelete emitted for TableSandboxes and TableHosts.
	deadline := time.Now().Add(3 * time.Second)
	var gotSBHint, gotHostHint bool
	for time.Now().Before(deadline) {
		hintMu.Lock()
		for _, h := range deletedHints {
			if h.Table == protocol.TableSandboxes && h.EntityID == sbID {
				gotSBHint = true
			}
			if h.Table == protocol.TableHosts && h.EntityID == sbHostID {
				gotHostHint = true
			}
		}
		hintMu.Unlock()
		if gotSBHint && gotHostHint {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !gotSBHint || !gotHostHint {
		t.Fatalf("expected TableSandboxes (%v) and TableHosts (%v) HintDelete events", gotSBHint, gotHostHint)
	}
}

func TestDockerAutoSleep_CaptainPassiveReadsAndExplicitWake(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peer := startTestSandbox(t)
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderDocker, peer)

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:                  hubDir,
		ListenAddr:               "127.0.0.1:0",
		Version:                  "0.2.0-hub",
		Registry:                 provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:                sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap:     true,
		SandboxIdleCheckInterval: time.Hour, // driven deterministically via ReapIdleSandboxesOnceForTest
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderDocker,
		APIKey:     "docker_mock_key_1234",
	}); err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}

	// 1. Create an idle-sleeping Docker sandbox and a Captain on it.
	createdSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:     protocol.SandboxProviderDocker,
		Name:           "docker-cap-box",
		AutoStopIdleMs: 80,
	})
	if err != nil || createdSB.Host == nil {
		t.Fatalf("SandboxCreate: %+v err=%v", createdSB, err)
	}
	sbID := createdSB.Sandbox.ID
	sbHostID := createdSB.Host.ID

	sbProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   sbHostID,
		Name:     "Docker Captain Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	capThread, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:    sbHostID,
		ProjectID: sbProj.ID,
		Title:     "Sleepy Captain",
		Meta:      protocol.CaptainMeta{Alias: "sleepy"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}

	if _, err := peer.Store().CreateMessage(ctx, protocol.Message{
		ID: "saved", ThreadID: capThread.ID, Role: protocol.RoleAssistant, Text: "Saved report", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Repeated passive polls (captain.list / thread.list) MUST NOT reset the idle timer.
	// Each reap runs exactly 80ms after idleSince; had any poll (all issued >=10ms
	// later) touched activity, the sandbox would stay under its idle threshold on
	// every attempt. Retrying only absorbs async peer events from setup.
	for deadline := time.Now().Add(5 * time.Second); adapter.stopCalls.Load() == 0 && time.Now().Before(deadline); {
		idleSince := time.Now().UTC()
		time.Sleep(10 * time.Millisecond)
		for i := 0; i < 5; i++ {
			_, _ = cli.CaptainList(ctx)
			_, _ = cli.ThreadList(ctx, protocol.ThreadListParams{})
		}
		hub.ReapIdleSandboxesOnceForTest(ctx, idleSince.Add(80*time.Millisecond))
	}
	if adapter.stopCalls.Load() != 1 {
		t.Fatalf("expected Docker sandbox to auto-sleep once (stopCalls=1), got %d", adapter.stopCalls.Load())
	}

	stoppedHost, err := cli.HostGet(ctx, protocol.HostGetParams{ID: sbHostID})
	if err != nil {
		t.Fatalf("HostGet stopped: %v", err)
	}
	if stoppedHost.Status != protocol.HostStatusStopped {
		t.Fatalf("expected host status stopped, got %q", stoppedHost.Status)
	}
	if stoppedHost.Sandbox == nil || len(stoppedHost.Sandbox.CachedThreads) == 0 {
		t.Fatalf("expected CachedThreads snapshot on sleeping host, got %+v", stoppedHost.Sandbox)
	}
	foundCached := false
	for _, ct := range stoppedHost.Sandbox.CachedThreads {
		if ct.ID == capThread.ID && ct.Kind == protocol.ThreadKindCaptain && ct.HostID == sbHostID {
			foundCached = true
		}
	}
	if !foundCached {
		t.Fatalf("expected Captain %s in Host.Sandbox.CachedThreads, got %+v", capThread.ID, stoppedHost.Sandbox.CachedThreads)
	}

	// 2. While sleeping, captain.list and thread.list STILL return the Captain WITHOUT waking!
	if adapter.startCalls.Load() != 0 {
		t.Fatalf("expected startCalls == 0 before listing, got %d", adapter.startCalls.Load())
	}
	capList, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatalf("CaptainList while sleeping: %v", err)
	}
	foundInCapList := false
	for _, c := range capList.Captains {
		if c.ID == capThread.ID && c.HostID == sbHostID && c.Title == "Sleepy Captain" {
			foundInCapList = true
		}
	}
	if !foundInCapList {
		t.Fatalf("expected sleeping Captain %s in captain.list, got %+v", capThread.ID, capList.Captains)
	}

	thList, err := cli.ThreadList(ctx, protocol.ThreadListParams{})
	if err != nil {
		t.Fatalf("ThreadList while sleeping: %v", err)
	}
	foundInThList := false
	for _, th := range thList.Threads {
		if th.ID == capThread.ID && th.HostID == sbHostID {
			foundInThList = true
		}
	}
	if !foundInThList {
		t.Fatalf("expected sleeping Captain %s in thread.list, got %+v", capThread.ID, thList.Threads)
	}

	projThList, err := cli.ThreadList(ctx, protocol.ThreadListParams{ProjectID: sbProj.ID})
	if err != nil {
		t.Fatalf("ThreadList(ProjectID) while sleeping: %v", err)
	}
	foundInProjList := false
	for _, th := range projThList.Threads {
		if th.ID == capThread.ID {
			foundInProjList = true
		}
	}
	if !foundInProjList {
		t.Fatalf("expected sleeping Captain %s in thread.list(ProjectID), got %+v", capThread.ID, projThList.Threads)
	}

	// Standalone delete while sleeping MUST still be rejected without waking.
	if _, delErr := cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{SandboxID: sbID}); delErr == nil {
		t.Fatalf("expected SandboxDelete while sleeping with cached Captain to fail with conflict")
	}

	if adapter.startCalls.Load() != 0 {
		t.Fatalf("expected listing and conflict check NOT to wake sleeping Docker container, got startCalls=%d", adapter.startCalls.Load())
	}

	// 3. Opening the Captain reads the hub's snapshot. Only Wake connects.
	gotCap, err := cli.ThreadGet(ctx, capThread.ID)
	if err != nil || gotCap.ID != capThread.ID || gotCap.HostID != sbHostID || adapter.startCalls.Load() != 0 {
		t.Fatalf("ThreadGet while sleeping: %+v err=%v starts=%d", gotCap, err, adapter.startCalls.Load())
	}
	scoped, err := cli.ThreadList(ctx, protocol.ThreadListParams{HostID: sbHostID})
	if err != nil || len(scoped.Threads) != 1 || scoped.Threads[0].ID != capThread.ID {
		t.Fatalf("host-scoped sleeping list: %+v err=%v", scoped, err)
	}
	for _, cacheOnly := range []bool{true, false} {
		history, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: capThread.ID, CacheOnly: cacheOnly})
		if err != nil || !history.Cached || len(history.Messages) != 1 || history.Messages[0].Text != "Saved report" {
			t.Fatalf("sleeping history (cacheOnly=%v): %+v err=%v", cacheOnly, history, err)
		}
	}
	for method, params := range map[string]any{
		protocol.MethodFSList:                protocol.FSListParams{HostID: sbHostID, RootPath: sbProj.RootPath},
		protocol.MethodFSRead:                protocol.FSReadParams{HostID: sbHostID, RootPath: sbProj.RootPath, RelPath: "report"},
		protocol.MethodGitDiff:               protocol.GitDiffParams{HostID: sbHostID, ThreadID: capThread.ID},
		protocol.MethodGitLog:                protocol.GitLogParams{HostID: sbHostID, ThreadID: capThread.ID},
		protocol.MethodPRAutopilotGet:        protocol.PRAutopilotParams{ThreadID: capThread.ID},
		protocol.MethodThreadRollbackPreview: protocol.ThreadRollbackParams{ThreadID: capThread.ID},
		protocol.MethodSubagentList:          protocol.SubagentListParams{ParentThreadID: capThread.ID},
	} {
		err := cli.Call(ctx, method, params, nil)
		var rpc *protocol.RPCError
		if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodeUnavailable {
			t.Fatalf("%s while sleeping: want unavailable, got %v", method, err)
		}
	}
	// A thread subscription takes the streaming path through the host manager.
	stream, err := cli.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: capThread.ID})
	if err == nil {
		defer stream.Cancel()
		_, err = stream.NextContext(ctx, nil)
	}
	var rpc *protocol.RPCError
	if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodeUnavailable {
		t.Fatalf("subscribe.thread while sleeping: want unavailable, got %v", err)
	}
	if starts := adapter.startCalls.Load(); starts != 0 {
		t.Fatalf("passive reads started Docker %d times", starts)
	}
	wokenHost, err := cli.HostConnect(ctx, sbHostID)
	if err != nil || adapter.startCalls.Load() != 1 {
		t.Fatalf("Wake: err=%v starts=%d", err, adapter.startCalls.Load())
	}
	if wokenHost.Status != protocol.HostStatusOnline {
		t.Fatalf("expected woken host online, got %q", wokenHost.Status)
	}
	if wokenHost.Sandbox != nil && len(wokenHost.Sandbox.CachedThreads) != 0 {
		t.Fatalf("expected stale CachedThreads cleared after wake, got %+v", wokenHost.Sandbox.CachedThreads)
	}

	// 4. Auto-sleep a second time, then wake transparently via message.send (turn start)!
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(time.Hour))
	if adapter.stopCalls.Load() != 2 {
		t.Fatalf("expected second auto-sleep before message.send wake test, got stopCalls=%d", adapter.stopCalls.Load())
	}
	if h, herr := cli.HostGet(ctx, protocol.HostGetParams{ID: sbHostID}); herr != nil || h.Status != protocol.HostStatusStopped {
		t.Fatalf("expected host stopped after second auto-sleep, got %+v err=%v", h, herr)
	}
	if res, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:   capThread.ID,
		Text:       "Wake up and report status",
		ProviderID: "mock",
		ModelID:    "mock-model",
	}); err != nil || res.Queued == nil || res.Queued.Mode != protocol.QueuedMessageModeWaiting {
		t.Fatalf("MessageSend to sleeping Captain: %+v %v", res, err)
	}
	waitUntil(t, "the message to be delivered", func() bool {
		q, err := cli.MessageQueueList(ctx, capThread.ID)
		return err == nil && len(q.Items) == 0
	})
	if adapter.startCalls.Load() != 2 {
		t.Fatalf("expected transparent wake (startCalls=2) on message.send, got %d", adapter.startCalls.Load())
	}
}

func TestDockerAutoSleep_ActiveRunAndActiveTerminalPreventSleep(t *testing.T) {
	// Not parallel: it relies on short fixed delays, which a busy machine stretches.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Configure peer daemon with a slow mock run so ActiveRuns > 0 persists past the idle threshold.
	slowMock := provider.NewMockAdapter(provider.MockTurnScript{
		StepDelay:  350 * time.Millisecond,
		TextChunks: []string{"working ", "still working ", "done"},
	})
	peer, err := server.New(server.Config{
		SandboxGitHub:           captaintest.InSandbox(t),
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		Version:                 "0.2.0-peer",
		Registry:                provider.NewRegistry(slowMock),
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("peer server.New: %v", err)
	}
	if err := peer.Start(ctx); err != nil {
		t.Fatalf("peer server.Start: %v", err)
	}
	t.Cleanup(func() { _ = peer.Shutdown(context.Background()) })

	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderDocker, peer)
	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:                  hubDir,
		ListenAddr:               "127.0.0.1:0",
		Version:                  "0.2.0-hub",
		Registry:                 provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:                sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap:     true,
		SandboxIdleCheckInterval: time.Hour, // driven deterministically via ReapIdleSandboxesOnceForTest
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderDocker,
		APIKey:     "docker_mock_busy_1234",
	}); err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}

	createdSB, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:     protocol.SandboxProviderDocker,
		Name:           "busy-docker-box",
		AutoStopIdleMs: 80,
	})
	if err != nil || createdSB.Host == nil {
		t.Fatalf("SandboxCreate: %+v err=%v", createdSB, err)
	}
	sbHostID := createdSB.Host.ID

	sbProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		HostID:   sbHostID,
		Name:     "Busy Repo",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	capThread, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		HostID:    sbHostID,
		ProjectID: sbProj.ID,
		Title:     "Busy Captain",
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}

	// Part A: Active run MUST prevent auto-sleep even well past the 80ms idle threshold.
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:   capThread.ID,
		Text:       "Run a slow task",
		ProviderID: "mock",
		ModelID:    "mock-model",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	// Each reap runs an hour past the previous one (and past any real activity),
	// so only the active-run/terminal guards can keep the sandbox awake.
	reapAt := time.Now().UTC()
	reapIdle := func() {
		reapAt = reapAt.Add(time.Hour)
		hub.ReapIdleSandboxesOnceForTest(ctx, reapAt)
	}
	reapUntilStopCalls := func(want int32) {
		deadline := time.Now().Add(5 * time.Second)
		for adapter.stopCalls.Load() < want && time.Now().Before(deadline) {
			reapIdle()
			if adapter.stopCalls.Load() < want {
				time.Sleep(25 * time.Millisecond)
			}
		}
	}

	runStartDeadline := time.Now().Add(2 * time.Second)
	for peer.Engine().ActiveRunCount() == 0 && time.Now().Before(runStartDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if peer.Engine().ActiveRunCount() == 0 {
		t.Fatalf("expected slow run to be active on peer")
	}
	reapIdle()
	if adapter.stopCalls.Load() != 0 {
		t.Fatalf("expected active run to prevent auto-sleep, got stopCalls=%d", adapter.stopCalls.Load())
	}

	// Once the run finishes and goes idle, it SHOULD auto-sleep.
	reapUntilStopCalls(1)
	if adapter.stopCalls.Load() != 1 {
		t.Fatalf("expected sandbox to auto-sleep after run completes and idles, got stopCalls=%d", adapter.stopCalls.Load())
	}

	// Part B: Active terminal MUST prevent auto-sleep until closed.
	termDir := t.TempDir()
	termSess, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
		HostID: sbHostID,
		Cwd:    termDir,
		Shell:  "/bin/sh",
	})
	if err != nil {
		t.Fatalf("TerminalCreate: %v", err)
	}
	if termSess.ID == "" {
		t.Fatalf("expected terminal session ID")
	}

	// Well past the 80ms threshold, the active terminal MUST keep the sandbox awake!
	reapIdle()
	if adapter.stopCalls.Load() != 1 {
		t.Fatalf("expected active terminal to prevent auto-sleep, got stopCalls=%d", adapter.stopCalls.Load())
	}

	// Close the terminal — now the sandbox should auto-sleep.
	if _, err := cli.TerminalClose(ctx, termSess.ID); err != nil {
		t.Fatalf("TerminalClose: %v", err)
	}
	reapUntilStopCalls(2)
	if adapter.stopCalls.Load() != 2 {
		t.Fatalf("expected sandbox to auto-sleep after terminal closes, got stopCalls=%d", adapter.stopCalls.Load())
	}
}

func TestDockerAutoSleep_DisabledWhenZeroAndDefaultFromPrefs(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	peer := startTestServer(t)
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderDocker, peer)

	hubDir := t.TempDir()
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	hub, err := server.New(server.Config{
		DataDir:                  hubDir,
		ListenAddr:               "127.0.0.1:0",
		Version:                  "0.2.0-hub",
		Registry:                 provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:                sandbox.NewRegistry(sbSecrets, adapter),
		SkipSandboxBootstrap:     true,
		SandboxIdleCheckInterval: time.Hour, // driven deterministically via ReapIdleSandboxesOnceForTest
	})
	if err != nil {
		t.Fatalf("hub server.New: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub server.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderDocker,
		APIKey:     "docker_mock_prefs_1234",
	}); err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}

	// 1. Default SandboxAutoSleepMinutes (nil -> 5 min) leaves HostSandboxMeta.AutoStopIdleMs at 0
	// so the container inherits live preference changes instead of freezing its creation-time timeout.
	createdDefault, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderDocker,
		Name:       "docker-default-sleep",
	})
	if err != nil || createdDefault.Host == nil || createdDefault.Host.Sandbox == nil {
		t.Fatalf("SandboxCreate default: %+v err=%v", createdDefault, err)
	}
	if createdDefault.Host.Sandbox.AutoStopIdleMs != 0 {
		t.Fatalf("expected inherited AutoStopIdleMs=0, got %d", createdDefault.Host.Sandbox.AutoStopIdleMs)
	}

	// Raising Sandbox auto-sleep from 5 min to 60 min must keep the existing
	// container awake past 6 minutes of idle time.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":60}`),
	}); err != nil {
		t.Fatalf("SettingsUpdate(sandboxAutoSleepMinutes=60): %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(6*time.Minute))
	if adapter.stopCalls.Load() != 0 {
		t.Fatalf("expected existing Docker container to stay awake at 6 min after raising setting to 60 min, got stopCalls=%d", adapter.stopCalls.Load())
	}

	// 2. Setting DockerAutoSleepMinutes = 0 (with sandboxAutoSleepMinutes cleared via 0) disables auto-sleep!
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":0}`),
	}); err != nil {
		t.Fatalf("SettingsUpdate(sandboxAutoSleepMinutes=0): %v", err)
	}

	// Also create a second Docker sandbox while setting is 0 -> AutoStopIdleMs should stay 0.
	createdOff, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderDocker,
		Name:       "docker-off-sleep",
	})
	if err != nil || createdOff.Host == nil || createdOff.Host.Sandbox == nil {
		t.Fatalf("SandboxCreate off: %+v err=%v", createdOff, err)
	}
	if createdOff.Host.Sandbox.AutoStopIdleMs != 0 {
		t.Fatalf("expected AutoStopIdleMs=0 when SandboxAutoSleepMinutes=0, got %d", createdOff.Host.Sandbox.AutoStopIdleMs)
	}

	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(70*time.Minute))
	if adapter.stopCalls.Load() != 0 {
		t.Fatalf("expected 0 stopCalls when SandboxAutoSleepMinutes=0, got %d", adapter.stopCalls.Load())
	}

	// 3. Re-enabling SandboxAutoSleepMinutes = 10 causes both idle Docker sandboxes to sleep after 20 minutes!
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":10}`),
	}); err != nil {
		t.Fatalf("SettingsUpdate(sandboxAutoSleepMinutes=10): %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(20*time.Minute))
	if adapter.stopCalls.Load() != 2 {
		t.Fatalf("expected both idle Docker sandboxes to sleep once re-enabled, got stopCalls=%d", adapter.stopCalls.Load())
	}
}

func TestServer_PairingModeHealthzAndRevoke(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Version:                 "0.3.0-pair",
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. Initially PairingMode is false.
	h0, err := cli.DaemonHealth(ctx)
	if err != nil || h0.PairingMode || h0.PairingExpiresAt != nil {
		t.Fatalf("initial DaemonHealth = (%+v, %v), want PairingMode=false", h0, err)
	}

	// 2. HostPairCreate activates PairingMode on /healthz and daemon.health without exposing code.
	pc, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "Desk", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("HostPairCreate: %v", err)
	}
	h1, err := cli.DaemonHealth(ctx)
	if err != nil || !h1.PairingMode || h1.PairingExpiresAt == nil {
		t.Fatalf("DaemonHealth after HostPairCreate = (%+v, %v), want PairingMode=true", h1, err)
	}
	resp, err := http.Get(srv.URL() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(rawBody), pc.Code) {
		t.Fatalf("/healthz leaked pairing code %q in %s", pc.Code, string(rawBody))
	}

	// 3. HostPairRevoke clears PairingMode immediately.
	rev, err := cli.HostPairRevoke(ctx)
	if err != nil || !rev.OK || rev.Revoked != 1 {
		t.Fatalf("HostPairRevoke = (%+v, %v), want OK=true Revoked=1", rev, err)
	}
	h2, err := cli.DaemonHealth(ctx)
	if err != nil || h2.PairingMode || h2.PairingExpiresAt != nil {
		t.Fatalf("DaemonHealth after HostPairRevoke = (%+v, %v), want PairingMode=false", h2, err)
	}

	// 4. Persisted active pairing code is rehydrated on Server.Start across restarts.
	if _, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "Restart", TTLSeconds: 300}); err != nil {
		t.Fatalf("HostPairCreate before restart: %v", err)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("srv.Shutdown: %v", err)
	}
	srv2, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Version:                 "0.3.0-pair",
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New restart: %v", err)
	}
	if err := srv2.Start(ctx); err != nil {
		t.Fatalf("server.Start restart: %v", err)
	}
	defer func() { _ = srv2.Shutdown(context.Background()) }()
	cli2 := newConnectedClient(t, srv2, srv2.Tokens().Full, protocol.ScopeFull)
	h3, err := cli2.DaemonHealth(ctx)
	if err != nil || !h3.PairingMode || h3.PairingExpiresAt == nil {
		t.Fatalf("DaemonHealth after restart = (%+v, %v), want PairingMode=true rehydrated from store", h3, err)
	}
}

func TestPairingRedeemHardening(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := server.New(server.Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		Version:                 "0.3.0-pair-hardening",
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	_, err = cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "Too Long", TTLSeconds: 86400})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeInvalidRequest {
		t.Fatalf("HostPairCreate(TTLSeconds=86400) err = %v, want ErrCodeInvalidRequest", err)
	}

	pc, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "Hardening", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("HostPairCreate: %v", err)
	}

	validBody, _ := json.Marshal(protocol.HostPairRedeemParams{Code: pc.Code})
	plainResp, err := http.Post(srv.URL()+"/api/pair/redeem", "text/plain", bytes.NewReader(validBody))
	if err != nil {
		t.Fatalf("POST /api/pair/redeem text/plain: %v", err)
	}
	plainResp.Body.Close()
	if plainResp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("POST /api/pair/redeem text/plain status = %d, want 415", plainResp.StatusCode)
	}

	for i := range 10 {
		badBody, _ := json.Marshal(protocol.HostPairRedeemParams{Code: fmt.Sprintf("NOVA-0000-%04d", i)})
		resp, err := http.Post(srv.URL()+"/api/pair/redeem", "application/json", bytes.NewReader(badBody))
		if err != nil {
			t.Fatalf("failed redeem attempt %d: %v", i+1, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("failed redeem attempt %d status = %d, want 404", i+1, resp.StatusCode)
		}
	}

	rateResp, err := http.Post(srv.URL()+"/api/pair/redeem", "application/json", bytes.NewReader(validBody))
	if err != nil {
		t.Fatalf("11th POST /api/pair/redeem: %v", err)
	}
	rateResp.Body.Close()
	if rateResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("11th POST /api/pair/redeem status = %d, want 429", rateResp.StatusCode)
	}
	if got := rateResp.Header.Get("Retry-After"); got != "60" {
		t.Fatalf("429 Retry-After = %q, want \"60\"", got)
	}

	h, err := cli.DaemonHealth(ctx)
	if err != nil || h.PairingMode || h.PairingExpiresAt != nil {
		t.Fatalf("DaemonHealth after 10 failures = (%+v, %v), want PairingMode=false", h, err)
	}

	_, err = cli.HostPairRedeem(ctx, protocol.HostPairRedeemParams{Code: pc.Code})
	var redeemErr *protocol.RPCError
	if !errors.As(err, &redeemErr) || redeemErr.Code != protocol.ErrCodeConflict {
		t.Fatalf("HostPairRedeem(real code after auto-revoke) err = %v, want ErrCodeConflict", err)
	}
}

// A sandbox that couldn't be stopped runs on, and must stay in reach.
func TestSandboxWhoseStopFailedStaysConnected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderDocker, protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox} {
		t.Run(string(providerID), func(t *testing.T) {
			adapter := newMockSandboxAdapter(t, providerID, startTestServer(t))
			hubDir := t.TempDir()
			secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
			hub, err := server.New(server.Config{DataDir: hubDir, ListenAddr: "127.0.0.1:0", Version: "0.2.0-hub",
				Registry: provider.NewRegistry(provider.NewMockAdapter()), Sandboxes: sandbox.NewRegistry(secrets, adapter)})
			if err != nil {
				t.Fatal(err)
			}
			if err := hub.Start(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
			t.Setenv("NOVA_LINUX_NOVAD_BIN", stubNovadBinary(t))
			cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
			if providerID == protocol.SandboxProviderBoat {
				seedMockBoatOAuth(t, secrets, "boat_live_failed_stop_1234")
			} else if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{ProviderID: providerID, APIKey: "docker_mock_key_1234"}); err != nil {
				t.Fatal(err)
			}
			sb, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: providerID, Name: "box"})
			if err != nil || sb.Host == nil {
				t.Fatalf("SandboxCreate: %+v, %v", sb, err)
			}
			online := func() bool {
				h, err := cli.HostGet(ctx, protocol.HostGetParams{ID: sb.Host.ID})
				return err == nil && h.Status == protocol.HostStatusOnline
			}
			waitFor(t, online, "the sandbox never came online")
			adapter.failStop.Store(true)
			if err := cli.Call(ctx, protocol.MethodSandboxStop, protocol.SandboxActionParams{HostID: sb.Host.ID}, nil); err == nil {
				t.Fatal("the failed stop says nothing")
			}
			waitFor(t, online, "a sandbox that runs on shows as offline")
		})
	}
}
