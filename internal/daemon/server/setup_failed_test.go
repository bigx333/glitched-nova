package server_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func (h *tokenHub) sandboxMeta() protocol.HostSandboxMeta {
	h.t.Helper()
	host, err := h.cli.HostGet(h.t.Context(), protocol.HostGetParams{ID: h.hostID})
	if err != nil || host.Sandbox == nil {
		h.t.Fatalf("HostGet: %+v, %v", host, err)
	}
	return *host.Sandbox
}

// A setup can fail and leave the novad from before it running. That one answers,
// but it isn't what the hub set up: the next use has to try again.
func TestSandboxIsSetUpAgainAfterASetupThatFailed(t *testing.T) {
	h := newTokenHub(t)
	const why = "failed: listen 127.0.0.1:27583: address already in use"
	h.sleep()
	h.box.onLaunch(func(func()) {}) // the old one goes on
	h.box.answers.Store(".result", why)
	uses := map[string]func() error{
		"start": h.start,
		"connect": func() error {
			_, err := h.cli.HostConnect(t.Context(), h.hostID)
			return err
		},
	}
	for _, use := range []string{"start", "connect", "connect", "start"} {
		before := h.box.bootstraps()
		if err := uses[use](); err == nil || !strings.Contains(err.Error(), "address already in use") {
			t.Errorf("%s: error %v", use, err)
		}
		if h.box.bootstraps() != before+1 {
			t.Errorf("%s didn't set the sandbox up", use)
		}
		if meta := h.sandboxMeta(); !meta.NeedsBootstrap || !meta.SetupFailed {
			t.Errorf("after the %s that failed: %+v", use, meta)
		}
		// The hub sees that the machine runs, and that the old novad answers.
		h.hub.ReapIdleSandboxesOnceForTest(t.Context(), time.Now())
		if meta := h.sandboxMeta(); meta.SandboxState != sandbox.StateRunning {
			t.Errorf("the machine is %s", meta.SandboxState)
		}
	}

	h.box.answers.Delete(".result")
	h.box.onLaunch(nil)
	if err := uses["connect"](); err != nil {
		t.Fatal(err)
	}
	if meta := h.sandboxMeta(); meta.NeedsBootstrap || meta.SetupFailed {
		t.Errorf("after a setup that worked: %+v", meta)
	}
	before := h.box.bootstraps()
	if err := h.reconnect(); err != nil || h.box.bootstraps() != before {
		t.Errorf("a sandbox that is set up was set up again: %v", err)
	}
}

// Hubs before that one didn't note it, so this one has to look.
func TestHubFindsTheOldNovadThatAnEarlierHubLeft(t *testing.T) {
	h := newTokenHub(t)
	const look = "daemon.json"
	before := h.box.bootstraps()
	next := func(what string, failed, setUp bool) {
		t.Helper()
		h.hub.FindOldNovadsForTest(t.Context())
		if meta := h.sandboxMeta(); meta.SetupFailed != failed {
			t.Errorf("%s: %+v", what, meta)
		}
		if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
			t.Fatal(err)
		}
		if got := h.box.bootstraps() > before; got != setUp {
			t.Errorf("%s: its next use set it up: %v", what, got)
		}
		before = h.box.bootstraps()
	}
	h.box.answers.Store(look, "sh: something else")
	next("no clear answer", false, false)
	h.box.answers.Store(look, "nova-old-novad-left\n")
	h.box.works.Store(true)
	next("it works", false, false)
	h.box.works.Store(false)
	next("it is idle", true, true)
	next("it was set up", false, false)

	// What starts to work after the hub has looked is left alone too, by every
	// use, until it is done.
	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	h.box.works.Store(true)
	for use, err := range map[string]error{"connect": func() error { _, err := h.cli.HostConnect(t.Context(), h.hostID); return err }(), "start": h.start()} {
		if err != nil || h.box.bootstraps() != before {
			t.Errorf("%s of one that works: %v, set up %d times", use, err, h.box.bootstraps()-before)
		}
	}
	next("it still works", true, false)
	h.box.works.Store(false)
	next("it is done", true, true)
	if meta := h.sandboxMeta(); meta.SetupFailed || meta.NeedsBootstrap {
		t.Errorf("at the end: %+v", meta)
	}
}

