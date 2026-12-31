package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const askPort = "/proc/net/tcp"

// deadBox is a machine that runs, whose novad has ended.
type deadBox struct {
	*tokenHub
	now    time.Time
	takes  time.Duration // How long each setup takes.
	starts int32
}

func newDeadBox(t *testing.T, captain bool) *deadBox {
	d := &deadBox{tokenHub: newTokenHub(t), now: time.Now()}
	if captain {
		if err := d.hub.Store().SaveRemoteCaptain(t.Context(), store.RemoteCaptain{CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: "cap", Title: "Cap", Kind: protocol.ThreadKindCaptain}}, HostID: d.hostID}); err != nil {
			t.Fatal(err)
		}
	}
	d.die()
	waitUntil(t, "the hub to notice", func() bool { return d.hub.Hosts().ConnectedPeerClient(d.hostID) == nil })
	d.starts = d.box.startCalls.Load()
	return d
}

func (d *deadBox) die() {
	d.box.stop()
	d.box.answers.Store(askPort, "nova-port:nobody\n")
}

// passes runs n passes, 30 seconds apart, and returns how often novad was set up.
func (d *deadBox) passes(n int) int {
	d.t.Helper()
	before := d.box.bootstraps()
	for range n {
		d.now = d.now.Add(30 * time.Second)
		setups := d.box.bootstraps()
		d.hub.RestartDeadNovadsForTest(d.t.Context(), func() time.Time { return d.now.Add(time.Duration(d.box.bootstraps()-setups) * d.takes) })
	}
	return d.box.bootstraps() - before
}

func (d *deadBox) row() protocol.Host {
	d.t.Helper()
	h, err := d.cli.HostGet(d.t.Context(), protocol.HostGetParams{ID: d.hostID})
	if err != nil {
		d.t.Fatal(err)
	}
	return *h
}

func TestHubRestartsANovadThatSomebodyWaitsFor(t *testing.T) {
	d := newDeadBox(t, true)
	if n := d.passes(2); n != 0 {
		t.Errorf("set up %d times before the third failed check", n)
	}
	if n := d.passes(1); n != 1 {
		t.Fatalf("set up %d times at the third", n)
	}
	if h := d.row(); h.Status != protocol.HostStatusOnline || h.Sandbox.NeedsBootstrap || h.LastError != "" {
		t.Errorf("after the restart: %s, %+v, %s", h.Status, h.Sandbox, h.LastError)
	}
	if d.passes(5) != 0 {
		t.Error("a novad that answers was set up again")
	}
	if got := d.box.startCalls.Load(); got != d.starts {
		t.Errorf("the machine was woken %d times", got-d.starts)
	}
}

func TestHubLeavesADeadNovadToItsNextUse(t *testing.T) {
	d := newDeadBox(t, false)
	if d.passes(10) != 0 {
		t.Error("nobody waits for it, but it was set up")
	}
	if meta := d.sandboxMeta(); !meta.NeedsBootstrap {
		t.Errorf("its next use won't set it up: %+v", meta)
	}
	if _, err := d.cli.HostConnect(t.Context(), d.hostID); err != nil || d.box.bootstraps() != 2 {
		t.Errorf("its next use: %v, set up %d times", err, d.box.bootstraps())
	}
}

func TestRestartsThatFailComeWithPauses(t *testing.T) {
	d := newDeadBox(t, true)
	d.box.onLaunch(func(func()) {})
	d.box.answers.Store(".result", "failed: made up")
	var at []int
	for pass := range 200 { // 100 minutes
		if d.passes(1) > 0 {
			at = append(at, pass/2)
		}
	}
	want := []int{1, 2, 7, 22, 52, 82} // minutes
	if len(at) != len(want) {
		t.Fatalf("set up at minutes %v, want about %v", at, want)
	}
	for i := range want {
		if diff := at[i] - want[i]; diff < -1 || diff > 1 {
			t.Errorf("set up at minutes %v, want about %v", at, want)
		}
	}
	if h := d.row(); !strings.Contains(h.LastError, "could not be started again") {
		t.Errorf("the machine's row says %q", h.LastError)
	}
	if got := d.box.startCalls.Load(); got != d.starts {
		t.Errorf("the machine was woken %d times", got-d.starts)
	}

	// One that works, and ends again soon, has to wait too.
	d.box.answers.Delete(".result")
	d.box.onLaunch(nil)
	if n := d.passes(70); n != 1 {
		t.Fatalf("set up %d times once it works", n)
	}
	d.die()
	if n := d.passes(3); n != 1 {
		t.Errorf("it answered for a while, so the pauses start over, but it was set up %d times", n)
	}
	d.passes(2)
	d.die()
	if n := d.passes(1); n != 0 {
		t.Error("it ends again and again, but the hub made no pause")
	}
}

