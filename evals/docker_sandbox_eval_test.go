//go:build eval

package evals

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

func requireLocalDocker(t *testing.T) *sandbox.DockerAdapter {
	t.Helper()
	adapter := sandbox.NewDockerAdapter()
	probeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := adapter.ValidateCredentials(probeCtx, nil)
	if err != nil || status.Valid == nil || !*status.Valid {
		t.Skipf("skipping Docker sandbox eval: local Docker socket unreachable (err=%v status=%+v)", err, status)
	}
	return adapter
}

func TestEval_DockerSandboxCaptainE2E(t *testing.T) {
	dockerAdapter := requireLocalDocker(t)
	env := startEvalEnv(t)

	// 1. Provision an ephemeral Docker sandbox via novad RPC (builds/reuses the
	// v2 base image and bootstraps novad inside the container).
	createCtx, createCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer createCancel()

	sbName := fmt.Sprintf("nova-eval-sbx-%d", time.Now().UnixNano()%1000000)
	sbRes, err := env.Client.SandboxCreate(createCtx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderDocker,
		Name:       sbName,
		Size:       "small",
		Ephemeral:  true,
	})
	if err != nil {
		t.Fatalf("sandbox.create (docker, ephemeral): %v", err)
	}
	if sbRes == nil || strings.TrimSpace(sbRes.Sandbox.ID) == "" {
		t.Fatalf("sandbox.create returned empty sandbox instance: %+v", sbRes)
	}
	if sbRes.Host == nil || strings.TrimSpace(sbRes.Host.ID) == "" {
		t.Fatalf("sandbox.create returned no host record: %+v", sbRes)
	}

	sandboxID := sbRes.Sandbox.ID
	hostID := sbRes.Host.ID
	t.Logf("provisioned ephemeral Docker sandbox id=%s hostId=%s image=%s", sandboxID, hostID, sbRes.Sandbox.Image)

	// Safety net cleanup so test failures never leave orphan Docker containers behind.
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanCancel()
		_ = dockerAdapter.Delete(cleanCtx, nil, sandboxID)
	})

	if sbRes.Host.Status != protocol.HostStatusOnline {
		connCtx, connCancel := context.WithTimeout(context.Background(), 20*time.Second)
		connected, cerr := env.Client.HostConnect(connCtx, hostID)
		connCancel()
		if cerr != nil {
			t.Fatalf("host.connect(%s): %v", hostID, cerr)
		}
		if connected.Status != protocol.HostStatusOnline {
			t.Fatalf("expected sandbox host %s online, got %q (lastError=%q)", hostID, connected.Status, connected.LastError)
		}
	}

	// 2. Verify provider.list on the Docker sandbox host reports claude and codex available.
	provCtx, provCancel := context.WithTimeout(context.Background(), 45*time.Second)
	hostProviders := listHostProviders(t, provCtx, env.Client, hostID)
	provCancel()

	avail := make(map[string]protocol.ProviderInfo, len(hostProviders))
	for _, p := range hostProviders {
		avail[p.ID] = p
		t.Logf("sandbox host provider: id=%s available=%t authenticated=%t version=%q binary=%q",
			p.ID, p.Available, p.Authenticated, p.Version, p.BinaryPath)
	}
	for _, want := range []string{provider.ClaudeDriverID, provider.CodexDriverID} {
		p, ok := avail[want]
		if !ok || !p.Available {
			t.Fatalf("expected sandbox host %s provider.list to report %q available; got %+v", hostID, want, p)
		}
	}

	// 3. Launch a Captain on the Docker sandbox host. AutoStart only when an
	// authenticated provider is present inside the container; otherwise create
	// the Captain in idle state and still verify full remote RPC + teardown.
	var (
		selectedProvider string
		selectedModel    string
		autoStart        bool
	)
	for _, id := range []string{provider.ClaudeDriverID, provider.CodexDriverID, provider.AntigravityDriverID} {
		if p, ok := avail[id]; ok && p.Available && p.Authenticated {
			selectedProvider = p.ID
			selectedModel = strings.TrimSpace(p.DefaultModel)
			autoStart = true
			break
		}
	}
	if selectedProvider == "" {
		selectedProvider = provider.ClaudeDriverID
		t.Logf("no authenticated CLI credentials inside ephemeral Docker container; launching remote Captain with AutoStart=false")
	} else {
		t.Logf("launching AutoStart Captain on Docker sandbox host using authenticated provider=%s model=%q", selectedProvider, selectedModel)
	}

	projCtx, projCancel := context.WithTimeout(context.Background(), 30*time.Second)
	remoteProj, err := env.Client.ProjectCreate(projCtx, protocol.ProjectCreateParams{
		HostID:   hostID,
		Name:     "Eval Docker Project",
		RootPath: "/workspace/eval-project",
		InitGit:  true,
	})
	projCancel()
	if err != nil {
		t.Fatalf("project.create on Docker host %s: %v", hostID, err)
	}

	capCtx, capCancel := context.WithTimeout(context.Background(), 30*time.Second)
	captain, err := env.Client.CaptainCreate(capCtx, protocol.CaptainCreateParams{
		Title:          "Eval Docker Captain",
		HostID:         hostID,
		ProjectID:      remoteProj.ID,
		WorktreeMode:   "checkout",
		ProviderID:     selectedProvider,
		ModelID:        selectedModel,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      autoStart,
		Meta: protocol.CaptainMeta{
			Alias:       "docker-eval-captain",
			Description: "Ephemeral Docker sandbox Captain eval",
		},
	})
	capCancel()
	if err != nil {
		t.Fatalf("captain.create on Docker host %s: %v", hostID, err)
	}
	if captain.HostID != hostID {
		t.Fatalf("expected Captain hostId=%q, got %q", hostID, captain.HostID)
	}

	if autoStart {
		settled, msgs := waitForTurnSettle(t, env.Client, captain.ID, 3*time.Minute)
		assertNoSchemaErrorString(t, "docker captain.lastError", settled.LastError)
		assertNoProviderSchemaErrors(t, msgs)
		if settled.Status == protocol.ThreadStatusError {
			t.Fatalf("Docker Captain bootstrap ended in error status (lastError=%q)", settled.LastError)
		}
		if intro := assistantResponseText(msgs); intro == "" {
			t.Fatalf("Docker Captain bootstrap produced empty assistant introduction (messages=%d)", len(msgs))
		}
	}

	// 4. Verify captain.list, captain.update, and captain.crewList transparently
	// route to the Docker sandbox host.
	rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer rpcCancel()

	capList, err := env.Client.CaptainList(rpcCtx)
	if err != nil {
		t.Fatalf("captain.list: %v", err)
	}
	foundCaptain := false
	for _, c := range capList.Captains {
		if c.ID == captain.ID && c.HostID == hostID {
			foundCaptain = true
			break
		}
	}
	if !foundCaptain {
		t.Fatalf("captain.list did not include remote Docker Captain %s on host %s", captain.ID, hostID)
	}

	updatedTitle := "Eval Docker Captain Updated"
	updated, err := env.Client.CaptainUpdate(rpcCtx, protocol.CaptainUpdateParams{
		ID:    captain.ID,
		Title: &updatedTitle,
		Meta: protocol.CaptainMeta{
			Alias:       "docker-eval-captain-updated",
			Description: "Updated remote Captain metadata",
		},
	})
	if err != nil {
		t.Fatalf("captain.update(%s): %v", captain.ID, err)
	}
	if updated.Title != updatedTitle {
		t.Fatalf("captain.update title mismatch: got %q want %q", updated.Title, updatedTitle)
	}

	crew, err := env.Client.CaptainCrewList(rpcCtx, captain.ID)
	if err != nil {
		t.Fatalf("captain.crewList(%s): %v", captain.ID, err)
	}
	if crew == nil {
		t.Fatalf("captain.crewList(%s) returned nil", captain.ID)
	}

	// 5. Deleting the last thread on an ephemeral Docker sandbox must
	// tear down the host record and remove the Docker container.
	delCtx, delCancel := context.WithTimeout(context.Background(), 45*time.Second)
	_, refusal := env.Client.ThreadDelete(delCtx, captain.ID)
	ask := protocol.SandboxDeletesToConfirm(refusal)
	if len(ask) != 1 {
		delCancel()
		t.Fatalf("expected a sandbox confirmation, got %v", refusal)
	}
	if _, err := env.Client.ThreadDeleteWith(delCtx, protocol.ThreadDeleteParams{ID: captain.ID, Agreed: []string{ask[0].AgreeID()}}); err != nil {
		delCancel()
		t.Fatalf("thread.delete(%s): %v", captain.ID, err)
	}
	delCancel()

	teardownDeadline := time.Now().Add(20 * time.Second)
	containerRemoved := false
	for time.Now().Before(teardownDeadline) {
		checkCtx, checkCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, gerr := dockerAdapter.Get(checkCtx, nil, sandboxID)
		checkCancel()
		if errors.Is(gerr, sandbox.ErrSandboxNotFound) {
			containerRemoved = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !containerRemoved {
		t.Fatalf("expected ephemeral Docker container %s to be automatically removed after thread.delete(%s)", sandboxID, captain.ID)
	}

	hostCheckCtx, hostCheckCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer hostCheckCancel()
	if h, herr := env.Client.HostGet(hostCheckCtx, protocol.HostGetParams{ID: hostID}); herr == nil {
		t.Fatalf("expected ephemeral sandbox host %s to be removed after thread.delete, still found %+v", hostID, h)
	}
}
