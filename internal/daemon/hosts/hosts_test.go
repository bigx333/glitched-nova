package hosts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// TestSSHHelperProcess acts as a deterministic mock `ssh -N -L` subprocess when
// invoked by TestSSHTunnelManager via os.Args[0] with GO_WANT_SSH_HELPER=1.
// It listens on the local socket and proxies TCP to 127.0.0.1:<remotePort>.
func TestSSHHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SSH_HELPER") != "1" {
		return
	}
	socket := os.Getenv("NOVA_TEST_LOCAL_SOCKET")
	remotePort := os.Getenv("NOVA_TEST_REMOTE_PORT")
	if socket == "" || remotePort == "" {
		fmt.Fprintln(os.Stderr, "missing local socket or remote port")
		os.Exit(2)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
		os.Exit(3)
	}
	defer ln.Close()

	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(src net.Conn) {
			defer src.Close()
			dst, err := net.DialTimeout("tcp", "127.0.0.1:"+remotePort, 2*time.Second)
			if err != nil {
				return
			}
			defer dst.Close()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(dst, src); done <- struct{}{} }()
			go func() { _, _ = io.Copy(src, dst); done <- struct{}{} }()
			<-done
		}(c)
	}
}

func TestSSHTunnelManager(t *testing.T) {
	// 1. Verify standard OpenSSH argument generation.
	args := hosts.BuildSSHArgs("/tmp/nova-ssh-1/abc", protocol.HostSSHConfig{
		Target:          "dev@gpu-box",
		Port:            2222,
		IdentityFile:    "/tmp/id_ed25519",
		RemotePort:      27480,
		KeepRemoteAlive: true,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-N",
		"-o BatchMode=yes",
		"-o ExitOnForwardFailure=no",
		"-o ControlMaster=no",
		"-o ControlPath=none",
		"-o ServerAliveInterval=15",
		"-o ServerAliveCountMax=3",
		"-p 2222",
		"-i /tmp/id_ed25519",
		"-L /tmp/nova-ssh-1/abc:127.0.0.1:27480",
		"dev@gpu-box",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildSSHArgs missing %q in %q", want, joined)
		}
	}

	// 2. Spin up a simulated remote novad HTTP endpoint that must stay alive after disconnect.
	var remoteHits atomic.Int32
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
			Ready:   true,
			HostID:  "remote-ssh-host-1",
			Version: "0.2.0-test",
		})
	}))
	defer remoteSrv.Close()

	_, remotePortStr, err := net.SplitHostPort(strings.TrimPrefix(remoteSrv.URL, "http://"))
	if err != nil {
		t.Fatalf("parse remote port: %v", err)
	}
	var remotePort int
	_, _ = fmt.Sscanf(remotePortStr, "%d", &remotePort)

	// Configure SSHTunnelManager to run our Go helper process acting as the TCP forwarder.
	// Note: pass ports via a small shell wrapper script so each new socket
	// is forwarded cleanly without global env races.
	helperScript := filepath.Join(t.TempDir(), "mock-ssh.sh")
	scriptBody := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_SSH_HELPER=1\nexport NOVA_TEST_LOCAL_SOCKET=\"$1\"\nexport NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %q -test.run=^TestSSHHelperProcess$\n", os.Args[0])
	testscript.Write(t, helperScript, scriptBody)

	mgr := hosts.NewSSHTunnelManager(
		hosts.WithSSHBinary(helperScript),
		hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
			return []string{socket, fmt.Sprintf("%d", cfg.RemotePort)}
		}),
		hosts.WithSSHReadyTimeout(5*time.Second),
	)
	t.Cleanup(func() { _ = mgr.Close() })

	ctx := context.Background()
	info, err := mgr.Open(ctx, "ssh-host-1", protocol.HostSSHConfig{
		Target:          "dev@mock-box",
		RemotePort:      remotePort,
		KeepRemoteAlive: true,
	})
	if err != nil {
		t.Fatalf("SSHTunnelManager.Open: %v", err)
	}
	if info.Socket == "" || !info.KeepRemoteAlive {
		t.Fatalf("unexpected tunnel info: %+v", info)
	}
	if mgr.ActiveCount() != 1 {
		t.Fatalf("expected ActiveCount=1, got %d", mgr.ActiveCount())
	}

	// Verify real HTTP traffic flows through the tunnel!
	resp, err := (&http.Client{Transport: mgr.RoundTripperForTest(nil)}).Get(info.HTTPURL + "/healthz")
	if err != nil {
		t.Fatalf("GET via SSH tunnel: %v", err)
	}
	var health protocol.HealthStatus
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if !health.Ready || health.HostID != "remote-ssh-host-1" {
		t.Fatalf("unexpected proxied /healthz: %+v", health)
	}

	// Opening again with identical config reuses the live tunnel.
	info2, err := mgr.Open(ctx, "ssh-host-1", protocol.HostSSHConfig{
		Target:          "dev@mock-box",
		RemotePort:      remotePort,
		KeepRemoteAlive: true,
	})
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if info2.Socket != info.Socket {
		t.Fatalf("expected reused socket %s, got %s", info.Socket, info2.Socket)
	}

	// Disconnect kills local tunnel process cleanly while keeping remote server alive.
	if err := mgr.Disconnect("ssh-host-1"); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("expected ActiveCount=0 after Disconnect, got %d", mgr.ActiveCount())
	}
	if _, ok := mgr.Get("ssh-host-1"); ok {
		t.Fatalf("expected Get to return false after Disconnect")
	}

	// Remote server MUST remain alive after tunnel disconnect (KeepRemoteAlive).
	directResp, err := http.Get(remoteSrv.URL + "/healthz")
	if err != nil {
		t.Fatalf("remote server should remain alive after tunnel disconnect: %v", err)
	}
	directResp.Body.Close()
	if directResp.StatusCode != http.StatusOK || remoteHits.Load() < 2 {
		t.Fatalf("expected remote server alive with >=2 hits, got status=%d hits=%d", directResp.StatusCode, remoteHits.Load())
	}
}