func TestHubReplacesNothingThatHasThePort(t *testing.T) {
	for answer, row := range map[string]string{
		"nova-port:novad\n":         "",
		"nova-port:unclear\n":       "",
		"sh: something else":        "",
		"nova-port:other python3\n": "Another program on this sandbox (python3) uses the port",
	} {
		d := newDeadBox(t, true)
		d.box.answers.Store(askPort, answer)
		if d.passes(6) != 0 {
			t.Errorf("%q: it was set up", answer)
		}
		if h := d.row(); h.Sandbox.NeedsBootstrap || !strings.Contains(h.LastError, row) {
			t.Errorf("%q: %+v, the row says %q", answer, h.Sandbox, h.LastError)
		}
	}
}

// Boat puts a machine to sleep by itself, or the user does: between two passes,
// or while the hub looks.
func TestHubWakesNoMachineToRestartNovad(t *testing.T) {
	d := newDeadBox(t, true)
	d.passes(2)
	d.box.mu.Lock()
	d.box.mockSandboxAdapter.mu.Lock()
	sb := d.box.sandboxes[d.id]
	sb.State = sandbox.StateStopped
	d.box.sandboxes[d.id] = sb
	d.box.mockSandboxAdapter.mu.Unlock()
	d.box.mu.Unlock()
	execs := d.box.execCalls.Load()
	if d.passes(5) != 0 || d.box.startCalls.Load() != d.starts || d.box.execCalls.Load() != execs {
		t.Error("the hub used a machine that sleeps")
	}

	d = newDeadBox(t, true)
	d.sleep()
	if d.passes(5) != 0 || d.box.startCalls.Load() != d.starts {
		t.Error("the hub started a machine that the user stopped")
	}
}

func TestMessageStartsADeadNovad(t *testing.T) {
	h := newTokenHub(t)
	th, err := h.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: h.hostID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model"})
	if err != nil {
		t.Fatal(err)
	}
	h.disconnect()
	h.box.stop()
	h.box.answers.Store(askPort, "nova-port:nobody\n")
	before := h.box.bootstraps()
	if _, err := h.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "are you there"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the message", func() bool {
		list, err := h.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			return false
		}
		n := 0
		for _, m := range list.Messages {
			if m.Role == "user" && strings.Contains(m.Text, "are you there") {
				n++
			}
		}
		if n > 1 {
			t.Fatalf("sent %d times", n)
		}
		waiting, err := h.hub.Store().WaitingMessages(t.Context(), th.ID)
		return n == 1 && err == nil && len(waiting) == 0
	})
	if got := h.box.bootstraps() - before; got != 1 {
		t.Errorf("novad was set up %d times", got)
	}
}

// The user stops the machine while the hub gets it ready for a message. That
// attempt must not wake it again, whatever it does next.
func TestMessageWakesNoMachineThatWasStoppedMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		step string
		dead bool
	}{{"repaired", true}, {"prepared", true}, {"connected", true}, {"prepared", false}, {"connected", false}} {
		t.Run(fmt.Sprintf("%s, dead %v", tc.step, tc.dead), func(t *testing.T) {
			h := newTokenHub(t)
			th, err := h.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: h.hostID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model"})
			if err != nil {
				t.Fatal(err)
			}
			h.hub.SetWaitingPauses(time.Hour)
			if tc.dead {
				h.disconnect()
				h.box.stop()
				h.box.answers.Store(askPort, "nova-port:nobody\n")
			}
			starts := h.box.startCalls.Load()
			var once sync.Once
			h.hub.AtStepForTest(func(step string) {
				if step == tc.step {
					once.Do(h.sleep)
				}
			})
			ended := h.hub.DeliverOnceForTest(t.Context(), h.hostID, protocol.MessageSendParams{ThreadID: th.ID, Text: "are you there", CommandID: "cmd_stop"})
			if got := h.box.startCalls.Load() - starts; got != 0 || h.sandboxMeta().SandboxState != sandbox.StateStopped {
				t.Errorf("the machine was woken %d times, and is %s", got, h.sandboxMeta().SandboxState)
			}
			if !errors.Is(ended, hosts.ErrAsleep) {
				t.Errorf("the attempt ended with %v", ended)
			}
		})
	}
}

// It isn't clear what runs on a machine that is marked for a setup. Nothing else may
// set it up then.
func TestUnclearMachineIsNotSetUp(t *testing.T) {
	d := newDeadBox(t, false)
	d.passes(3)
	before := d.box.bootstraps()
	for _, answer := range []string{"nova-port:unclear\n", "sh: something else", "nova-port:other python3\n"} {
		d.box.answers.Store(askPort, answer)
		if err := d.hub.PrepareMessageHostForTest(t.Context(), d.hostID); err == nil || d.box.bootstraps() != before || d.box.startCalls.Load() != d.starts {
			t.Errorf("%q: %v, set up %d times, woken %d times", answer, err, d.box.bootstraps()-before, d.box.startCalls.Load()-d.starts)
		}
	}
}

