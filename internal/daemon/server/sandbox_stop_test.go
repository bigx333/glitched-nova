package server_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// holdStop has the next stop wait in its middle. begun closes when it is there.
func (m *mockSandboxAdapter) holdStop() (begun chan struct{}, goOn func()) {
	begun, release := make(chan struct{}), make(chan struct{})
	hold := func() {
		m.onStop.Store(nil)
		close(begun)
		<-release
	}
	m.onStop.Store(&hold)
	return begun, func() { close(release) }
}

func (h *sandboxHub) stored(state string) func() bool {
	return func() bool {
		host, err := h.cli.HostGet(h.ctx, protocol.HostGetParams{ID: h.hostID})
		return err == nil && host.Sandbox != nil && host.Sandbox.SandboxState == state && host.Status != protocol.HostStatusOnline
	}
}

// Docker's stop has two steps: novad finishes, then the container ends. A caller
// who gives up in between must not leave a container without its novad.
func TestSandboxStopFinishesWithoutItsCaller(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	begun, goOn := h.adapter.holdStop()

	ctx, giveUp := context.WithCancel(h.ctx)
	defer giveUp()
	answer := make(chan error, 1)
	go func() {
		_, err := h.cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: h.sbID})
		answer <- err
	}()
	select {
	case <-begun:
	case err := <-answer:
		t.Fatalf("the stop didn't begin: %v", err)
	}
	giveUp()
	err := <-answer
	_, listErr := h.cli.HostList(h.ctx, protocol.HostListParams{}) // The hub has read the cancellation by then.
	goOn()
	if err == nil || listErr != nil {
		t.Fatalf("the caller gave up: %v; the hub's hosts: %v", err, listErr)
	}

	waitFor(t, h.stored(sandbox.StateStopped), "the hub didn't store the sandbox as stopped")
	h.adapter.mu.Lock()
	defer h.adapter.mu.Unlock()
	if state := h.adapter.sandboxes[h.sbID].State; state != sandbox.StateStopped {
		t.Errorf("the container is %s", state)
	}
}

// The stop of a sandbox can take longer than the hub has for its own end. The
// hub's turns get theirs all the same.
func TestShutdownStoresTurnsBeforeItWaitsForASandbox(t *testing.T) {
	for _, idle := range []bool{true, false} {
		name, every := "the user stops it", time.Hour
		if idle {
			name, every = "it goes to sleep", 20*time.Millisecond
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			dir := t.TempDir()
			adapter := newMockSandboxAdapter(t, protocol.SandboxProviderDocker, startTestSandbox(t))
			creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
			if err := creds.Set(protocol.SandboxProviderDocker, map[string]string{sandbox.CredAPIKey: "key_1234"}); err != nil {
				t.Fatal(err)
			}
			mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
			hub, err := server.New(server.Config{
				DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(mock), Sandboxes: sandbox.NewRegistry(creds, adapter),
				SkipSandboxBootstrap: true, SandboxIdleCheckInterval: every, DisableCLIUpdateChecker: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := hub.Start(ctx); err != nil {
				t.Fatal(err)
			}
			cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)

			project, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Here", RootPath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: project.ID, ProviderID: provider.MockDriverID, ModelID: "mock-model", WorktreeMode: "checkout"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Work"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return hub.Engine().ActiveRunCount() == 1 }, "the hub's own turn didn't begin")

			begun, goOn := adapter.holdStop()
			made, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "box", AutoStopIdleMs: 80})
			if err != nil {
				t.Fatal(err)
			}
			if !idle {
				go func() { _, _ = cli.SandboxStop(ctx, protocol.SandboxActionParams{SandboxID: made.Sandbox.ID}) }()
			}
			select {
			case <-begun:
			case <-ctx.Done():
				t.Fatal("the stop didn't begin")
			}

			// Nor do they wait for a client that stopped sending.
			stalled, err := net.DialTimeout("tcp", hub.Addr(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer stalled.Close()
			fmt.Fprintf(stalled, "POST /api/attachments HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: multipart/form-data; boundary=test\r\nContent-Length: 1000\r\nExpect: 100-continue\r\n\r\n", hub.Addr(), hub.Tokens().Full)
			if line, err := bufio.NewReader(stalled).ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") {
				t.Fatalf("upload: %s %v", line, err)
			}

			ended := make(chan struct{})
			go func() {
				defer close(ended)
				limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = hub.Shutdown(limit)
			}()
			select {
			case <-ended:
			case <-time.After(20 * time.Second):
				t.Error("the hub waits for the sandbox past its own limit")
			}
			// The process ends here, so what isn't stored by now is lost. Until it
			// does, the stop still writes: nobody else may have the store.
			if held, _, err := lifecycle.IsLockHeld(dir); err != nil || !held {
				t.Errorf("the lock is free before the last writer is done: %v", err)
			}
			early, err := store.Open(context.Background(), store.Options{DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer early.Close()
			if runs, err := early.ListRuns(context.Background(), th.ID); err != nil || len(runs) != 1 || runs[0].CompletedAt == nil {
				t.Errorf("the turn has no end when the process ends: %+v, %v", runs, err)
			}
			goOn()
			<-ended
			waitFor(t, func() bool { held, _, err := lifecycle.IsLockHeld(dir); return err == nil && !held }, "the lock stays held")

			st, err := store.Open(context.Background(), store.Options{DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			runs, err := st.ListRuns(context.Background(), th.ID)
			if err != nil || len(runs) != 1 || runs[0].CompletedAt == nil {
				t.Errorf("the hub's own turn has no end: %+v, %v", runs, err)
			}
		})
	}
}

// A hub that ended during a stop finds the container stopped later on.
func TestHubNotesADockerSandboxThatStoppedWithoutIt(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.hub.ReapIdleSandboxesOnceForTest(h.ctx, time.Now())
	if !h.stored(sandbox.StateStopped)() {
		t.Error("the hub still thinks that it runs")
	}
	if n := h.adapter.startCalls.Load(); n != 0 {
		t.Errorf("the sandbox was started %d times", n)
	}
}

// The pass that notes it may look just before the user starts the sandbox.
func TestHubDoesNotUndoAStartItMissed(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	h.restart()
	stops := h.adapter.stopCalls.Load()
	looked := make(chan struct{})
	onStart := func() {
		h.adapter.onStart.Store(nil)
		go func() { defer close(looked); h.hub.ReapIdleSandboxesOnceForTest(h.ctx, time.Now()) }()
		waitFor(t, func() bool { return h.hub.WaitingForLifecycle(h.sbID) > 0 }, "the pass doesn't wait for the start")
	}
	h.adapter.onStart.Store(&onStart)
	if _, err := h.cli.SandboxStart(h.ctx, protocol.SandboxActionParams{SandboxID: h.sbID}); err != nil {
		t.Fatal(err)
	}
	<-looked
	if n := h.adapter.stopCalls.Load() - stops; n != 0 {
		t.Errorf("the sandbox was stopped %d times", n)
	}
	host, err := h.cli.HostGet(h.ctx, protocol.HostGetParams{ID: h.hostID})
	if err != nil || host.Sandbox.SandboxState != sandbox.StateRunning {
		t.Errorf("the hub thinks that it is %+v, %v", host.Sandbox, err)
	}
}