func TestDiscoverTailscaleJSONParser(t *testing.T) {
	sample := `{
		"BackendState": "Running",
		"Self": {
			"ID": "self-node",
			"HostName": "macbook-pro",
			"DNSName": "macbook-pro.tail1234.ts.net.",
			"TailscaleIPs": ["100.64.0.1"],
			"OS": "macos",
			"Online": true
		},
		"Peer": {
			"peer-gpu": {
				"ID": "node-gpu",
				"HostName": "gpu-box",
				"DNSName": "gpu-box.tail1234.ts.net.",
				"TailscaleIPs": ["100.64.0.10", "fd7a:115c:a1e0::10"],
				"OS": "linux",
				"Online": true
			},
			"peer-offline": {
				"ID": "node-off",
				"HostName": "sleepy-laptop",
				"DNSName": "sleepy-laptop.tail1234.ts.net.",
				"TailscaleIPs": ["100.64.0.11"],
				"OS": "macos",
				"Online": false
			},
			"peer-alpha": {
				"ID": "node-alpha",
				"HostName": "alpha-dev",
				"DNSName": "alpha-dev.tail1234.ts.net.",
				"TailscaleIPs": ["100.64.0.5"],
				"OS": "linux",
				"Online": true
			}
		}
	}`

	peers, selfDNS, warning, err := hosts.ParseTailscaleStatusJSON([]byte(sample))
	if err != nil {
		t.Fatalf("ParseTailscaleStatusJSON: %v", err)
	}
	if warning != "" {
		t.Fatalf("unexpected warning: %q", warning)
	}
	if selfDNS != "macbook-pro.tail1234.ts.net" {
		t.Fatalf("expected trailing dot trimmed on selfDNS, got %q", selfDNS)
	}
	if len(peers) != 2 {
		t.Fatalf("expected 2 online peers, got %d: %+v", len(peers), peers)
	}
	if peers[0].HostName != "alpha-dev" || peers[0].DNSName != "alpha-dev.tail1234.ts.net" || peers[0].OS != "linux" || len(peers[0].TailscaleIPs) != 1 {
		t.Fatalf("unexpected peer[0]: %+v", peers[0])
	}
	if peers[1].HostName != "gpu-box" || peers[1].DNSName != "gpu-box.tail1234.ts.net" || len(peers[1].TailscaleIPs) != 2 {
		t.Fatalf("unexpected peer[1]: %+v", peers[1])
	}

	// Logged-out / stopped state degrades gracefully with warning and empty list.
	loggedOut := `{"BackendState": "NeedsLogin", "Peer": {}}`
	peers, _, warning, err = hosts.ParseTailscaleStatusJSON([]byte(loggedOut))
	if err != nil {
		t.Fatalf("ParseTailscaleStatusJSON(NeedsLogin): %v", err)
	}
	if len(peers) != 0 || !strings.Contains(strings.ToLower(warning), "logged in") {
		t.Fatalf("expected empty peers + logged-in warning, got peers=%v warning=%q", peers, warning)
	}

	// Absent binary returns empty slice + nil error + graceful warning.
	res, err := hosts.DiscoverTailscaleDetailed(context.Background(), hosts.TailscaleDiscoverOptions{
		Binary: "/nonexistent/path/to/tailscale-missing",
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed missing binary should not fail: %v", err)
	}
	if len(res.Peers) != 0 || res.Warning == "" {
		t.Fatalf("expected empty peers + warning for missing binary, got %+v", res)
	}
}

func TestHealthzHostIDMismatchRejectsBeforeSendingBearerToken(t *testing.T) {
	var sawAuthHeader atomic.Bool
	var healthzHits atomic.Int32

	spoofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Nova-Token") != "" {
			sawAuthHeader.Store(true)
		}
		if r.URL.Path == "/healthz" {
			healthzHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:           true,
				HostID:          "evil-imposter-host-id",
				Version:         "0.1.0",
				ProtocolVersion: protocol.ProtocolVersion,
			})
			return
		}
		http.Error(w, "should never reach authenticated endpoint", http.StatusTeapot)
	}))
	defer spoofSrv.Close()

	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID:   "hub-local-id",
		LocalHostName: "Hub",
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	ctx := context.Background()
	_, err = mgr.AddHost(ctx, protocol.HostAddParams{
		ID:        "expected-trusted-host-id",
		Name:      "Trusted GPU Box",
		Transport: protocol.HostTransportDirect,
		HTTPURL:   spoofSrv.URL,
		Token:     "top-secret-bearer-token-must-not-leak",
	})
	if err != nil {
		t.Fatalf("AddHost: %v", err)
	}

	// 1. TestHost MUST reject with ErrHostIdentityMismatch BEFORE sending bearer token.
	testRes, err := mgr.TestHost(ctx, protocol.HostTestParams{ID: "expected-trusted-host-id"})
	if !errors.Is(err, hosts.ErrHostIdentityMismatch) {
		t.Fatalf("expected ErrHostIdentityMismatch from TestHost, got err=%v res=%+v", err, testRes)
	}
	if testRes.OK {
		t.Fatalf("expected TestHost OK=false on identity mismatch")
	}
	if sawAuthHeader.Load() {
		t.Fatalf("SECURITY VIOLATION: bearer token was transmitted despite /healthz hostId mismatch!")
	}

	// 2. Connect MUST also reject with ErrHostIdentityMismatch BEFORE sending bearer token.
	_, err = mgr.Connect(ctx, "expected-trusted-host-id")
	if !errors.Is(err, hosts.ErrHostIdentityMismatch) {
		t.Fatalf("expected ErrHostIdentityMismatch from Connect, got %v", err)
	}
	if sawAuthHeader.Load() {
		t.Fatalf("SECURITY VIOLATION: Connect transmitted bearer token despite /healthz hostId mismatch!")
	}
	if healthzHits.Load() < 2 {
		t.Fatalf("expected /healthz to be probed on both TestHost and Connect, got %d hits", healthzHits.Load())
	}

	// 3. TLS anti-downgrade check: TLSRequired=true with http:// URL rejects before any network call.
	_, err = mgr.TestHost(ctx, protocol.HostTestParams{
		Transport:   protocol.HostTransportDirect,
		HTTPURL:     spoofSrv.URL,
		TLSRequired: true,
		Token:       "tls-secret",
	})
	if !errors.Is(err, hosts.ErrTLSDowngrade) {
		t.Fatalf("expected ErrTLSDowngrade, got %v", err)
	}
}

