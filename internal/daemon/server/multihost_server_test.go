package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// mockSandboxAdapter implements sandbox.Adapter, sandbox.Forker, and sandbox.Snapshotter
// for deterministic E2E server tests without external network or Docker dependencies.
type mockSandboxAdapter struct {
	mu           sync.Mutex
	providerID   protocol.SandboxProviderID
	targetServer *server.Server
	sandboxes    map[string]protocol.SandboxInstance
	snapshots    []protocol.SandboxSnapshot
	startCalls   atomic.Int32
	stopCalls    atomic.Int32
	nextSeq      int
}

func newMockSandboxAdapter(providerID protocol.SandboxProviderID, target *server.Server) *mockSandboxAdapter {
	return &mockSandboxAdapter{
		providerID:   providerID,
		targetServer: target,
		sandboxes:    make(map[string]protocol.SandboxInstance),
	}
}

func (m *mockSandboxAdapter) ID() protocol.SandboxProviderID { return m.providerID }

func (m *mockSandboxAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID:          m.providerID,
		Name:        "Boat.dev (Mock)",
		Description: "Mock cloud sandbox adapter for E2E tests",
		Available:   true,
		Capabilities: protocol.SandboxCapabilities{
			RequiresAPIKey:     true,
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
	if key == "" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Error:      "missing api_key",
		}, sandbox.ErrMissingCredentials
	}
	if key == "bad-key" {
		return protocol.SandboxCredentialStatus{
			Configured: false,
			Error:      "unauthorized",
		}, sandbox.ErrUnauthorized
	}
	valid := true
	return protocol.SandboxCredentialStatus{
		Configured: true,
		MaskedHint: sandbox.MaskSecret(key),
		Valid:      &valid,
	}, nil
}

func (m *mockSandboxAdapter) Create(_ context.Context, _ map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	if m.targetServer != nil {
		inst.HTTPURL = m.targetServer.URL()
		inst.WSURL = m.targetServer.WSURL()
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
	m.mu.Lock()
	defer m.mu.Unlock()
	sb, ok := m.sandboxes[id]
	if !ok {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	return sb, nil
}

func (m *mockSandboxAdapter) Start(_ context.Context, _ map[string]string, id string) (protocol.SandboxInstance, error) {
	m.startCalls.Add(1)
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

func (m *mockSandboxAdapter) Stop(_ context.Context, _ map[string]string, id string) (protocol.SandboxInstance, error) {
	m.stopCalls.Add(1)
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sandboxes[id]; !ok {
		return sandbox.ErrSandboxNotFound
	}
	delete(m.sandboxes, id)
	return nil
}

func (m *mockSandboxAdapter) Exec(_ context.Context, _ map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	m.mu.Lock()
	_, ok := m.sandboxes[id]
	m.mu.Unlock()
	if !ok {
		return protocol.SandboxExecResult{}, sandbox.ErrSandboxNotFound
	}
	return protocol.SandboxExecResult{
		ExitCode: 0,
		Stdout:   "exec:" + params.Command,
	}, nil
}

func (m *mockSandboxAdapter) Endpoint(_ context.Context, _ map[string]string, id string, _ int) (sandbox.EndpointInfo, error) {
	m.mu.Lock()
	_, ok := m.sandboxes[id]
	m.mu.Unlock()
	if !ok {
		return sandbox.EndpointInfo{}, sandbox.ErrSandboxNotFound
	}
	if m.targetServer == nil {
		return sandbox.EndpointInfo{}, errors.New("no target server configured")
	}
	return sandbox.EndpointInfo{
		Transport: sandbox.EndpointDirect,
		HTTPURL:   m.targetServer.URL(),
		WSURL:     m.targetServer.WSURL(),
		Headers: map[string]string{
			"X-Nova-Token": m.targetServer.Tokens().Full,
		},
	}, nil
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start Peer B (remote machine daemon) and Peer C (backing our mock sandbox host).
	peerB := startTestServer(t)
	peerC := startTestServer(t)

	// Start Hub A with a mock sandbox adapter backed by Peer C and isolated SecretStore.
	hubDir := t.TempDir()
	mockAdapter := newMockSandboxAdapter(protocol.SandboxProviderBoat, peerC)
	sbSecrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{
		DataDir:         hubDir,
		DisableKeychain: true,
		DisableEnv:      true,
	})
	sbReg := sandbox.NewRegistry(sbSecrets, mockAdapter)

	hubA, err := server.New(server.Config{
		DataDir:    hubDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-hub",
		BuildID:    "build-hub",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:  sbReg,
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

	credStatus, err := hubClient.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		APIKey:     "boat_live_secret_1234567890",
	})
	if err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}
	if !credStatus.Configured || strings.Contains(credStatus.MaskedHint, "1234567890") {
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
	if _, err := hubClient.SandboxDelete(ctx, protocol.SandboxActionParams{SandboxID: forkedSB.Sandbox.ID}); err != nil {
		t.Fatalf("SandboxDelete fork: %v", err)
	}
	if _, err := hubClient.SandboxDelete(ctx, protocol.SandboxActionParams{SandboxID: createdSB.Sandbox.ID}); err != nil {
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
	for _, want := range []string{"nova_host_list", "nova_sandbox_providers", "nova_sandbox_list", "nova_sandbox_create", "nova_sandbox_start", "nova_sandbox_stop", "host_id"} {
		if !strings.Contains(preview.SystemPrompt, want) {
			t.Fatalf("base system prompt missing %q:\n%s", want, preview.SystemPrompt)
		}
	}

	capTh, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title: "Fleet Captain",
		Meta:  protocol.CaptainMeta{Alias: "fleet"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}
	capPreview, err := cli.ThreadContextPreview(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("ThreadContextPreview captain: %v", err)
	}
	for _, want := range []string{"nova_crew_spawn", "host_id", "nova_sandbox_create", "nova_host_list"} {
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
		mockSandboxAdapter: newMockSandboxAdapter(protocol.SandboxProviderBoat, peer),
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
	if _, err := cli.SandboxSetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		APIKey:     "boat_live_test_token_1234",
	}); err != nil {
		t.Fatalf("SandboxSetCredentials: %v", err)
	}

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

	// Provide a dummy novad binary path via NOVA_LINUX_NOVAD_BIN so BootstrapNovad skips `go build`
	// and reaches the failing install/start Exec step quickly.
	dummyBin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(dummyBin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatalf("write dummy novad bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", dummyBin)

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