// A setup failed and left an older novad. That one works, and is slow just now: one
// check that fails must not end its run.
func TestSlowOldNovadThatWorksStays(t *testing.T) {
	const inside = "curl -q -fsS -m"
	h := newTokenHub(t)
	h.disconnect()
	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	h.box.answers.Store(askPort, "nova-port:novad\n")
	before, starts := h.box.bootstraps(), h.box.startCalls.Load()
	stays := func(what, want string) {
		t.Helper()
		err := h.hub.PrepareMessageHostForTest(t.Context(), h.hostID)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
		if h.box.bootstraps() != before || h.box.startCalls.Load() != starts {
			t.Errorf("%s: set up %d times, woken %d times", what, h.box.bootstraps()-before, h.box.startCalls.Load()-starts)
		}
	}
	h.box.works.Store(true)
	h.box.fail.Store("") // /healthz, which has no login
	h.box.answers.Store(inside, "timed out")
	stays("no answer", "doesn't answer")
	h.box.answers.Store(inside, fmt.Sprintf(`{"ready":false,"pid":7,"hostId":%q}`, h.box.novad.HostID()))
	stays("it is starting", "doesn't answer")
	if meta := h.sandboxMeta(); !meta.NeedsBootstrap || !meta.SetupFailed {
		t.Errorf("the mark is gone: %+v", meta)
	}
	h.box.answers.Store(inside, fmt.Sprintf(`{"ready":true,"pid":7,"activeRuns":1,"hostId":%q}`, h.box.novad.HostID()))
	stays("it only answers in the sandbox", "502")
	h.box.fail.Store("nobody")
	stays("it answers and works", "")

	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	h.box.works.Store(false)
	if err := h.hub.PrepareMessageHostForTest(t.Context(), h.hostID); err != nil || h.box.bootstraps() != before+1 {
		t.Errorf("once it is idle: %v, set up %d times", err, h.box.bootstraps()-before)
	}
}

// The user connects to a machine that already runs, or starts it. That ends no novad
// that may be working, but the user can still stop the machine.
func TestConnectAndStartLeaveASlowNovadAlone(t *testing.T) {
	const slow = "Nova runs on this machine but doesn't answer. Try again later, or stop the machine and start it again."
	const other = "Another program on this sandbox (python3) uses the port that Nova needs. Stop that program."
	for _, use := range []string{"connect", "start"} {
		for _, tc := range []struct {
			name, port, want string
			died             bool
		}{
			{"slow", "nova-port:novad\n", slow, false},
			{"unclear", "nova-port:unclear\n", "can't be seen", false},
			{"another program", "nova-port:other python3\n", other, true},
			{"dead", "nova-port:nobody\n", "", true},
		} {
			t.Run(use+" "+tc.name, func(t *testing.T) {
				h := newTokenHub(t)
				do := h.start
				if use == "connect" {
					h.resumeOutside() // A connect only looks at a machine with a mark.
					do = func() error {
						_, err := h.cli.HostConnect(t.Context(), h.hostID)
						return err
					}
				}
				if h.disconnect(); tc.died {
					h.box.stop()
				}
				h.box.works.Store(true)
				h.box.fail.Store("") // /healthz, which has no login
				h.box.answers.Store(askPort, tc.port)
				h.box.answers.Store("curl -q -fsS -m", "timed out")
				h.box.onLaunch(func(run func()) {
					h.box.works.Store(false)
					h.box.fail.Store("nobody")
					run()
				})
				before, launches := h.box.bootstraps(), len(h.box.launches())
				if err := do(); tc.want == "" {
					if err != nil || h.box.bootstraps() != before+1 {
						t.Errorf("%v, set up %d times", err, h.box.bootstraps()-before)
					}
					return
				} else if err == nil || !strings.Contains(err.Error(), tc.want) || h.box.bootstraps() != before || len(h.box.launches()) != launches {
					t.Errorf("%v, set up %d times", err, h.box.bootstraps()-before)
				}
				if use == "connect" {
					if row := (&deadBox{tokenHub: h}).row(); !row.Sandbox.NeedsBootstrap || tc.name != "unclear" && row.LastError != tc.want {
						t.Errorf("the row says %q, %+v", row.LastError, row.Sandbox)
					}
				}
				if tc.want != slow {
					return
				}
				h.sleep()
				h.box.stop() // It ended there, see TestStopAndStartRestartsAHungNovad for one that didn't.
				h.box.answers.Delete(askPort)
				if err := do(); err != nil || h.box.bootstraps() != before+1 {
					t.Errorf("after a stop: %v, set up %d times", err, h.box.bootstraps()-before)
				}
			})
		}
	}
}