func TestSandboxAutoWakeAndPairRedeem(t *testing.T) {
	ctx := context.Background()

	// Spin up a real peer server to act as the woken sandbox target.
	peerSrv := startTestDaemon(t, "sandbox-daemon")

	var wakeCalled atomic.Int32
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID:   "hub-id",
		LocalHostName: "Hub",
		SecretLookup: func(hostID string) (string, map[string]string, string, error) {
			if hostID == "sbx-host-1" {
				return peerSrv.Tokens().Full, nil, "", nil
			}
			return "", nil, "", os.ErrNotExist
		},
		SandboxWaker: func(ctx context.Context, host protocol.Host) (func(*protocol.Host), error) {
			wakeCalled.Add(1)
			return func(host *protocol.Host) {
				host.Status = protocol.HostStatusOnline
				host.HTTPURL = peerSrv.URL()
				host.WSURL = peerSrv.WSURL()
				if host.Sandbox != nil {
					host.Sandbox.SandboxState = "running"
				}
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	_, err = mgr.AddHost(ctx, protocol.HostAddParams{
		ID:        "sbx-host-1",
		Name:      "Boat Sandbox",
		Kind:      protocol.HostKindSandbox,
		Transport: protocol.HostTransportSandbox,
		Sandbox: &protocol.HostSandboxMeta{
			ProviderID:   protocol.SandboxProviderBoat,
			SandboxID:    "sbx-123",
			SandboxState: "stopped",
		},
	})
	if err != nil {
		t.Fatalf("AddHost sandbox: %v", err)
	}

	// Calling PeerClient on a stopped sandbox transparently invokes SandboxWaker!
	cli, err := mgr.PeerClient(ctx, "sbx-host-1")
	if err != nil {
		t.Fatalf("PeerClient auto-wake failed: %v", err)
	}
	if cli == nil || wakeCalled.Load() != 1 {
		t.Fatalf("expected non-nil client and wakeCalled=1, got cli=%v wakes=%d", cli, wakeCalled.Load())
	}

	// Test PairRedeem against a mock pairing endpoint.
	pairCode, err := lifecycle.GeneratePairingCode(5 * time.Minute)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	pairSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
				Ready:           true,
				HostID:          "paired-peer-uuid",
				Platform:        "linux",
				Arch:            "amd64",
				Version:         "1.0.0",
				ProtocolVersion: protocol.ProtocolVersion,
			})
		case "/api/pair/redeem":
			var req protocol.HostPairRedeemParams
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Code != pairCode.Code {
				http.Error(w, "invalid code", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.HostPairRedeemResult{
				HostID:          "paired-peer-uuid",
				Name:            "Linux Worker",
				Token:           "minted-long-lived-token-xyz",
				Platform:        "linux",
				Arch:            "amd64",
				Version:         "1.0.0",
				ProtocolVersion: protocol.ProtocolVersion,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer pairSrv.Close()

	pairedHost, mintedTok, err := mgr.PairRedeem(ctx, pairSrv.URL, strings.ToLower(pairCode.Code), "My Linux Box")
	if err != nil {
		t.Fatalf("PairRedeem: %v", err)
	}
	if pairedHost.ID != "paired-peer-uuid" || pairedHost.Name != "My Linux Box" || !pairedHost.HasToken {
		t.Fatalf("unexpected pairedHost: %+v", pairedHost)
	}
	if mintedTok != "minted-long-lived-token-xyz" {
		t.Fatalf("unexpected minted token: %q", mintedTok)
	}
}

// TestTwoDaemonFederationAndThreadHandoff spins up TWO real internal/daemon/server.Server
// instances (Hub A + Remote Peer B on separate temp data dirs and loopback ports) and verifies:
//   - TestHost, Connect, and ListHosts (Local + Peer B online)
//   - Proxied project.create, thread.create, message.send, git.status, fs.list, terminal.create
//   - Realtime event fan-in stamped with HostID = PeerB.ID
//   - MoveThreadToHost transferring a thread + messages + todos + dirty git patch from Hub A -> Peer B
//     while archiving source ONLY after target creation succeeds.
func TestTwoDaemonFederationAndThreadHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Spin up TWO real novad Server instances: Hub A and Remote Peer B.
	hubA := startTestDaemon(t, "hub-a")
	peerB := startTestDaemon(t, "peer-b")

	// Prepare a shared bare git repo cloned into separate checkouts on Hub A and Peer B
	// so both daemons share the exact same canonical RepoIdentity.
	repoA, repoB := initSharedClonedRepos(t)

	// Capture fanned-in realtime events arriving at Hub A from Peer B.
	var evMu sync.Mutex
	var fannedEvents []protocol.RealtimeEvent
	evNotify := make(chan struct{}, 64)

	hubHostID, err := lifecycle.EnsureHostID(t.TempDir())
	if err != nil {
		t.Fatalf("EnsureHostID: %v", err)
	}
	peerBHostID := peerB.HostID()

	gitRunnerA := git.NewRunner()
	wtMgrA := git.NewWorktreeManager(gitRunnerA, t.TempDir(), "")

	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID:    hubHostID,
		LocalHostName:  "Hub A (macOS)",
		Version:        "0.2.0-hub",
		Store:          hubA.Store(),
		LocalGit:       gitRunnerA,
		LocalWorktrees: wtMgrA,
		EventSink: func(ev protocol.RealtimeEvent) {
			evMu.Lock()
			fannedEvents = append(fannedEvents, ev)
			evMu.Unlock()
			select {
			case evNotify <- struct{}{}:
			default:
			}
		},
		SecretLookup: func(hostID string) (string, map[string]string, string, error) {
			if hostID == peerBHostID {
				return peerB.Tokens().Full, nil, "", nil
			}
			return "", nil, "", os.ErrNotExist
		},
	})
	if err != nil {
		t.Fatalf("hosts.NewManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	// Register Peer B in Hub A's hosts.Manager.
	addedPeer, err := mgr.AddHost(ctx, protocol.HostAddParams{
		ID:        peerBHostID,
		Name:      "Peer B (Remote Linux)",
		Transport: protocol.HostTransportDirect,
		HTTPURL:   peerB.URL(),
		WSURL:     peerB.WSURL(),
		Token:     peerB.Tokens().Full,
	})
	if err != nil {
		t.Fatalf("AddHost Peer B: %v", err)
	}
	if addedPeer.ID != peerBHostID || !addedPeer.HasToken {
		t.Fatalf("unexpected addedPeer: %+v", addedPeer)
	}

	// 2. TestHost + Connect + ListHosts.
	testRes, err := mgr.TestHost(ctx, protocol.HostTestParams{ID: peerBHostID})
	if err != nil {
		t.Fatalf("TestHost Peer B: %v", err)
	}
	if !testRes.OK || testRes.ProtocolVersion != protocol.ProtocolVersion {
		t.Fatalf("unexpected TestHost result: %+v", testRes)
	}

	connectedPeer, err := mgr.Connect(ctx, peerBHostID)
	if err != nil {
		t.Fatalf("Connect Peer B: %v", err)
	}
	if connectedPeer.Status != protocol.HostStatusOnline {
		t.Fatalf("expected Peer B status online, got %s", connectedPeer.Status)
	}

	hostList, err := mgr.ListHosts(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatalf("ListHosts: %v", err)
	}
	if len(hostList) != 2 {
		t.Fatalf("expected 2 hosts (local + Peer B), got %d: %+v", len(hostList), hostList)
	}
	if !hostList[0].IsLocal || hostList[0].ID != "local" || hostList[0].Status != protocol.HostStatusOnline {
		t.Fatalf("expected synthesized local host first, got %+v", hostList[0])
	}
	if hostList[1].ID != peerBHostID || hostList[1].Status != protocol.HostStatusOnline {
		t.Fatalf("expected Peer B second and online, got %+v", hostList[1])
	}

	// PeerClient returns nil, nil for local aliases.
	for _, localAlias := range []string{"", "local", hubHostID} {
		lc, lerr := mgr.PeerClient(ctx, localAlias)
		if lerr != nil || lc != nil {
			t.Fatalf("PeerClient(%q) expected (nil, nil), got (%v, %v)", localAlias, lc, lerr)
		}
	}

	// 3. Proxied RPCs routed to Peer B:
	//    project.create, thread.create, message.send, git.status, fs.list, terminal.create.
	rawProj, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodProjectCreate, protocol.ProjectCreateParams{
		Name:     "SharedRepo",
		Code:     "SHR",
		RootPath: repoB,
	})
	if err != nil {
		t.Fatalf("ProxyRPC project.create on Peer B: %v", err)
	}
	var peerProj protocol.Project
	if err := json.Unmarshal(rawProj, &peerProj); err != nil {
		t.Fatalf("decode Peer B project: %v", err)
	}
	if peerProj.ID == "" || peerProj.RepoIdentity == "" {
		t.Fatalf("expected valid Peer B project with repoIdentity, got %+v", peerProj)
	}

	rawThread, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodThreadCreate, protocol.ThreadCreateParams{
		ProjectID:    peerProj.ID,
		Title:        "Remote Smoke Thread",
		WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatalf("ProxyRPC thread.create on Peer B: %v", err)
	}
	var peerThread protocol.Thread
	if err := json.Unmarshal(rawThread, &peerThread); err != nil {
		t.Fatalf("decode Peer B thread: %v", err)
	}

	rawMsg, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodMessageSend, protocol.MessageSendParams{
		ThreadID: peerThread.ID,
		Text:     "Hello Peer B from Hub A!",
	})
	if err != nil {
		t.Fatalf("ProxyRPC message.send on Peer B: %v", err)
	}
	var sendRes protocol.MessageSendResult
	if err := json.Unmarshal(rawMsg, &sendRes); err != nil || sendRes.Message == nil {
		t.Fatalf("unexpected Peer B message.send result: %s err=%v", string(rawMsg), err)
	}

	rawGit, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodGitStatus, protocol.GitStatusParams{
		WorktreePath: repoB,
	})
	if err != nil {
		t.Fatalf("ProxyRPC git.status on Peer B: %v", err)
	}
	var gitSt protocol.GitStatus
	if err := json.Unmarshal(rawGit, &gitSt); err != nil || gitSt.Branch != "main" || !gitSt.Clean {
		t.Fatalf("unexpected Peer B git.status: %+v err=%v", gitSt, err)
	}

	rawFS, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodFSList, protocol.FSListParams{
		RootPath: repoB,
	})
	if err != nil {
		t.Fatalf("ProxyRPC fs.list on Peer B: %v", err)
	}
	var fsRes protocol.FSListResult
	if err := json.Unmarshal(rawFS, &fsRes); err != nil || len(fsRes.Entries) == 0 {
		t.Fatalf("unexpected Peer B fs.list: %+v err=%v", fsRes, err)
	}

	rawTerm, err := mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodTerminalCreate, protocol.TerminalCreateParams{
		ThreadID: peerThread.ID,
		Title:    "Peer B Shell",
		Cwd:      repoB,
		Cols:     80,
		Rows:     24,
	})
	if err != nil {
		t.Fatalf("ProxyRPC terminal.create on Peer B: %v", err)
	}
	var termSess protocol.TerminalSession
	if err := json.Unmarshal(rawTerm, &termSess); err != nil || termSess.ID == "" {
		t.Fatalf("unexpected Peer B terminal.create: %+v err=%v", termSess, err)
	}

	// Verify ProxyStream works on terminal.attach and close cleanly.
	termStream, err := mgr.ProxyStream(ctx, peerBHostID, protocol.MethodTerminalAttach, protocol.TerminalAttachParams{
		TerminalID: termSess.ID,
	})
	if err != nil {
		t.Fatalf("ProxyStream terminal.attach on Peer B: %v", err)
	}
	_ = termStream.Cancel()
	_, _ = mgr.ProxyRPC(ctx, peerBHostID, protocol.MethodTerminalClose, protocol.IDParams{ID: termSess.ID})

	// 4. Verify realtime event fan-in: events from Peer B arrive at Hub A's EventSink stamped with HostID = peerBHostID.
	waitDeadline := time.After(5 * time.Second)
	var sawPeerProjectHint, sawPeerThreadHint, sawPeerDelta bool
	for !(sawPeerProjectHint && sawPeerThreadHint && sawPeerDelta) {
		evMu.Lock()
		for _, ev := range fannedEvents {
			if ev.Hint != nil && ev.Hint.Scopes.HostID == peerBHostID {
				if ev.Hint.Table == protocol.TableProjects && ev.Hint.EntityID == peerProj.ID {
					sawPeerProjectHint = true
				}
				if ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == peerThread.ID {
					sawPeerThreadHint = true
				}
			}
			if ev.Delta != nil && ev.Delta.HostID == peerBHostID && ev.Delta.ThreadID == peerThread.ID {
				sawPeerDelta = true
			}
		}
		evMu.Unlock()
		if sawPeerProjectHint && sawPeerThreadHint && sawPeerDelta {
			break
		}
		select {
		case <-evNotify:
		case <-waitDeadline:
			t.Fatalf("timed out waiting for Peer B fan-in events (projectHint=%v threadHint=%v delta=%v)",
				sawPeerProjectHint, sawPeerThreadHint, sawPeerDelta)
		}
	}

	// 5. Thread Handoff (MoveThreadToHost) from Hub A -> Peer B with messages, todos, and dirty git patch!
	//    Create matching project + thread + messages + todos on Hub A.
	identA, err := gitRunnerA.CheckoutIdentity(ctx, repoA)
	if err != nil {
		t.Fatalf("CheckoutIdentity repoA: %v", err)
	}
	projA, err := hubA.Store().CreateProject(ctx, protocol.ProjectCreateParams{
		Name:          "SharedRepo",
		Code:          "SHR",
		RootPath:      repoA,
		DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("Hub A CreateProject: %v", err)
	}
	if err := hubA.Store().TouchProject(ctx, projA.ID, identA.RepoIdentity); err != nil {
		t.Fatalf("Hub A TouchProject: %v", err)
	}

	srcThread, err := hubA.Store().CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:    projA.ID,
		Title:        "Feature Handoff Thread",
		WorktreeMode: "checkout",
		WorktreePath: repoA,
		BaseBranch:   "main",
	})
	if err != nil {
		t.Fatalf("Hub A CreateThread: %v", err)
	}
	srcTodos := []protocol.TodoItem{
		{ID: "todo-1", Title: "Finish GPU benchmark on Peer B", Status: "in_progress"},
		{ID: "todo-2", Title: "Verify dirty patch applied cleanly", Status: "pending"},
	}
	if err := hubA.Store().UpdateThreadTodos(ctx, srcThread.ID, srcTodos); err != nil {
		t.Fatalf("Hub A UpdateThreadTodos: %v", err)
	}
	if _, err := hubA.Store().CreateMessage(ctx, protocol.Message{
		ThreadID: srcThread.ID,
		Role:     protocol.RoleUser,
		Status:   "complete",
		Text:     "Please benchmark this change on the remote machine.",
	}); err != nil {
		t.Fatalf("Hub A CreateMessage user: %v", err)
	}
	if _, err := hubA.Store().CreateMessage(ctx, protocol.Message{
		ThreadID: srcThread.ID,
		Role:     protocol.RoleAssistant,
		Status:   "complete",
		Text:     "I prepared README.md edits and handoff-note.txt for remote benchmarking.",
	}); err != nil {
		t.Fatalf("Hub A CreateMessage assistant: %v", err)
	}

	// Create dirty git state on Hub A: modify tracked README.md + add untracked handoff-note.txt.
	modifiedReadme := "# Shared Nova Repo\n\nInitial line.\nAdded on Hub A before handoff!\n"
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte(modifiedReadme), 0o644); err != nil {
		t.Fatalf("modify README.md on Hub A: %v", err)
	}
	untrackedContent := "Untracked dirty artifact transferred from Hub A\n"
	if err := os.WriteFile(filepath.Join(repoA, "handoff-note.txt"), []byte(untrackedContent), 0o644); err != nil {
		t.Fatalf("write handoff-note.txt on Hub A: %v", err)
	}

	// 5a. Atomicity check: moving to a non-existent target host MUST fail WITHOUT archiving source!
	_, failErr := hosts.MoveThreadToHost(ctx, hubA.Store(), gitRunnerA, mgr, hubA.Engine(), protocol.ThreadMoveHostParams{
		ThreadID:          srcThread.ID,
		TargetHostID:      "nonexistent-host",
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	})
	if failErr == nil {
		t.Fatalf("expected MoveThreadToHost to fail for nonexistent target host")
	}
	stillActive, err := hubA.Store().GetThread(ctx, srcThread.ID)
	if err != nil {
		t.Fatalf("GetThread after failed handoff: %v", err)
	}
	if stillActive.Archived {
		t.Fatalf("source thread MUST NOT be archived when handoff fails before target creation")
	}

	// 5b. Execute real handoff from Hub A -> Peer B (auto-matching project by RepoIdentity!).
	moveRes, err := hosts.MoveThreadToHost(ctx, hubA.Store(), gitRunnerA, mgr, hubA.Engine(), protocol.ThreadMoveHostParams{
		ThreadID:          srcThread.ID,
		TargetHostID:      peerBHostID,
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	})
	if err != nil {
		t.Fatalf("MoveThreadToHost Hub A -> Peer B: %v", err)
	}
	if moveRes.SourceThreadID != srcThread.ID || moveRes.TargetHostID != peerBHostID {
		t.Fatalf("unexpected MoveThreadToHost metadata: %+v", moveRes)
	}
	if !moveRes.PatchApplied {
		t.Fatalf("expected PatchApplied=true, got false (warnings=%v)", moveRes.Warnings)
	}
	if moveRes.TargetThread.ID == "" || moveRes.TargetThread.ProjectID != peerProj.ID {
		t.Fatalf("expected target thread matched to Peer B project %s, got %+v", peerProj.ID, moveRes.TargetThread)
	}
	if len(moveRes.TargetThread.Todos) != 2 || moveRes.TargetThread.Todos[0].Title != "Finish GPU benchmark on Peer B" {
		t.Fatalf("expected 2 transferred todos on target thread, got %+v", moveRes.TargetThread.Todos)
	}

	// Verify target thread + handoff context message exist on Peer B's SQLite store.
	peerBMsgs, err := peerB.Store().ListMessages(ctx, protocol.MessageListParams{
		ThreadID: moveRes.TargetThread.ID,
		Limit:    20,
	})
	if err != nil {
		t.Fatalf("Peer B ListMessages: %v", err)
	}
	if len(peerBMsgs.Messages) == 0 {
		t.Fatalf("expected handoff context message on Peer B target thread")
	}
	handoffMsgText := peerBMsgs.Messages[0].Text
	if !strings.Contains(handoffMsgText, "Please benchmark this change on the remote machine.") ||
		!strings.Contains(handoffMsgText, "Dirty Patch:** applied cleanly") {
		t.Fatalf("handoff preamble missing expected context:\n%s", handoffMsgText)
	}

	// Verify dirty patch (modified tracked file + untracked file) applied cleanly on Peer B's checkout!
	peerReadme, err := os.ReadFile(filepath.Join(repoB, "README.md"))
	if err != nil {
		t.Fatalf("read Peer B README.md: %v", err)
	}
	if string(peerReadme) != modifiedReadme {
		t.Fatalf("Peer B README.md mismatch:\ngot:  %q\nwant: %q", string(peerReadme), modifiedReadme)
	}
	peerUntracked, err := os.ReadFile(filepath.Join(repoB, "handoff-note.txt"))
	if err != nil {
		t.Fatalf("read Peer B handoff-note.txt: %v", err)
	}
	if string(peerUntracked) != untrackedContent {
		t.Fatalf("Peer B handoff-note.txt mismatch:\ngot:  %q\nwant: %q", string(peerUntracked), untrackedContent)
	}

	// Verify source thread on Hub A is archived ONLY after target creation succeeded!
	archivedSrc, err := hubA.Store().GetThread(ctx, srcThread.ID)
	if err != nil {
		t.Fatalf("Hub A GetThread after handoff: %v", err)
	}
	if !archivedSrc.Archived {
		t.Fatalf("expected source thread on Hub A to be archived after successful handoff")
	}

	// 6. Clean disconnect updates Peer B status to offline.
	discPeer, err := mgr.Disconnect(ctx, peerBHostID)
	if err != nil {
		t.Fatalf("Disconnect Peer B: %v", err)
	}
	if discPeer.Status != protocol.HostStatusOffline {
		t.Fatalf("expected Peer B offline after Disconnect, got %s", discPeer.Status)
	}
}

