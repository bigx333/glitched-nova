package server_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// novad on a machine has ended, and the hub hasn't noticed yet. Connect starts it.
func TestConnectRepairsADeadNovad(t *testing.T) {
	d := newDeadBox(t, false)
	before := d.box.bootstraps()
	d.disconnect()
	d.revive()
	if _, err := d.cli.HostConnect(t.Context(), d.hostID); err != nil || d.box.bootstraps() != before+1 {
		t.Errorf("%v, set up %d times", err, d.box.bootstraps()-before)
	}
	if h := d.row(); h.Status != protocol.HostStatusOnline || h.LastError != "" || d.box.startCalls.Load() != d.starts {
		t.Errorf("%s, %q, woken %d times", h.Status, h.LastError, d.box.startCalls.Load()-d.starts)
	}
}

// The hub itself is no sandbox, and connecting to it works as ever.
func TestConnectToTheHubItself(t *testing.T) {
	d := &deadBox{tokenHub: newTokenHub(t)}
	for _, id := range []string{"", "local"} {
		if _, err := d.cli.HostConnect(t.Context(), id); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
}

// Boat stopped the machine, and the hub hasn't noticed. Connect wakes it at once.
func TestConnectWakesAMachineThatBoatStopped(t *testing.T) {
	for _, looksOpen := range []bool{false, true} {
		d := &deadBox{tokenHub: newTokenHub(t)}
		if !looksOpen {
			d.disconnect()
			d.die()
			d.revive()
		}
		starts := d.box.startCalls.Load()
		id := d.row().Sandbox.SandboxID
		d.box.mockSandboxAdapter.mu.Lock()
		inst := d.box.sandboxes[id]
		inst.State = sandbox.StateStopped
		d.box.sandboxes[id] = inst
		d.box.mockSandboxAdapter.mu.Unlock()
		if _, err := d.cli.HostConnect(t.Context(), d.hostID); err != nil || d.box.startCalls.Load() != starts+1 {
			t.Errorf("connection open %v: %v, woken %d times", looksOpen, err, d.box.startCalls.Load()-starts)
		}
	}
}

// A chat's repair ends between the failed dial of Connect and its look at the machine.
func TestConnectWhileAChatRepairs(t *testing.T) {
	d := &deadBox{tokenHub: newTokenHub(t)}
	th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d.disconnect()
	d.die()
	d.revive()
	before := d.box.bootstraps()
	var once atomic.Bool
	d.hub.AtStepForTest(func(step string) {
		if step != "unreached" || !once.CompareAndSwap(false, true) {
			return
		}
		_, _ = d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID, Limit: 50, Opened: true})
		waitUntil(t, "the chat's repair", func() bool { return d.row().Status == protocol.HostStatusOnline })
	})
	if _, err := d.cli.HostConnect(t.Context(), d.hostID); err != nil || d.box.bootstraps() != before+1 || !once.Load() {
		t.Errorf("%v, set up %d times", err, d.box.bootstraps()-before)
	}
}

// A novad that runs and doesn't answer stays, and Connect says so in words.
func TestConnectSaysThatNovadIsNotAnswering(t *testing.T) {
	d := &deadBox{tokenHub: newTokenHub(t)}
	th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d.disconnect()
	d.box.hangs.Store(true)
	before := d.box.bootstraps()
	if _, err := d.cli.HostConnect(t.Context(), d.hostID); err == nil || strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "answering") || strings.Contains(err.Error(), "looks at it") {
		t.Errorf("it says %v", err)
	}
	read := func() string {
		_, err := d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID, Opened: true})
		if err == nil {
			return ""
		}
		return err.Error()
	}
	if text := read(); !strings.Contains(text, "looks at it") {
		t.Errorf("a chat says %q while the hub looks", text)
	}
	waitUntil(t, "the hub has looked", func() bool {
		text := read()
		return strings.Contains(text, "isn't answering") && !strings.Contains(text, "looks at it")
	})
	if n := d.box.bootstraps() - before; n != 0 {
		t.Errorf("set up %d times", n)
	}
}

// The watcher has found it dead and left it to the next use. A chat that the hub has
// no copy of says what happens, and not that the user should wake the machine.
func TestReadingAMarkedMachineSaysWhatHappens(t *testing.T) {
	d := &deadBox{tokenHub: newTokenHub(t)}
	th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d.disconnect()
	d.die()
	d.passes(4)
	if !d.row().Sandbox.NeedsBootstrap {
		t.Fatal("the watcher didn't mark it")
	}
	d.revive()
	before := d.box.bootstraps()
	if _, err := d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID, Limit: 50, Opened: true}); err != nil && !strings.Contains(err.Error(), "isn't answering") {
		t.Errorf("it says %v", err)
	}
	waitUntil(t, "the repair", func() bool { return d.row().Status == protocol.HostStatusOnline })
	if n := d.box.bootstraps() - before; n != 1 {
		t.Errorf("set up %d times", n)
	}
}