// A novad hangs, and Boat keeps it across a stop and a start. The user's stop was to
// end what runs there, so the user's next start does. Nothing else ends it.
func TestStopAndStartRestartsAHungNovad(t *testing.T) {
	type step func(h *tokenHub) error
	stop := func(h *tokenHub) error { h.sleep(); return nil }
	start := func(h *tokenHub) error { return h.start() }
	connect := func(h *tokenHub) error { _, err := h.cli.HostConnect(t.Context(), h.hostID); return err }
	message := func(h *tokenHub) error { return h.hub.PrepareMessageHostForTest(t.Context(), h.hostID) }
	stopsByItself := func(h *tokenHub) error {
		_, err := h.box.Stop(t.Context(), nil, h.id)
		h.hub.ReapIdleSandboxesOnceForTest(t.Context(), time.Now())
		return err
	}
	agent := func(method string) step {
		return func(h *tokenHub) error {
			cli := newConnectedClient(t, h.hub, h.hub.Tokens().Agent, protocol.ScopeAgent)
			return cli.Call(t.Context(), method, protocol.SandboxActionParams{SandboxID: h.id}, nil)
		}
	}
	hang := func(h *tokenHub) error { h.disconnect(); h.box.hangs.Store(true); return nil }
	silent := func(h *tokenHub) error { h.box.silent.Store(true); return hang(h) }
	for name, tc := range map[string]struct {
		steps []step
		ended bool // by the last step, and by none before
	}{
		"the user stops and starts it":        {[]step{hang, stop, start}, true},
		"it hangs only after the stop":        {[]step{stop, hang, start}, true},
		"it hangs before it listens":          {[]step{silent, stop, start}, true},
		"a message wakes it meanwhile":        {[]step{hang, stop, message, start}, true},
		"a connect wakes it meanwhile":        {[]step{hang, stop, connect, connect, start}, true},
		"only a start":                        {[]step{hang, start}, false},
		"a stop, and only a message":          {[]step{hang, stop, message}, false},
		"a stop, and only a connect":          {[]step{hang, stop, connect}, false},
		"Boat stops it":                       {[]step{hang, stopsByItself, start}, false},
		"it was used again after the stop":    {[]step{stop, start, hang, start}, false},
		"a connect used it after the stop":    {[]step{stop, connect, hang, start}, false},
		"it was used, and Boat stops it":      {[]step{stop, start, hang, stopsByItself, start}, false},
		"an agent stops it":                   {[]step{hang, agent(protocol.MethodSandboxStop), start}, false},
		"an agent starts it":                  {[]step{hang, stop, agent(protocol.MethodSandboxStart)}, false},
		"the user stops it after Boat did so": {[]step{hang, stopsByItself, start, stop, start}, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTokenHub(t)
			var err error
			for i, do := range tc.steps {
				if h.box.boots.Load() != 0 {
					t.Fatalf("it was ended before step %d", i)
				}
				err = do(h)
			}
			if h.box.hangs.Load() == tc.ended || (h.box.boots.Load() == 1) != tc.ended || (err == nil) != tc.ended {
				t.Errorf("it still hangs: %v, the last step says %v", h.box.hangs.Load(), err)
			}
			if err != nil && !strings.Contains(err.Error(), "doesn't answer") {
				t.Errorf("the last step says %v", err)
			}
			if tc.ended && (h.sandboxMeta().StoppedByUser || h.sandboxMeta().NeedsBootstrap || h.reconnect() != nil) {
				t.Errorf("after the start: %+v", h.sandboxMeta())
			}
		})
	}
}

// The user's stop and start of a novad that answers in time keep its processes.
func TestStopAndStartKeepANovadThatAnswers(t *testing.T) {
	for name, hangs := range map[string]bool{"always": false, "after a while": true, "and can't be asked": false} {
		t.Run(name, func(t *testing.T) {
			h := newTokenHub(t)
			h.sleep()
			if err := h.start(); err != nil { // It renews the login, which launches novad.
				t.Fatal(err)
			}
			h.sleep()
			h.box.hangs.Store(hangs)
			h.box.recovers.Store(3)
			if name == "and can't be asked" {
				h.box.answers.Store("curl -q -fsS -m", "a proxy's page")
			}
			launches := len(h.box.launches())
			if err := h.start(); err != nil || h.box.boots.Load() != 0 || len(h.box.launches()) != launches {
				t.Errorf("%v, %d fresh machines, %d launches", err, h.box.boots.Load(), len(h.box.launches())-launches)
			}
		})
	}
}