func TestWrongTokenSSHEndToEndAndPatchConflictWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	hubA := startTestDaemon(t, "hub-edge")
	peerB := startTestDaemon(t, "peer-edge")

	_, peerPortStr, err := net.SplitHostPort(peerB.Addr())
	if err != nil {
		t.Fatalf("parse peerB port: %v", err)
	}
	var peerPort int
	_, _ = fmt.Sscanf(peerPortStr, "%d", &peerPort)

	helperScript := filepath.Join(t.TempDir(), "mock-ssh-e2e.sh")
	scriptBody := fmt.Sprintf("#!/bin/sh\nexport GO_WANT_SSH_HELPER=1\nexport NOVA_TEST_LOCAL_SOCKET=\"$1\"\nexport NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %q -test.run=^TestSSHHelperProcess$\n", os.Args[0])
	testscript.Write(t, helperScript, scriptBody)

	sshMgr := hosts.NewSSHTunnelManager(
		hosts.WithSSHBinary(helperScript),
		hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
			return []string{socket, fmt.Sprintf("%d", cfg.RemotePort)}
		}),
		hosts.WithSSHReadyTimeout(5*time.Second),
	)
	t.Cleanup(func() { _ = sshMgr.Close() })

	gitRunnerA := git.NewRunner()
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID:   "hub-edge-id",
		LocalHostName: "Hub Edge",
		Store:         hubA.Store(),
		LocalGit:      gitRunnerA,
		SSHTunnels:    sshMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	// 1. TestHost rejects invalid bearer token on a real server.
	badRes, badErr := mgr.TestHost(ctx, protocol.HostTestParams{
		Transport: protocol.HostTransportDirect,
		HTTPURL:   peerB.URL(),
		Token:     "invalid-token-value",
	})
	if badErr == nil || badRes.OK {
		t.Fatalf("expected TestHost to fail with invalid token, got res=%+v err=%v", badRes, badErr)
	}

	// 2. Manager.Connect over SSH transport dials Peer B through SSHTunnelManager and proxies RPCs.
	sshHost, err := mgr.AddHost(ctx, protocol.HostAddParams{
		ID:        peerB.HostID(),
		Name:      "Peer B over SSH",
		Transport: protocol.HostTransportSSH,
		Token:     peerB.Tokens().Full,
		SSH: &protocol.HostSSHConfig{
			Target:          "dev@peer-b",
			RemotePort:      peerPort,
			KeepRemoteAlive: true,
		},
	})
	if err != nil {
		t.Fatalf("AddHost SSH: %v", err)
	}
	connected, err := mgr.Connect(ctx, sshHost.ID)
	if err != nil {
		t.Fatalf("Connect SSH host: %v", err)
	}
	if connected.Status != protocol.HostStatusOnline || sshMgr.ActiveCount() != 1 {
		t.Fatalf("expected SSH host online with 1 active tunnel, got status=%s tunnels=%d", connected.Status, sshMgr.ActiveCount())
	}

	// 3. Conflicting dirty patch records a warning without failing the thread handoff.
	repoA, repoB := initSharedClonedRepos(t)
	identA, err := gitRunnerA.CheckoutIdentity(ctx, repoA)
	if err != nil {
		t.Fatalf("CheckoutIdentity: %v", err)
	}
	projA, err := hubA.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "ConflictRepo", RootPath: repoA})
	if err != nil {
		t.Fatalf("CreateProject A: %v", err)
	}
	_ = hubA.Store().TouchProject(ctx, projA.ID, identA.RepoIdentity)

	rawProjB, err := mgr.ProxyRPC(ctx, sshHost.ID, protocol.MethodProjectCreate, protocol.ProjectCreateParams{
		Name:     "ConflictRepo",
		RootPath: repoB,
	})
	if err != nil {
		t.Fatalf("ProxyRPC project.create over SSH: %v", err)
	}
	var projB protocol.Project
	_ = json.Unmarshal(rawProjB, &projB)

	// Diverge Peer B's README.md so Hub A's unified diff hunk will conflict.
	if err := os.WriteFile(filepath.Join(repoB, "README.md"), []byte("completely different file content on target\n"), 0o644); err != nil {
		t.Fatalf("diverge repoB: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("# Shared Nova Repo\n\nInitial line.\nHub A edit\n"), 0o644); err != nil {
		t.Fatalf("edit repoA: %v", err)
	}

	thrA, err := hubA.Store().CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:    projA.ID,
		Title:        "Conflict Handoff",
		WorktreeMode: "checkout",
		WorktreePath: repoA,
		BaseBranch:   "main",
	})
	if err != nil {
		t.Fatalf("CreateThread A: %v", err)
	}

	res, err := hosts.MoveThreadToHost(ctx, hubA.Store(), gitRunnerA, mgr, hubA.Engine(), protocol.ThreadMoveHostParams{
		ThreadID:          thrA.ID,
		TargetHostID:      sshHost.ID,
		TargetProjectID:   projB.ID,
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	})
	if err != nil {
		t.Fatalf("handoff should succeed with warning on patch conflict, got err: %v", err)
	}
	if res.PatchApplied {
		t.Fatalf("expected PatchApplied=false on conflicting hunk")
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected warning recorded for conflicting dirty patch")
	}
	if res.TargetThread.ID == "" {
		t.Fatalf("expected target thread created despite patch conflict warning")
	}

	// Disconnecting SSH host tears down local tunnel while Peer B remains alive.
	if _, err := mgr.Disconnect(ctx, sshHost.ID); err != nil {
		t.Fatalf("Disconnect SSH host: %v", err)
	}
	if sshMgr.ActiveCount() != 0 {
		t.Fatalf("expected 0 active SSH tunnels after Disconnect, got %d", sshMgr.ActiveCount())
	}
	resp, err := http.Get(peerB.URL() + "/healthz")
	if err != nil {
		t.Fatalf("Peer B should stay alive after SSH tunnel disconnect: %v", err)
	}
	resp.Body.Close()
}

