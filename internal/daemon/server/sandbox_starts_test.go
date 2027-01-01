package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// countingBoat is a provider that counts starts.
type countingBoat struct {
	*gatedBoat
	left  atomic.Int32 // of 200, or -1 if it doesn't say
	asked atomic.Int32
}

func (a *countingBoat) CountsStarts() {}

func (a *countingBoat) Account(context.Context, map[string]string) (protocol.SandboxAccount, error) {
	a.asked.Add(1)
	left := int(a.left.Load())
	if left < 0 {
		return protocol.SandboxAccount{}, errors.New("no answer")
	}
	return protocol.SandboxAccount{StartsPerDay: 200, StartsLeft: left}, nil
}

func newCountingHub(t *testing.T, left int) *sleepyHub {
	t.Helper()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.stopHub()
	h.counts = &countingBoat{gatedBoat: h.box}
	h.counts.left.Store(int32(left))
	h.start()
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
		t.Fatal(err)
	}
	return h
}

// idle has the hub look for idle sandboxes as if d had passed.
func (h *sleepyHub) idle(d time.Duration) (asleep bool) {
	h.t.Helper()
	h.hub.ReapIdleSandboxesOnceForTest(h.t.Context(), time.Now().Add(d))
	host, err := h.hub.Store().GetHost(h.t.Context(), h.hostID)
	if err != nil {
		h.t.Fatal(err)
	}
	return host.Status == protocol.HostStatusStopped
}

// watch returns a wait for the end of the next turn, by when the hub has also had what
// the machine told of it. Until then each event is activity there, which keeps the
// machine up however late the hub thinks it is.
func (h *sleepyHub) watch() (awaitTurnEnd func()) {
	h.t.Helper()
	live := h.hub.Engine().Hub().Subscribe(orchestrator.EventFilter{ThreadID: h.thread})
	h.t.Cleanup(live.Close)
	return func() {
		h.t.Helper()
		timeout := time.After(30 * time.Second)
		for ended := ""; ; {
			select {
			case ev, ok := <-live.Events():
				if !ok {
					h.t.Fatal("the hub's events ended")
				}
				if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd {
					ended = ev.Delta.RunID
				}
				// The machine sends the thread as it is after the run last.
				if ended != "" && ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.Scopes.RunID == ended {
					return
				}
			case <-timeout:
				h.t.Fatal("the hub didn't hear of the turn's end")
			}
		}
	}
}

// Three rounds of review with pauses of 15 minutes need the one start that woke the
// machine, and then it stops.
func TestReviewRoundsNeedOneStart(t *testing.T) {
	t.Parallel()
	h := newCountingHub(t, 200)
	_, kirk := h.sender()
	h.sleep()
	h.box.finish <- nil
	awaitTurnEnd := h.watch()
	for i := range 3 {
		text := fmt.Sprintf("Round %d", i)
		h.tell(kirk, text, "")
		waitUntil(t, text, func() bool { return told(t, h.cli, h.thread, text) == 1 })
		awaitTurnEnd()
		if h.idle(15 * time.Minute) {
			t.Fatalf("asleep after round %d", i)
		}
	}
	if n := len(h.box.starting); n != 1 {
		t.Errorf("%d starts", n)
	}
	if h.counts.asked.Load() != 0 {
		t.Error("the provider was asked before a stop was due")
	}
	if !h.idle(21 * time.Minute) {
		t.Error("it is done, but stays up")
	}
}

func TestIdleTimeByTheStartsLeft(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		left   int
		chosen string
		stays  time.Duration
		stops  time.Duration
		asked  int32
	}{
		"few":                    {66, "", 59 * time.Minute, 61 * time.Minute, 1},
		"enough":                 {67, "", 19 * time.Minute, 21 * time.Minute, 1},
		"unknown":                {-1, "", 19 * time.Minute, 21 * time.Minute, 1},
		"few, but it is chosen":  {1, `{"sandboxAutoSleepMinutes":5}`, 4 * time.Minute, 6 * time.Minute, 0},
		"few, and a longer time": {1, `{"sandboxAutoSleepMinutes":90}`, 89 * time.Minute, 91 * time.Minute, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCountingHub(t, c.left)
			if c.chosen != "" {
				if _, err := h.cli.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: json.RawMessage(c.chosen)}); err != nil {
					t.Fatal(err)
				}
			}
			awaitTurnEnd := h.watch()
			h.send(protocol.MessageSendParams{Text: "hello"})
			h.awaitArrived("hello")
			awaitTurnEnd()
			if h.idle(c.stays) {
				t.Errorf("asleep after %v", c.stays)
			}
			if !h.idle(c.stops) {
				t.Errorf("awake after %v", c.stops)
			}
			if got := h.counts.asked.Load(); got != c.asked {
				t.Errorf("the provider was asked %d times, want %d", got, c.asked)
			}
		})
	}
}

// A question that fails doesn't take the place of a good answer.
func TestFailedQuestionKeepsTheStartsKnown(t *testing.T) {
	t.Parallel()
	h := newCountingHub(t, 1)
	ask := func() error {
		return h.cli.Call(t.Context(), protocol.MethodSandboxAccount, protocol.SandboxAccountParams{ProviderID: h.provider}, nil)
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	h.counts.left.Store(-1)
	if ask() == nil {
		t.Fatal("no error")
	}
	if h.idle(30 * time.Minute) {
		t.Error("asleep as if there were enough starts")
	}
}

// A message that wakes nothing doesn't keep a machine up that was started outside Nova.
func TestQuietMessageKeepsNoMachineUp(t *testing.T) {
	t.Parallel()
	h := newCountingHub(t, 200)
	_, kirk := h.sender()
	h.sleep()
	if _, err := kirk.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: h.thread, FromTitle: "Kirk", Summary: "The sky is blue", NoWake: true}); err != nil {
		t.Fatal(err)
	}
	h.box.setState(h.boxID, sandbox.StateRunning)
	if h.idle(0) {
		t.Fatal("the hub didn't see that it runs")
	}
	if !h.idle(25 * time.Minute) {
		t.Error("it stays up")
	}
	if q := h.waiting(); len(q) != 1 || q[0].Error != "" {
		t.Errorf("waiting: %+v", q)
	}
	h.checkAsleep()
}