// Only Boat needs a setup at the next connect, but every sandbox's start tries
// again after one that failed, until it worked.
func TestStartAfterAFailedSetupOfADockerSandbox(t *testing.T) {
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	box := newTokenBox(t)
	box.providerID = protocol.SandboxProviderDocker
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	if err := secrets.Set(protocol.SandboxProviderDocker, map[string]string{sandbox.CredAPIKey: "key_1234"}); err != nil {
		t.Fatal(err)
	}
	hub := startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, box), NovadBinaryPath: stubNovadBinary(t)})
	h := &tokenHub{t: t, box: box, hub: hub, cli: newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)}
	made, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	h.hostID, h.id = made.Host.ID, made.Sandbox.ID
	hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	for i, want := range []int{1, 0} {
		before := box.bootstraps()
		if err := h.start(); err != nil || box.bootstraps()-before != want || h.sandboxMeta().SetupFailed {
			t.Errorf("start %d: %v, set up %d times, %+v", i, err, box.bootstraps()-before, h.sandboxMeta())
		}
	}
}

func TestHubLeavesAGoodSetupAlone(t *testing.T) {
	h := newTokenHub(t)
	h.box.answers.Store("daemon.json", "nova-setup-complete\n")
	before := h.box.bootstraps()
	h.hub.FindOldNovadsForTest(t.Context())
	h.box.answers.Store("daemon.json", "nova-old-novad-left\n") // isn't asked again
	h.hub.FindOldNovadsForTest(t.Context())
	if err := h.reconnect(); err != nil || h.sandboxMeta().SetupFailed || h.box.bootstraps() != before {
		t.Errorf("set up again: %v", err)
	}
}

// A setup can fail while a connection from before it is being made. That one must not
// take the mark away with which the next use sets novad up.
func TestConnectKeepsTheMarkOfASetupThatFailedMeanwhile(t *testing.T) {
	t.Run("the machine had no mark", func(t *testing.T) {
		h := newTokenHub(t)
		connectWhileASetupFails(t, h)
	})
	t.Run("the connection resolved an earlier mark", func(t *testing.T) {
		h := newTokenHub(t)
		h.resumeOutside()
		connectWhileASetupFails(t, h)
	})
}

func connectWhileASetupFails(t *testing.T, h *tokenHub) {
	t.Helper()
	h.disconnect()
	fail := func() { h.hub.NoteSetupFailedForTest(context.WithoutCancel(t.Context()), h.hostID) }
	before := h.box.bootstraps()
	h.box.beforeDial.Store(&fail)
	waitUntil(t, "a new connection", func() bool { // The hub itself makes some too.
		if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
			t.Fatal(err)
		}
		if h.box.beforeDial.Load() == nil {
			return true
		}
		h.disconnect()
		return false
	})
	// This is the next use, or the one above was if the hub's own came first.
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil || h.box.bootstraps() != before+1 {
		t.Errorf("its next use: %v, set up %d times, %+v", err, h.box.bootstraps()-before, h.sandboxMeta())
	}
	if meta := h.sandboxMeta(); meta.NeedsBootstrap || meta.SetupFailed {
		t.Errorf("after that: %+v", meta)
	}
}

// A connect that waited for a start has nothing left to set up.
func TestConnectDoesNotRepeatTheSetupOfAStart(t *testing.T) {
	h := newTokenHub(t)
	h.disconnect()
	// The hub also connects on its own. Hold the start's lock before
	// making the failed setup visible to any connection.
	unlock := sync.OnceFunc(h.hub.LockLifecycle(h.id))
	defer unlock()
	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	done := make(chan error, 1)
	go func() {
		_, err := h.cli.HostConnect(t.Context(), h.hostID)
		done <- err
	}()
	waitUntil(t, "the connect", func() bool {
		host, err := h.hub.Store().GetHost(t.Context(), h.hostID)
		return err == nil && host.Status == protocol.HostStatusConnecting && h.hub.WaitingForLifecycle(h.id) > 0
	})
	if _, err := h.hub.Store().ChangeHost(t.Context(), h.hostID, func(host *protocol.Host) (func() error, error) {
		host.Sandbox.NeedsBootstrap, host.Sandbox.SetupFailed = false, false // as the start does
		return nil, nil
	}); err != nil {
		t.Error(err)
	}
	before := h.box.bootstraps()
	unlock()
	if err := <-done; err != nil || h.box.bootstraps() != before {
		t.Errorf("%v, set up %d times more", err, h.box.bootstraps()-before)
	}
}