func TestResolveAddressEndpointsAndProbeHealthzPreserveBoatTokenQuery(t *testing.T) {
	t.Parallel()

	// 1. resolveAddressEndpoints preserves ?_token=... on both httpURL and wsURL,
	// placing /ws before the query string and stripping any fragment.
	httpURL, wsURL, err := hosts.ResolveAddressEndpointsForTest("https://sub-28480.on.boat.dev?_token=tok123#frag", true)
	if err != nil {
		t.Fatalf("ResolveAddressEndpointsForTest: %v", err)
	}
	if httpURL != "https://sub-28480.on.boat.dev?_token=tok123" {
		t.Fatalf("unexpected httpURL: got %q, want %q", httpURL, "https://sub-28480.on.boat.dev?_token=tok123")
	}
	if wsURL != "wss://sub-28480.on.boat.dev/ws?_token=tok123" {
		t.Fatalf("unexpected wsURL: got %q, want %q", wsURL, "wss://sub-28480.on.boat.dev/ws?_token=tok123")
	}

	httpWithPath, wsWithPath, err := hosts.ResolveAddressEndpointsForTest("wss://sub-28480.on.boat.dev/proxy/ws?_token=tok123", true)
	if err != nil {
		t.Fatalf("ResolveAddressEndpointsForTest with path: %v", err)
	}
	if httpWithPath != "https://sub-28480.on.boat.dev/proxy?_token=tok123" {
		t.Fatalf("unexpected httpWithPath: %q", httpWithPath)
	}
	if wsWithPath != "wss://sub-28480.on.boat.dev/proxy/ws?_token=tok123" {
		t.Fatalf("unexpected wsWithPath: %q", wsWithPath)
	}

	// 2. probeHealthzWithHeaders inserts /healthz BEFORE ?_token=... and forwards headers.
	var gotPath, gotToken, gotHeader string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotToken = r.URL.Query().Get("_token")
		gotHeader = r.Header.Get("X-Proxy-Extra")
		if r.URL.Path != "/healthz" || gotToken != "tok123" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{
			Ready:   true,
			HostID:  "sbx_boat_123",
			Version: "0.2.0-boat",
		})
	}))
	defer srv.Close()

	baseWithQuery := srv.URL + "?_token=tok123"
	health, _, err := hosts.ProbeHealthzWithHeadersForTest(
		context.Background(),
		srv.Client(),
		baseWithQuery,
		true,
		map[string]string{"X-Proxy-Extra": "ok"},
	)
	if err != nil {
		t.Fatalf("ProbeHealthzWithHeadersForTest(%q): %v", baseWithQuery, err)
	}
	if gotPath != "/healthz" || gotToken != "tok123" || gotHeader != "ok" {
		t.Fatalf("unexpected request: path=%q _token=%q header=%q", gotPath, gotToken, gotHeader)
	}
	if !health.Ready || health.HostID != "sbx_boat_123" {
		t.Fatalf("unexpected health response: %+v", health)
	}
}

