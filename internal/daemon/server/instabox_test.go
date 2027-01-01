package server_test

import (
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// pauseItself stops a machine behind the hub's back, as InstaBox does with an idle
// one. Anyone who asks for one of its ports would wake it.
func (m *mockSandboxAdapter) pauseItself(id string) {
	m.mu.Lock()
	sb := m.sandboxes[id]
	sb.State = sandbox.StateStopped
	m.sandboxes[id] = sb
	m.mu.Unlock()
	m.edgesMu.Lock()
	defer m.edgesMu.Unlock()
	for _, edge := range m.edges {
		edge.CloseClientConnections()
	}
}

func (h *sleepyHub) boxState() string {
	h.t.Helper()
	host, err := h.hub.Store().GetHost(h.t.Context(), h.hostID)
	if err != nil {
		h.t.Fatal(err)
	}
	return host.Sandbox.SandboxState
}

func TestHubLeavesAPausedInstaBoxMachineAsleep(t *testing.T) {
	t.Parallel()
	for name, pause := range map[string]func(h *sleepyHub){
		"while the hub was away": func(h *sleepyHub) {
			h.stopHub()
			h.box.pauseItself(h.boxID)
			h.box.knocks.Store(0)
			h.start()
		},
		"while the hub was connected": func(h *sleepyHub) {
			h.hub.ForgetSeenRunningForTest()
			h.box.pauseItself(h.boxID)
			h.box.knocks.Store(0)
		},
		"and InstaBox doesn't answer": func(h *sleepyHub) {
			h.stopHub()
			h.box.pauseItself(h.boxID)
			h.box.failGet.Store(true)
			h.box.knocks.Store(0)
			h.start()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderInstaBox)
			h.send(protocol.MessageSendParams{Text: "before"})
			h.awaitArrived("before")
			h.awaitTurnEnd()
			pause(h)

			ctx, now := t.Context(), time.Now()
			h.hub.MeetSandboxesForTest(ctx)
			h.hub.RenewBoatsForTest(ctx, now)
			h.hub.FindOldNovadsForTest(ctx)
			h.hub.RestartDeadNovadsForTest(ctx, time.Now)
			h.hub.ReapIdleSandboxesOnceForTest(ctx, now)
			h.cached(0)
			h.checkAsleep()
			if n := h.box.knocks.Load(); n != 0 {
				t.Fatalf("the hub sent the paused machine %d requests", n)
			}
			if h.box.failGet.Swap(false) {
				h.hub.ReapIdleSandboxesOnceForTest(ctx, now)
			}
			waitUntil(t, "the hub to note the pause", func() bool { return h.boxState() == sandbox.StateStopped })

			h.send(protocol.MessageSendParams{Text: "after"})
			h.awaitWake()
			h.box.finish <- nil
			h.awaitArrived("before", "after")
			h.checkAsleep()
		})
	}
}

// The hub can't know that the machine has just paused itself, so its message wakes it
// and has to arrive once.
func TestMessageMeetsAnInstaBoxMachineThatPausedItself(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderInstaBox)
	h.hub.ForgetSeenRunningForTest()
	h.box.pauseItself(h.boxID)
	h.send(protocol.MessageSendParams{Text: "hello"})
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello")
	h.checkAsleep()
}

// Each command takes InstaBox about 2 seconds, and the user waits for all of them.
func TestInstaBoxMachineWakesWithFewCommands(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderInstaBox)
	h.send(protocol.MessageSendParams{Text: "before"})
	h.awaitArrived("before")
	h.awaitTurnEnd()
	h.sleep()
	n := h.box.execCalls.Load()
	h.send(protocol.MessageSendParams{Text: "after"})
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("before", "after")
	// Who has novad's port, how novad is, and the setup.
	if n = h.box.execCalls.Load() - n; n != 3 {
		t.Errorf("the wake took %d commands, want 3", n)
	}
}