// The user's stop finds one by an agent on its way, and ends with it. It counts too.
func TestTheUsersStopJoinsAnother(t *testing.T) {
	h := newTokenHub(t)
	h.disconnect()
	h.box.hangs.Store(true)
	stopping, finish := make(chan struct{}), make(chan struct{})
	hold := sync.OnceFunc(func() { close(stopping); <-finish })
	h.box.beforeStop.Store(&hold)
	agent := newConnectedClient(t, h.hub, h.hub.Tokens().Agent, protocol.ScopeAgent)
	done := make(chan error, 2)
	stop := func(cli *client.Client) {
		_, err := cli.SandboxStop(t.Context(), protocol.SandboxActionParams{SandboxID: h.id})
		done <- err
	}
	go stop(agent)
	<-stopping
	go stop(h.cli)
	time.Sleep(200 * time.Millisecond) // It has to find the other one.
	close(finish)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	h.box.beforeStop.Store(nil)
	if stops := h.box.stopCalls.Load(); stops != 1 || !h.sandboxMeta().StoppedByUser {
		t.Errorf("%d stops, %+v", stops, h.sandboxMeta())
	}
	if err := h.start(); err != nil || h.box.boots.Load() != 1 {
		t.Errorf("%v, %d fresh machines", err, h.box.boots.Load())
	}
}

// The start ends early, with a fresh machine whose novad nobody has set up.
func TestStartEndsAfterTheFreshMachine(t *testing.T) {
	h := newTokenHub(t)
	h.disconnect()
	h.box.hangs.Store(true)
	h.sleep()
	h.box.failFresh.Store(true)
	if err := h.start(); err == nil || !h.sandboxMeta().NeedsBootstrap || !h.sandboxMeta().StoppedByUser {
		t.Errorf("%v, %+v", err, h.sandboxMeta())
	}
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil || h.sandboxMeta().NeedsBootstrap || h.box.boots.Load() != 1 {
		t.Errorf("the next use: %v, %+v", err, h.sandboxMeta())
	}
}

// The provider brings back the old machine all the same. Another stop and start is no help
// then, so the hub says what is, and tries again at the next start.
func TestStartSaysThatTheMachineIsTheOldOne(t *testing.T) {
	h := newTokenHub(t)
	h.disconnect()
	h.box.hangs.Store(true)
	h.box.keepsMachine.Store(true)
	h.sleep()
	for range 2 {
		if err := h.start(); err == nil || !strings.Contains(err.Error(), "sudo reboot") || !h.sandboxMeta().StoppedByUser {
			t.Errorf("%v, %+v", err, h.sandboxMeta())
		}
	}
	h.box.keepsMachine.Store(false)
	if err := h.start(); err != nil || h.box.boots.Load() != 1 {
		t.Errorf("%v, %d fresh machines", err, h.box.boots.Load())
	}
}

// Another program that has novad's port, and says that it is ready, must not get the
// hub's login. After a restart the hub doesn't know yet who the sandbox is, and
// before, the program can say the same as novad, which tells everybody who it is.
func TestNoLoginForAnotherProgramOnNovadsPort(t *testing.T) {
	for _, restarted := range []bool{true, false} {
		t.Run(fmt.Sprintf("the hub restarted: %v", restarted), func(t *testing.T) { noLoginForAnotherProgram(t, restarted) })
	}
}

func noLoginForAnotherProgram(t *testing.T, restarted bool) {
	h := newTokenHub(t)
	if err := h.reconnect(); err != nil {
		t.Fatal(err)
	}
	id := h.box.novad.HostID()
	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	h.disconnect() // After the mark, so that the hub itself doesn't connect again.
	h.box.stop()
	var logins atomic.Int32
	other := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			logins.Add(1)
		}
		_, _ = fmt.Fprintf(w, `{"ready":true,"ticket":"x","activeRuns":1,"hostId":%q}`, id)
	})
	h.box.other.Store(&other)
	h.box.answers.Store(askPort, "nova-port:other python3\n")
	before := h.box.bootstraps()
	if restarted {
		if err := h.hub.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Dir(h.path)
		secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
		h.hub = startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, h.box), NovadBinaryPath: stubNovadBinary(t)})
		h.cli = newConnectedClient(t, h.hub, h.hub.Tokens().Full, protocol.ScopeFull)
	}
	for use, do := range map[string]func() error{
		"message": func() error { return h.hub.PrepareMessageHostForTest(t.Context(), h.hostID) },
		"connect": func() error { _, err := h.cli.HostConnect(t.Context(), h.hostID); return err },
		"start":   h.start,
	} {
		if err := do(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "another program") {
			t.Errorf("%s: %v", use, err)
		}
		if n := logins.Swap(0); n != 0 || h.box.bootstraps() != before || !h.sandboxMeta().NeedsBootstrap {
			t.Errorf("%s: %d logins, set up %d times, %+v", use, n, h.box.bootstraps()-before, h.sandboxMeta())
		}
	}
}