// Once the hub has marked it, the app reads only the copy. Opening the chat repairs it all
// the same, but doesn't wake a machine that sleeps.
func TestReadingTheCopyRepairsOnlyWhatRuns(t *testing.T) {
	for _, state := range []string{"dead", "dead, and only the connection shows it", "asleep"} {
		sleeps := state == "asleep"
		d := &deadBox{tokenHub: newTokenHub(t)}
		th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
		if err != nil {
			t.Fatal(err)
		}
		switch state {
		case "dead":
			d.disconnect()
			d.die()
			d.passes(4)
		case "asleep":
			d.disconnect()
			d.sleep()
		default:
			d.die()
			waitUntil(t, "the end of the connection", func() bool { return d.hub.Hosts().ConnectedPeerClient(d.hostID) == nil })
			if h, err := d.hub.Store().GetHost(t.Context(), d.hostID); err != nil || h.Status != protocol.HostStatusOnline {
				t.Fatalf("the store says %s, %v", h.Status, err)
			}
		}
		if !sleeps {
			d.revive()
		}
		before, starts := d.box.bootstraps(), d.box.startCalls.Load()
		read := func(opened bool) {
			if _, err := d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID, Limit: 50, CacheOnly: true, Opened: opened}); err != nil {
				t.Errorf("%s: %v", state, err)
			}
		}
		read(false)
		time.Sleep(300 * time.Millisecond)
		if n := d.box.bootstraps() - before; n != 0 {
			t.Errorf("%s: set up %d times for what the app reads by itself", state, n)
		}
		read(true)
		if sleeps {
			time.Sleep(300 * time.Millisecond)
		} else {
			waitUntil(t, "the repair", func() bool { return d.hub.Hosts().ConnectedPeerClient(d.hostID) != nil })
		}
		if n := d.box.bootstraps() - before; (n != 0) == sleeps || d.box.startCalls.Load() != starts {
			t.Errorf("%s: set up %d times, woken %d times", state, n, d.box.startCalls.Load()-starts)
		}
	}
}

// A read that its caller gave up starts nothing.
func TestALeftReadRepairsNothing(t *testing.T) {
	d := &deadBox{tokenHub: newTokenHub(t)}
	th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	d.disconnect()
	d.die()
	d.revive()
	before := d.box.bootstraps()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.hub.Hosts().ProxyRPC(ctx, d.hostID, protocol.MethodThreadCreate, protocol.ThreadCreateParams{Title: th.ID}); err == nil {
		t.Error("it was answered")
	}
	time.Sleep(300 * time.Millisecond)
	if n := d.box.bootstraps() - before; n != 0 {
		t.Errorf("set up %d times", n)
	}
}

// Opening a chat there, or a new one, starts the repair, and says so meanwhile. What
// the apps read by themselves doesn't.
func TestReadingRepairsADeadNovad(t *testing.T) {
	for name, tc := range map[string]struct {
		use     func(d *deadBox, thread string) error
		repairs bool
	}{
		"its chat": {func(d *deadBox, thread string) error {
			_, err := d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: thread, Limit: 50, Opened: true})
			return err
		}, true},
		"its chat, to keep up": {func(d *deadBox, thread string) error {
			_, err := d.hub.Hosts().ProxyRPC(t.Context(), d.hostID, protocol.MethodMessageList, protocol.MessageListParams{ThreadID: thread, Limit: 200})
			_, _ = d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: thread, Limit: 200})
			return err
		}, false},
		"a new thread": {func(d *deadBox, _ string) error {
			_, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "new", ProviderID: "mock", ModelID: "mock-sonnet"})
			return err
		}, true},
		"its files": {func(d *deadBox, thread string) error {
			_, err := d.cli.GitStatus(t.Context(), protocol.GitStatusParams{ThreadID: thread})
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := &deadBox{tokenHub: newTokenHub(t)}
			th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
			if err != nil {
				t.Fatal(err)
			}
			d.disconnect()
			d.die()
			d.revive()
			before := d.box.bootstraps()
			for range 3 { // An open chat asks again and again.
				err = tc.use(d, th.ID)
				if tc.repairs && err != nil && !strings.Contains(err.Error(), "isn't answering") {
					t.Errorf("it says %v", err)
				}
			}
			if !tc.repairs {
				if err == nil || d.box.bootstraps() != before {
					t.Errorf("%v, set up %d times", err, d.box.bootstraps()-before)
				}
				return
			}
			waitUntil(t, "the repair", func() bool { return d.row().Status == protocol.HostStatusOnline })
			if err := tc.use(d, th.ID); err != nil || d.box.bootstraps() != before+1 {
				t.Errorf("after the repair: %v, set up %d times", err, d.box.bootstraps()-before)
			}
		})
	}
}

// revive has the next novad that is launched take the port.
func (d *deadBox) revive() {
	d.box.onLaunch(func(run func()) { d.box.answers.Delete(askPort); run() })
}