// InstaBox keeps a machine awake for an hour at most, and the user can allow more.
func TestInstaBoxLeaseLastsAsLongAsTheIdleTime(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderInstaBox)
	ctx := t.Context()
	if _, err := h.cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxAutoSleepMinutes":180}`)}); err != nil {
		t.Fatal(err)
	}
	awaitPeerEvents(t, ctx, h.cli, h.peer, h.hostID)
	now := time.Now().UTC()
	h.hub.RenewBoatsForTest(ctx, now)
	got := []int32{h.box.keepAlives.Load()}
	for _, after := range []time.Duration{20 * time.Minute, 35 * time.Minute, 40 * time.Minute, 70 * time.Minute, 4 * time.Hour} {
		h.hub.RenewBoatsForTest(ctx, now.Add(after))
		got = append(got, h.box.keepAlives.Load()-got[0])
	}
	if want := "[0 1 1 2 2]"; fmt.Sprint(got[1:]) != want {
		t.Fatalf("leases after 20, 35, 40 and 70 minutes and 4 hours: %v, want %s", got[1:], want)
	}
}

// If the hub goes away, a machine at work has its two hours, and one whose work has
// ended only its idle time.
func TestInstaBoxMachineGivesUpTheTimeForItsWork(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderInstaBox,
		provider.MockTurnScript{TextChunks: []string{"done"}}, provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	ctx, now := t.Context(), time.Now().UTC()
	check := func(when string, after time.Duration, want int32) {
		t.Helper()
		h.hub.RenewBoatsForTest(ctx, now.Add(after))
		if got := h.box.lastKeepTTL.Load(); got != want {
			t.Errorf("%s the machine has %d s, want %d", when, got, want)
		}
	}
	h.send(protocol.MessageSendParams{Text: "quick"})
	h.awaitArrived("quick")
	h.awaitTurnEnd()
	awaitPeerEvents(t, ctx, h.cli, h.peer, h.hostID)
	now = time.Now().UTC()
	check("just after a message, which may not have started its run,", 0, 2*60*60)
	h.send(protocol.MessageSendParams{Text: "work"})
	h.awaitArrived("quick", "work")
	now = time.Now().UTC()
	check("at work", 0, 2*60*60)
	if _, err := h.cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxAutoSleepMinutes":20}`)}); err != nil {
		t.Fatal(err)
	}
	h.box.lastKeepTTL.Store(0)
	h.hub.ForgetSeenRunningForTest()
	h.box.failGet.Store(true) // The hub can't tell whether it works.
	check("out of reach", 2*time.Minute, 2*60*60)
	h.box.failGet.Store(false)
	check("still at work", 3*time.Minute, 2*60*60)

	if _, err := h.cli.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: h.thread}); err != nil {
		t.Fatal(err)
	}
	h.awaitTurnEnd()
	check("after its work", 4*time.Minute, 20*60)
	n := h.box.keepAlives.Load()
	check("later", 10*time.Minute, 20*60)
	if h.box.keepAlives.Load() != n {
		t.Error("the idle machine got more time")
	}
}

func TestDeletePausedInstaBoxMachineKeepsItsChats(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderInstaBox, false)
	th := h.thread("Chat", 3)
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderInstaBox, SandboxID: h.sbID}); err != nil {
		t.Fatal(err)
	}
	// Nor can it start any more.
	broken := func() { t.Error("the delete woke the machine") }
	h.adapter.onStart.Store(&broken)
	err := h.delete(protocol.MethodSandboxDelete, h.sbID)
	h.wantRefused(err, "asleep")
	agreed := protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: agreed}); err != nil {
		t.Fatal(err)
	}
	h.wantKept(th.ID, 3)
	if n := h.adapter.deleteCalls.Load(); n != 1 {
		t.Errorf("deleted %d times", n)
	}
}

// Without a key for the machine, even the user's own wish has to wait.
func TestKeyThatMayNotSeeTheInstaBoxMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderInstaBox)
	h.stopHub()
	h.box.pauseItself(h.boxID)
	if err := h.creds.Delete(protocol.SandboxProviderInstaBox); err != nil {
		t.Fatal(err)
	}
	h.box.knocks.Store(0)
	h.start()
	h.hub.RenewBoatsForTest(t.Context(), time.Now())
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err == nil {
		t.Error("connected without a key")
	}
	if n := h.box.knocks.Load(); n != 0 {
		t.Errorf("the hub sent the machine %d requests", n)
	}
}