// Boat gave a machine an older disk, or somebody put another novad there. The hub
// keeps to the one that it knows until the user stops and starts the machine.
func TestAnotherNovadIsNotReplaced(t *testing.T) {
	const want = "Another Nova runs on this machine"
	h := newTokenHub(t)
	h.box.old.Store(true) // Otherwise it can prove that it knows the login.
	if err := h.reconnect(); err != nil { // The hub knows it now.
		t.Fatal(err)
	}
	h.disconnect()
	h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
	if err := os.WriteFile(filepath.Join(h.box.dir, "host-id"), []byte("11111111-2222-4333-8444-555555555555\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.box.restart()
	h.box.answers.Store("curl -q -fsS -m", `{"ready":true,"pid":7,"hostId":"11111111-2222-4333-8444-555555555555"}`)
	before := h.box.bootstraps()
	for use, do := range map[string]func() error{
		"message": func() error { return h.hub.PrepareMessageHostForTest(t.Context(), h.hostID) },
		"connect": func() error { _, err := h.cli.HostConnect(t.Context(), h.hostID); return err },
		"start":   h.start,
	} {
		if err := do(); err == nil || !strings.Contains(err.Error(), want) || h.box.bootstraps() != before || !h.sandboxMeta().NeedsBootstrap {
			t.Errorf("%s: %v, set up %d times, %+v", use, err, h.box.bootstraps()-before, h.sandboxMeta())
		}
	}
	h.sleep()
	if err := h.start(); err != nil || h.box.bootstraps() != before+1 {
		t.Errorf("after a stop: %v, set up %d times", err, h.box.bootstraps()-before)
	}
	if row := (&deadBox{tokenHub: h}).row(); row.Status != protocol.HostStatusOnline || row.Sandbox.NeedsBootstrap {
		t.Errorf("after a stop: %s, %+v", row.Status, row.Sandbox)
	}
}

// Until the hub has saved a setup, its last connection can dial the old address. If
// somebody else is there by then, that one must get no login.
func TestTheHubKnowsWhoItsSandboxIsDuringASetup(t *testing.T) {
	const newID = "11111111-2222-4333-8444-555555555555"
	for _, fails := range []string{"", "its login", "its address"} {
		saves := fails == ""
		t.Run(fmt.Sprintf("the setup is saved: %v %s", saves, fails), func(t *testing.T) {
			h := newTokenHub(t)
			if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
				t.Fatal(err)
			}
			oldID, err := os.ReadFile(filepath.Join(h.box.dir, "host-id"))
			if err != nil {
				t.Fatal(err)
			}
			knows := func(id string) bool {
				return h.hub.Hosts().CheckIdentity(protocol.Host{ID: h.hostID, Kind: protocol.HostKindSandbox}, id) == nil
			}
			change := func(sql string) error {
				_, err := h.hub.Store().WriteTx(context.Background(), []sqlite.Statement{{SQL: sql}})
				return err
			}
			h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
			fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				target, _ := url.Parse(h.box.novad.URL())
				httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
			}))
			t.Cleanup(fresh.Close)
			var asked, logins atomic.Int32
			other := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					asked.Add(1)
				} else if r.URL.Path != lifecycle.LoginProofPath || r.Header.Get("Authorization") != "" {
					logins.Add(1)
				}
				_, _ = w.Write([]byte(`{"ready":true,"ticket":"x"}`))
			})
			h.box.onLaunch(func(run func()) {
				h.box.address.Store(&fresh.URL)
				h.box.other.Store(&other)
				if err := os.WriteFile(filepath.Join(h.box.dir, "host-id"), []byte(newID), 0o600); err != nil {
					t.Error(err)
				}
				run()
			})
			aside := h.path + ".aside"
			window := func() {
				before := asked.Load()
				waitUntil(t, "a redial to the old address", func() bool { return asked.Load() >= before+2 })
				var err error
				switch fails {
				case "its login":
					err = errors.Join(os.Rename(h.path, aside), os.Mkdir(h.path, 0o700))
				case "its address":
					err = change(`CREATE TRIGGER full BEFORE UPDATE ON hosts BEGIN SELECT RAISE(ABORT, 'made up'); END`)
				}
				if err != nil {
					t.Error(err)
				}
			}
			h.box.afterSetup.Store(&window)
			if err := h.start(); (err == nil) != saves {
				t.Errorf("the start: %v", err)
			}
			if !saves {
				if fails == "its login" {
					err = errors.Join(os.Remove(h.path), os.Rename(aside, h.path))
				} else {
					err = change(`DROP TRIGGER full`)
				}
				if err != nil {
					t.Fatal(err)
				}
				if knows(newID) || !knows(strings.TrimSpace(string(oldID))) {
					t.Error("the hub took the new one for a setup that wasn't saved")
				}
				before := asked.Load()
				waitUntil(t, "another redial", func() bool { return asked.Load() >= before+2 })
			}
			if n := logins.Load(); n != 0 {
				t.Errorf("%d logins at the old address", n)
			}
			if saves {
				if h.hub.Hosts().ConnectedPeerClient(h.hostID) == nil {
					t.Error("not connected to the new one")
				}
				if health, err := h.hub.Hosts().ProbeHostHealth(t.Context(), h.hostID); err != nil || health.HostID != newID {
					t.Errorf("the new one: %+v, %v", health, err)
				}
			}
		})
	}
}