// --- Test Helpers ---

func startTestDaemon(t *testing.T, label string) *server.Server {
	t.Helper()
	reg := provider.NewRegistry(provider.NewMockAdapter())
	srv, err := server.New(server.Config{
		DataDir:    hosts.DataDirForTest(t),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.2.0-" + label,
		BuildID:    "build-" + label,
		Registry:   reg,
	})
	if err != nil {
		t.Fatalf("server.New(%s): %v", label, err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start(%s): %v", label, err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	})
	return srv
}

func TestDaemonsReuseOnlyTheEmptyDatabase(t *testing.T) {
	ctx := t.Context()
	first := startTestDaemon(t, "first")
	thread, err := first.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Only here"})
	if err != nil {
		t.Fatal(err)
	}
	second := startTestDaemon(t, "second")
	if first.HostID() == second.HostID() {
		t.Error("the daemons share a host ID")
	}
	if _, err := second.Store().GetThread(ctx, thread.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("looking up the first daemon's thread on the second: %v", err)
	}

	// Identical migration timestamps show that both started from the same database.
	migrations := func(s *server.Server) [][]any {
		t.Helper()
		rows, err := s.Store().ReadQuery(ctx, "SELECT version, applied_at FROM schema_migrations ORDER BY version")
		if err != nil || len(rows.Values) == 0 {
			t.Fatalf("reading the migrations: %v", err)
		}
		return rows.Values
	}
	if !reflect.DeepEqual(migrations(first), migrations(second)) {
		t.Error("the daemons ran the migrations separately")
	}
}

func initSharedClonedRepos(t *testing.T) (string, string) {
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
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("# Shared Nova Repo\n\nInitial line.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoA, "add", "README.md")
	runGit(repoA, "commit", "-m", "initial commit")
	runGit(repoA, "remote", "add", "origin", bare)
	runGit(repoA, "push", "-u", "origin", "main")

	runGit(base, "clone", bare, repoB)
	return repoA, repoB
}

func TestPairingModeHealthzLifecycleAndTailscaleDiscovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	peer := startTestDaemon(t, "pair-peer")
	cli, err := client.New(client.Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL:         peer.URL(),
			WSURL:           peer.WSURL(),
			Token:           peer.Tokens().Full,
			Scope:           protocol.ScopeFull,
			ProtocolVersion: protocol.ProtocolVersion,
		},
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("cli.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	fetchHealth := func() (protocol.HealthStatus, string) {
		t.Helper()
		resp, err := http.Get(peer.URL() + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz: %v", err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /healthz: %v", err)
		}
		var hs protocol.HealthStatus
		if err := json.Unmarshal(raw, &hs); err != nil {
			t.Fatalf("unmarshal /healthz: %v", err)
		}
		return hs, string(raw)
	}

	// Initially not in pairing mode.
	hs, _ := fetchHealth()
	if hs.PairingMode || hs.PairingExpiresAt != nil {
		t.Fatalf("expected PairingMode=false initially, got %+v", hs)
	}

	// 1. Create pairing code -> /healthz reports pairingMode=true and never leaks the code.
	pc1, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "TS Pair", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("HostPairCreate #1: %v", err)
	}
	hs, rawBody := fetchHealth()
	if !hs.PairingMode || hs.PairingExpiresAt == nil {
		t.Fatalf("expected PairingMode=true after HostPairCreate, got %+v", hs)
	}
	if strings.Contains(rawBody, pc1.Code) {
		t.Fatalf("/healthz must never expose the pairing code itself: %s", rawBody)
	}

	// DiscoverTailscaleDetailed with PairingOnly=true discovers this real novad server!
	_, portStr, err := net.SplitHostPort(peer.Addr())
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", peer.Addr(), err)
	}
	var peerPort int
	if _, err := fmt.Sscanf(portStr, "%d", &peerPort); err != nil {
		t.Fatalf("parse port %q: %v", portStr, err)
	}
	mockTS := filepath.Join(t.TempDir(), "tailscale")
	tsScript := `#!/bin/sh
printf '%s\n' '{"BackendState":"Running","Self":{"ID":"self","HostName":"hub","DNSName":"hub.ts.net.","TailscaleIPs":["100.64.0.1"],"OS":"macos","Online":true},"Peer":{"peer1":{"ID":"peer1","HostName":"linux-pair","DNSName":"linux-pair.ts.net.","TailscaleIPs":["127.0.0.1"],"OS":"linux","Online":true}}}'
`
	testscript.Write(t, mockTS, tsScript)
	disc, err := hosts.DiscoverTailscaleDetailed(ctx, hosts.TailscaleDiscoverOptions{
		Binary:      mockTS,
		PairingOnly: true,
		Port:        peerPort,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed(PairingOnly): %v", err)
	}
	if len(disc.Peers) != 1 || !disc.Peers[0].PairingMode || disc.Peers[0].NovaHostID != peer.HostID() {
		t.Fatalf("expected 1 pairing peer matching real novad, got %+v", disc)
	}

	// 2. HostPairRevoke exits pairing mode -> /healthz reports pairingMode=false.
	revRes, err := cli.HostPairRevoke(ctx)
	if err != nil || !revRes.OK || revRes.Revoked != 1 {
		t.Fatalf("HostPairRevoke = (%+v, %v), want OK=true Revoked=1", revRes, err)
	}
	hs, _ = fetchHealth()
	if hs.PairingMode || hs.PairingExpiresAt != nil {
		t.Fatalf("expected PairingMode=false after HostPairRevoke, got %+v", hs)
	}
	discAfterRevoke, err := hosts.DiscoverTailscaleDetailed(ctx, hosts.TailscaleDiscoverOptions{
		Binary:      mockTS,
		PairingOnly: true,
		Port:        peerPort,
	})
	if err != nil {
		t.Fatalf("DiscoverTailscaleDetailed after revoke: %v", err)
	}
	if len(discAfterRevoke.Peers) != 0 || discAfterRevoke.TotalOnlinePeers != 1 || discAfterRevoke.NovaPeersCount != 1 || discAfterRevoke.PairingPeersCount != 0 {
		t.Fatalf("expected 0 pairing peers after revoke (total=1, nova=1, pairing=0), got %+v", discAfterRevoke)
	}

	// 3. Create pairing code #2 -> redeem via PairRedeem -> /healthz returns to pairingMode=false.
	pc2, err := cli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "TS Pair 2", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("HostPairCreate #2: %v", err)
	}
	hs, _ = fetchHealth()
	if !hs.PairingMode {
		t.Fatalf("expected PairingMode=true after HostPairCreate #2")
	}
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub-test"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()
	added, err := mgr.AddHost(ctx, protocol.HostAddParams{
		Name:      "linux-pair",
		Transport: protocol.HostTransportTailscale,
		Address:   peer.URL(),
		HTTPURL:   peer.URL(),
		PairCode:  pc2.Code,
	})
	if err != nil {
		t.Fatalf("AddHost(PairCode): %v", err)
	}
	if added.Transport != protocol.HostTransportTailscale || !added.HasToken {
		t.Fatalf("expected Tailscale transport and HasToken=true, got %+v", added)
	}
	hs, _ = fetchHealth()
	if hs.PairingMode || hs.PairingExpiresAt != nil {
		t.Fatalf("expected PairingMode=false after redemption, got %+v", hs)
	}
}