// The provider's own timer must not stop a machine before the hub would.
func TestTheProvidersTimerLeavesTheHour(t *testing.T) {
	t.Parallel()
	h := newCountingHub(t, 1)
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "hello"})
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello")
	if got := h.box.lastStartTTL.Load(); got != 3600 {
		t.Errorf("it starts with %d seconds", got)
	}
}

func TestSandboxAccountForTheApps(t *testing.T) {
	t.Parallel()
	h := newCountingHub(t, 37)
	var got protocol.SandboxAccount
	if err := h.cli.Call(t.Context(), protocol.MethodSandboxAccount, protocol.SandboxAccountParams{ProviderID: h.provider}, &got); err != nil || got.StartsLeft != 37 || got.StartsPerDay != 200 {
		t.Errorf("starts: %+v %v", got, err)
	}
	silent := newSleepyHub(t, protocol.SandboxProviderBoat)
	got = protocol.SandboxAccount{}
	if err := silent.cli.Call(t.Context(), protocol.MethodSandboxAccount, protocol.SandboxAccountParams{ProviderID: silent.provider}, &got); err != nil || got != (protocol.SandboxAccount{}) {
		t.Errorf("a provider that tells nothing: %+v %v", got, err)
	}
}

// What needs no answer doesn't wake a machine. It arrives in order with what does, or
// once the machine is up.
func TestMessageThatWakesNoMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	quiet := func(text string) *protocol.ThreadNotifyResult {
		t.Helper()
		res, err := kirk.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: h.thread, FromTitle: "Kirk", State: "working", Summary: text, NoWake: true})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	h.sleep()
	if title := quiet("The sky is blue").Item.Title; !strings.HasPrefix(title, "Kept until sleepy is awake for something else.") {
		t.Errorf("the agent is told %q", title)
	}
	h.checkAsleep()
	h.stopHub()
	h.start()
	kirk = newAgentClient(t, h.hub, from)
	h.checkAsleep()
	if q := h.waiting(); len(q) != 1 || q[0].Error != "" {
		t.Fatalf("waiting: %+v", q)
	}
	h.tell(kirk, "Paint it", "queue")
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("The sky is blue", "Paint it")
	h.awaitTurnEnd()

	h.sleep()
	quiet("The grass is green")
	h.checkAsleep()
	h.box.finish <- nil
	if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err != nil {
		t.Fatal(err)
	}
	h.hub.MachineOnline(h.hostID)
	waitUntil(t, "the message", func() bool { return told(t, h.cli, h.thread, "The grass is green") == 1 })
	quiet("Awake, it comes at once")
	waitUntil(t, "the message to one awake", func() bool { return told(t, h.cli, h.thread, "Awake, it comes at once") == 1 })
}

// At the limit, the crew VM that has been idle longest makes room, unless something
// waits for it.
func TestIdleCrewVMMakesRoom(t *testing.T) {
	f := newCrewFixture(t, 4)
	if _, err := f.app.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"crewVmLimit":3}`)}); err != nil {
		t.Fatal(err)
	}
	close(f.adapter.gate)
	agent := f.agent(t, f.captain.ID)
	var crew []protocol.Thread
	for _, title := range []string{"Recent", "Idle", "Expecting"} {
		th := f.spawn(t, crewParams(title))
		eventually(t, 10*time.Second, func() bool {
			now, err := f.app.ThreadGet(t.Context(), th.ID)
			return err == nil && now.ActiveRunID == ""
		}, title+" never finished")
		crew = append(crew, th)
	}
	_, err := agent.CaptainCrewStart(t.Context(), crewParams("Early"))
	wantRefusal(t, "with all just done", err, protocol.ErrCodeRateLimited, "may run 3")

	if err := f.hub.Store().AddWaitingMessage(t.Context(), store.WaitingMessage{HostID: crew[2].HostID, Params: protocol.MessageSendParams{ThreadID: crew[2].ID, CommandID: "mine", Text: "mine"},
		Shown: protocol.QueuedMessage{ID: "mine", ThreadID: crew[2].ID, Text: "mine"}}); err != nil {
		t.Fatal(err)
	}
	for i, idle := range []time.Duration{6 * time.Minute, 8 * time.Minute, 10 * time.Minute} {
		f.hub.SandboxIdleSince(crew[i].HostID, idle)
	}
	f.spawn(t, crewParams("Extra"))
	status := func(th protocol.Thread) protocol.HostStatus {
		h, err := f.hub.Store().GetHost(t.Context(), th.HostID)
		if err != nil {
			t.Fatal(err)
		}
		return h.Status
	}
	eventually(t, 10*time.Second, func() bool { return status(crew[1]) == protocol.HostStatusStopped }, "the idle VM stays up")
	for _, th := range []protocol.Thread{crew[0], crew[2]} {
		if got := status(th); got == protocol.HostStatusStopped {
			t.Errorf("%s was put to sleep", th.Title)
		}
	}
}