// The hub's connection still looks open, but novad only answers at a new address.
// What counts is whether it takes the hub's login there.
func TestStartChecksTheLoginAtTheNewAddress(t *testing.T) {
	for _, refuses := range []bool{false, true} {
		h := newTokenHub(t)
		if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(h.box.proxy.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		inside, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		behind := h.box.proxy.Config.Handler
		fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if refuses && (r.Header.Get("Authorization") != "" || r.URL.Path == lifecycle.LoginProofPath) {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if r.URL.Path == "/healthz" {
				_, _ = w.Write(inside)
				return
			}
			behind.ServeHTTP(w, r)
		}))
		t.Cleanup(fresh.Close)
		h.hub.NoteSetupFailedForTest(t.Context(), h.hostID)
		h.box.address.Store(&fresh.URL)
		h.box.fail.Store("") // /healthz at the old one
		h.box.answers.Store("curl -q -fsS -m", strings.Replace(string(inside), `"activeRuns":0`, `"activeRuns":1`, 1))
		before := h.box.bootstraps()
		if err := h.start(); (err != nil) != refuses || h.box.bootstraps() != before {
			t.Errorf("refuses %v: %v, set up %d times", refuses, err, h.box.bootstraps()-before)
		}
		if meta := h.sandboxMeta(); meta.NeedsBootstrap != refuses || !meta.SetupFailed {
			t.Errorf("refuses %v: after that: %+v", refuses, meta)
		}
	}
}

// A request that nobody repeats, such as a retry, is one attempt too.
func TestRequestWakesNoMachineThatWasStoppedMeanwhile(t *testing.T) {
	h := newTokenHub(t)
	th, err := h.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: h.hostID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model"})
	if err != nil {
		t.Fatal(err)
	}
	h.disconnect()
	d := &deadBox{tokenHub: h, starts: h.box.startCalls.Load()}
	d.die()
	d.hub.AtStepForTest(func(step string) {
		if step == "repaired" {
			d.sleep()
		}
	})
	err = d.cli.Call(t.Context(), protocol.MethodMessageRetry, protocol.MessageRetryParams{ThreadID: th.ID, MessageID: "msg"}, nil)
	if err == nil || !strings.Contains(err.Error(), "The machine stopped before this could be sent. Try again.") {
		t.Errorf("error %v", err)
	}
	if got := d.box.startCalls.Load() - d.starts; got != 0 || d.sandboxMeta().SandboxState != sandbox.StateStopped {
		t.Errorf("the machine was woken %d times, and is %s", got, d.sandboxMeta().SandboxState)
	}
}

// A novad that a mark calls dead, but that runs, needs no setup.
func TestMarkedNovadThatAnswersIsUsed(t *testing.T) {
	d := newDeadBox(t, false)
	d.passes(3)
	d.box.restart()
	d.box.answers.Store(askPort, "nova-port:novad\n")
	before := d.box.bootstraps()
	if err := d.hub.PrepareMessageHostForTest(t.Context(), d.hostID); err != nil || d.box.bootstraps() != before || d.box.startCalls.Load() != d.starts {
		t.Errorf("%v, set up %d times, woken %d times", err, d.box.bootstraps()-before, d.box.startCalls.Load()-d.starts)
	}
	if h := d.row(); h.Status != protocol.HostStatusOnline || h.Sandbox.NeedsBootstrap {
		t.Errorf("after that: %s, %+v", h.Status, h.Sandbox)
	}
}

// Messages wait for several machines when the hub starts, and the watcher may be
// at work too.
func TestHubStartsDeadNovadsOneAtATime(t *testing.T) {
	for _, marked := range []bool{false, true} {
		d := newDeadBox(t, false)
		if marked {
			d.passes(3)
			if !d.sandboxMeta().NeedsBootstrap {
				t.Fatal("not marked")
			}
		}
		before := d.box.bootstraps()
		release := d.hub.HoldRepairForTest()
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		err := d.hub.PrepareMessageHostForTest(ctx, d.hostID)
		cancel()
		release()
		if !errors.Is(err, context.DeadlineExceeded) || d.box.bootstraps() != before {
			t.Errorf("marked %v: while another one starts: %v, set up %d times", marked, err, d.box.bootstraps()-before)
		}
		if err := d.hub.PrepareMessageHostForTest(t.Context(), d.hostID); err != nil || d.box.bootstraps() != before+1 {
			t.Errorf("marked %v: after that: %v, set up %d times", marked, err, d.box.bootstraps()-before)
		}
		if got := d.box.startCalls.Load(); got != d.starts {
			t.Errorf("marked %v: the machine was woken %d times", marked, got-d.starts)
		}
	}
}

