package server_test

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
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
	next := func(what string, setUp bool) {
		t.Helper()
		h.hub.FindOldNovadsForTest(t.Context())
		if meta := h.sandboxMeta(); meta.SetupFailed != setUp {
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
	next("no clear answer", false)
	h.box.answers.Store(look, "nova-old-novad-left\n")
	h.box.works.Store(true)
	next("it works", false)
	h.box.works.Store(false)
	next("it is idle", true)
	next("it was set up", false)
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