func TestBuildSSHArgsIncludesDoubleDashAndRejectsLeadingDash(t *testing.T) {
	args := hosts.BuildSSHArgs("/tmp/nova-ssh-1/abc", protocol.HostSSHConfig{
		Target:       "user@host.example.com",
		Port:         2222,
		IdentityFile: "/tmp/id_ed25519",
		RemotePort:   28480,
	})
	if len(args) < 2 || args[len(args)-2] != "--" || args[len(args)-1] != "user@host.example.com" {
		t.Fatalf("expected BuildSSHArgs to terminate options with '--' immediately before target, got %q", args)
	}

	for _, valid := range []protocol.HostSSHConfig{
		{Target: "user@host.example.com"},
		{Target: "my-vps", Port: 2222, RemotePort: 28480, IdentityFile: "/Users/alice/.ssh/id_ed25519"},
	} {
		if err := hosts.ValidateSSHConfig(valid); err != nil {
			t.Errorf("ValidateSSHConfig(%+v) unexpected error: %v", valid, err)
		}
	}

	invalidConfigs := []struct {
		name string
		cfg  protocol.HostSSHConfig
	}{
		{"empty-target", protocol.HostSSHConfig{Target: "   "}},
		{"leading-dash-target", protocol.HostSSHConfig{Target: "-oProxyCommand=id"}},
		{"padded-leading-dash-target", protocol.HostSSHConfig{Target: "  -Jjump"}},
		{"space-in-target", protocol.HostSSHConfig{Target: "user@host -oProxyCommand=id"}},
		{"newline-in-target", protocol.HostSSHConfig{Target: "user@host\n"}},
		{"nul-in-target", protocol.HostSSHConfig{Target: "user@host\x00"}},
		{"leading-dash-identity", protocol.HostSSHConfig{Target: "my-vps", IdentityFile: "-oProxyCommand=id"}},
		{"newline-in-identity", protocol.HostSSHConfig{Target: "my-vps", IdentityFile: "/tmp/key\n"}},
		{"negative-port", protocol.HostSSHConfig{Target: "my-vps", Port: -1}},
		{"oversized-port", protocol.HostSSHConfig{Target: "my-vps", Port: 65536}},
		{"negative-remote-port", protocol.HostSSHConfig{Target: "my-vps", RemotePort: -1}},
		{"oversized-remote-port", protocol.HostSSHConfig{Target: "my-vps", RemotePort: 70000}},
	}

	marker := filepath.Join(t.TempDir(), "ssh-should-not-run")
	fakeSSH := filepath.Join(t.TempDir(), "fake-ssh")
	script := fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 1\n", marker)
	testscript.Write(t, fakeSSH, script)
	tunnelMgr := hosts.NewSSHTunnelManager(
		hosts.WithSSHBinary(fakeSSH),
		hosts.WithSkipTCPReadyCheck(true),
	)
	t.Cleanup(func() { _ = tunnelMgr.Close() })

	hostMgr, err := hosts.NewManager(hosts.Config{
		LocalHostID: "hub-ssh-validation",
		SSHTunnels:  tunnelMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = hostMgr.Close() })

	ctx := context.Background()
	for _, tc := range invalidConfigs {
		if err := hosts.ValidateSSHConfig(tc.cfg); !errors.Is(err, hosts.ErrInvalidSSHConfig) {
			t.Errorf("ValidateSSHConfig(%s): expected ErrInvalidSSHConfig, got %v", tc.name, err)
		}
		if _, err := tunnelMgr.Open(ctx, "host-"+tc.name, tc.cfg); !errors.Is(err, hosts.ErrInvalidSSHConfig) {
			t.Errorf("SSHTunnelManager.Open(%s): expected ErrInvalidSSHConfig, got %v", tc.name, err)
		}
		if _, err := hostMgr.AddHost(ctx, protocol.HostAddParams{
			Name:      "bad-" + tc.name,
			Transport: protocol.HostTransportSSH,
			SSH:       &tc.cfg,
		}); !errors.Is(err, hosts.ErrInvalidSSHConfig) {
			t.Errorf("Manager.AddHost(%s): expected ErrInvalidSSHConfig, got %v", tc.name, err)
		}
		if _, err := hostMgr.TestHost(ctx, protocol.HostTestParams{
			Transport: protocol.HostTransportSSH,
			SSH:       &tc.cfg,
		}); !errors.Is(err, hosts.ErrInvalidSSHConfig) {
			t.Errorf("Manager.TestHost(%s): expected ErrInvalidSSHConfig, got %v", tc.name, err)
		}
	}

	validHost, err := hostMgr.AddHost(ctx, protocol.HostAddParams{
		Name:      "valid-ssh-host",
		Transport: protocol.HostTransportSSH,
		SSH:       &protocol.HostSSHConfig{Target: "my-vps"},
	})
	if err != nil {
		t.Fatalf("AddHost valid SSH: %v", err)
	}
	if _, err := hostMgr.UpdateHost(ctx, protocol.HostUpdateParams{
		ID:  validHost.ID,
		SSH: &protocol.HostSSHConfig{Target: "-oProxyCommand=id"},
	}); !errors.Is(err, hosts.ErrInvalidSSHConfig) {
		t.Errorf("Manager.UpdateHost invalid SSH: expected ErrInvalidSSHConfig, got %v", err)
	}

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("invalid SSH config spawned ssh subprocess; marker file exists: %v", err)
	}
}