func TestHubStartsNoNovadWhereADeleteIsAtWork(t *testing.T) {
	d := newDeadBox(t, true)
	before := d.box.bootstraps()
	unlock, ok := d.hub.TryLockDeleteForTest(d.id)
	if !ok {
		t.Fatal("something deletes it")
	}
	if d.passes(4) != 0 {
		t.Error("novad was set up on a machine that is being deleted")
	}
	// Marked too, a message must not set it up either.
	d.hub.NoteSetupFailedForTest(t.Context(), d.hostID)
	if err := d.hub.PrepareMessageHostForTest(t.Context(), d.hostID); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Errorf("a message to a machine that is being deleted: %v", err)
	}
	if got := d.box.bootstraps(); got != before || d.box.startCalls.Load() != d.starts {
		t.Errorf("a message set it up %d times and woke it %d times", got-before, d.box.startCalls.Load()-d.starts)
	}
	unlock()
	d.box.onLaunch(func(run func()) {
		if unlock, ok := d.hub.TryLockDeleteForTest(d.id); ok {
			unlock()
			t.Error("a delete doesn't wait for the setup")
		}
		run()
	})
	if n := d.passes(1); n != 1 {
		t.Errorf("set up %d times once it isn't deleted", n)
	}
}

func TestPauseBeginsAfterTheRestart(t *testing.T) {
	d := newDeadBox(t, true)
	d.takes = 75 * time.Second
	d.box.onLaunch(func(func()) {})
	d.box.answers.Store(".result", "failed: made up")
	if n := d.passes(3); n != 1 {
		t.Fatalf("set up %d times", n)
	}
	if n := d.passes(4); n != 0 { // 2 minutes, of which the restart took 75 seconds
		t.Errorf("set up %d times during the pause", n)
	}
	if n := d.passes(1); n != 1 {
		t.Errorf("set up %d times after the pause", n)
	}
}

type claudeAdapter struct {
	*provider.MockAdapter
	login bool
}

func (claudeAdapter) DriverID() string { return "claude" }

func (a claudeAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: "claude", Authenticated: a.login}, nil
}

// The first run in a sandbox can begin before the hub is there with its accounts.
func TestFirstRunWaitsForTheHubsAccounts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	claude := claudeAdapter{MockAdapter: provider.NewMockAdapter()}
	box := startPoolServer(t, ctx, server.Config{SandboxGitHub: captaintest.InSandbox(t)})

	restore := server.SetHubAccountsWaitForTest(50 * time.Millisecond)
	if err := box.WaitForAccountsForTest(ctx, claude); err == nil || !strings.Contains(err.Error(), "hub hasn't connected") {
		t.Errorf("no hub: %v", err)
	}
	if err := box.WaitForAccountsForTest(ctx, claudeAdapter{MockAdapter: claude.MockAdapter, login: true}); err != nil {
		t.Errorf("no hub, but a login of its own: %v", err)
	}
	restore()
	if err := box.WaitForAccountsForTest(ctx, provider.NewMockAdapter()); err != nil {
		t.Errorf("a provider without accounts: %v", err)
	}
	if err := startPoolServer(t, ctx, server.Config{}).WaitForAccountsForTest(ctx, claude); err != nil {
		t.Errorf("not a sandbox: %v", err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if err := box.WaitForAccountsForTest(stopped, claude); !errors.Is(err, context.Canceled) {
		t.Errorf("a run that was stopped: %v", err)
	}

	started := make(chan error, 1)
	go func() { started <- box.WaitForAccountsForTest(ctx, claude) }()
	hubDir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	hub := startPoolServer(t, ctx, server.Config{
		DataDir: hubDir, Sandboxes: sandbox.NewRegistry(secrets, newMockSandboxAdapter(t, protocol.SandboxProviderBoat, box)),
		NovadBinaryPath: stubNovadBinary(t), AccountPool: accountpool.ServiceOptions{},
		// A real gh would go on after the hub, and write to its HOME while that is deleted.
		Pulls: git.NewPullsClient(nil, git.WithGHBinary(filepath.Join(hubDir, "no-gh"))),
	})
	seedMockBoatOAuth(t, secrets, "boat_first_run")
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	select {
	case err := <-started:
		t.Fatalf("it didn't wait: %v", err)
	default:
	}
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err != nil {
			t.Errorf("once the hub is there: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("it still waits")
	}
	// Later, the pool itself keeps requests until the hub is back.
	if _, err := cli.HostDisconnect(ctx, created.Host.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the hub to go", func() bool { return !box.AccountPool().RelayAttached() })
	if err := box.WaitForAccountsForTest(ctx, claude); err != nil {
		t.Errorf("after the hub was there: %v", err)
	}
	// Also for a run that looked just before the hub came.
	if err := box.AccountPool().WaitRelaySeen(ctx); err != nil {
		t.Errorf("a hub that came and went: %v", err)
	}
}
