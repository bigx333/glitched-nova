package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// queueEnv is a thread on a provider whose turns run until they are stopped,
// or for a moment each if they end by themselves.
type queueEnv struct {
	*testing.T
	eng     *Engine
	st      *store.Store
	adapter *startAdapter
	thread  string
	// workspace is the thread's folder, if it has one.
	workspace string
}

// startAdapter calls starting, if set, as a session starts.
type startAdapter struct {
	*provider.MockAdapter
	starting func(provider.SessionRequest)
	// quits, if set, is the error that the start of a session fails with.
	quits func(provider.SessionRequest) error
	// refuses, if set, says whether the session doesn't take its turn.
	refuses func(provider.SessionRequest) bool
	// sending, if set, is called as such a session is given its turn.
	sending func()
}

type brokenSession struct {
	provider.Session
	sending func()
}

func (s brokenSession) SendTurn(context.Context, provider.TurnInput) error {
	if s.sending != nil {
		s.sending()
	}
	return errors.New("the connection is gone")
}

func (a *startAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	if a.starting != nil {
		a.starting(req)
	}
	if a.quits != nil {
		if err := a.quits(req); err != nil {
			return nil, err
		}
	}
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err == nil && a.refuses != nil && a.refuses(req) {
		return brokenSession{s, a.sending}, nil
	}
	return s, err
}

func newQueueEnv(t *testing.T, st *store.Store, script provider.MockTurnScript) *queueEnv {
	t.Helper()
	e := &queueEnv{T: t, st: st, adapter: &startAdapter{MockAdapter: provider.NewMockAdapter(slices.Repeat([]provider.MockTurnScript{script}, 8)...)}}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(e.adapter), EffectPollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.eng = eng
	eng.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return e
}

// start has the thread work on a first message, on model-0 with full access.
func (e *queueEnv) start() {
	e.Helper()
	th, err := e.st.CreateThread(e.Context(), protocol.ThreadCreateParams{
		Title: "Queue", ProviderID: provider.MockDriverID, ModelID: "model-0", Effort: protocol.EffortLow, PermissionMode: protocol.PermissionFullAccess, WorktreePath: e.workspace,
	})
	if err != nil {
		e.Fatal(err)
	}
	e.thread = th.ID
	e.send(protocol.MessageSendParams{Text: "first"})
	e.waitFor("first model-0 low  full_access")
}

func (e *queueEnv) send(p protocol.MessageSendParams) *protocol.QueuedMessage {
	e.Helper()
	p.ThreadID = e.thread
	res, err := e.eng.SendMessage(e.Context(), "", p)
	if err != nil {
		e.Fatal(err)
	}
	return res.Queued
}

func (e *queueEnv) queue(p protocol.MessageSendParams) string {
	e.Helper()
	p.Delivery = "queue"
	qm := e.send(p)
	if qm == nil {
		e.Fatalf("%q was not queued", p.Text)
	}
	return qm.ID
}

func (e *queueEnv) access(mode protocol.PermissionMode) {
	e.Helper()
	if _, err := e.st.UpdateThread(e.Context(), protocol.ThreadUpdateParams{ID: e.thread, PermissionMode: &mode}); err != nil {
		e.Error(err)
	}
}

func (e *queueEnv) sendNow(id string) {
	e.Helper()
	if _, err := e.eng.QueueSendNow(e.Context(), "", e.thread, id); err != nil {
		e.Fatal(err)
	}
}

// turns are the turns so far: text, model, effort, speed and access.
func (e *queueEnv) turns() []string {
	var out []string
	for _, s := range e.adapter.Sessions() {
		for _, in := range s.SentTurns() {
			out = append(out, fmt.Sprintf("%s %s %s %s %s", in.Text, in.Model, in.Effort, in.Speed, s.Request().PermissionMode))
		}
	}
	return out
}

func (e *queueEnv) waitFor(want ...string) {
	e.Helper()
	for end := time.Now().Add(10 * time.Second); len(e.turns()) < len(want) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.turns(); !slices.Equal(got, want) {
		e.Fatalf("turns:\n%q\nwant:\n%q", got, want)
	}
}

func (e *queueEnv) settings() string {
	e.Helper()
	th, err := e.st.GetThread(e.Context(), e.thread)
	if err != nil {
		e.Fatal(err)
	}
	return fmt.Sprintf("%s %s %s %s", th.ModelID, th.Effort, th.Speed, th.PermissionMode)
}

var (
	endsSoon  = provider.MockTurnScript{TextChunks: []string{"a", "b", "c"}, StepDelay: 150 * time.Millisecond}
	runsOn    = provider.MockTurnScript{TextChunks: []string{"a"}, WaitUntilStopped: true}
	ownFast   = protocol.MessageSendParams{Text: "fast", ModelID: "model-1", Effort: protocol.EffortHigh, Speed: protocol.ModelSpeedFast, PermissionMode: protocol.PermissionPlan}
	ownSlow   = protocol.MessageSendParams{Text: "slow", ModelID: "model-2", Effort: protocol.EffortMedium, PermissionMode: protocol.PermissionSupervised}
	fastTurn  = "fast model-1 high fast plan"
	firstTurn = "first model-0 low  full_access"
)

func TestQueuedMessagesRunWithTheirOwnSettings(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	e.queue(ownFast)
	e.access(protocol.PermissionSupervised) // A message can't raise it.
	e.queue(ownSlow)
	e.queue(protocol.MessageSendParams{Text: "plain"})
	model, effort := "model-3", protocol.EffortLow
	if _, err := e.st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: e.thread, ModelID: &model, Effort: &effort}); err != nil {
		t.Fatal(err)
	}
	e.waitFor(firstTurn, fastTurn, "slow model-2 medium fast supervised", "plain model-3 low fast supervised")
	if got := e.settings(); got != "model-3 low fast supervised" {
		t.Errorf("the queued messages changed the thread's settings to %s", got)
	}
}

func TestQueuedMessagesKeepTheirSettingsOverARestart(t *testing.T) {
	dir := t.TempDir()
	open := func() *store.Store {
		st, err := store.Open(context.Background(), store.Options{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	st := open()
	e := newQueueEnv(t, st, runsOn)
	e.start()
	first := e.queue(ownFast)
	e.access(protocol.PermissionSupervised) // A message can't raise it.
	e.queue(ownSlow)
	if err := e.eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	again := newQueueEnv(t, open(), endsSoon)
	again.thread = e.thread
	again.sendNow(first)
	again.waitFor(fastTurn, "slow model-2 medium fast supervised")
}

func TestSendNowKeepsAMessagesOwnSettings(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	same := e.queue(protocol.MessageSendParams{Text: "same", ModelID: "model-0", Effort: protocol.EffortLow, PermissionMode: protocol.PermissionFullAccess})
	e.sendNow(same)
	waitUntil(t, 5*time.Second, func() bool { return len(e.adapter.Sessions()[0].RecordedSteers()) == 1 }, "a message with the turn's settings wasn't steered")
	e.waitFor(firstTurn)
	e.sendNow(e.queue(ownFast))
	e.waitFor(firstTurn, fastTurn)
	if n := len(e.adapter.Sessions()[0].RecordedSteers()); n != 1 {
		t.Errorf("%d steers", n)
	}
}

// A turn that began before the queue was drained doesn't take the message with
// other settings, which stays the next one.
func TestQueuedMessageWithOtherSettingsWaitsForItsOwnTurn(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	e.queue(ownFast)
	e.queue(ownSlow)
	drained := make(chan bool, 1)
	e.eng.drainNextQueued(e.thread, "", "", e.eng.threadStopEpoch(e.thread), false, func(d bool) { drained <- d })
	if !<-drained {
		t.Fatal("nothing was drained")
	}
	defer e.eng.threadLocks.Lock(e.thread)() // The drain is over.
	left, err := e.st.ListQueuedMessages(t.Context(), e.thread)
	if err != nil || len(left) != 2 || left[0].Text != "fast" || left[0].Settings == nil || left[0].Settings.ModelID != "model-1" || left[0].Settings.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the queue is %+v, %v", left, err)
	}
	if n := len(e.adapter.Sessions()[0].RecordedSteers()); n != 0 {
		t.Errorf("%d steers", n)
	}
}

func TestQueuedMessageGetsNoMoreThanTheThreadsAccess(t *testing.T) {
	const plan, asks, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for _, c := range []struct {
		name            string
		own, then, want protocol.PermissionMode
		sendNow         bool
	}{
		{"lowered", full, asks, asks, false},
		{"lowered, send now", full, asks, asks, true},
		{"lowered, without its own, send now", "", asks, asks, true},
		{"raised", plan, full, plan, false},
		{"raised, send now", plan, full, plan, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			script := endsSoon
			if c.sendNow {
				script = runsOn
			}
			e := newQueueEnv(t, openTestStore(t), script)
			e.start()
			id := e.queue(protocol.MessageSendParams{Text: "next", PermissionMode: c.own})
			e.access(c.then)
			if c.sendNow {
				e.sendNow(id)
			}
			e.waitFor(firstTurn, "next model-0 low  "+string(c.want))
			if got := e.settings(); got != "model-0 low  "+string(c.then) {
				t.Errorf("the thread has %s", got)
			}
		})
	}
}

// The turn is stored by then, but the agent doesn't have the message yet.
func TestAccessLoweredBeforeTheAgentHasAQueuedMessage(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	run := func(name string, set func(e *queueEnv, queued func(provider.SessionRequest) bool)) {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			set(e, func(req provider.SessionRequest) bool { return req.Model == "model-1" && req.PermissionMode == full })
			e.start()
			e.queue(protocol.MessageSendParams{Text: "next", ModelID: "model-1", PermissionMode: full})
			e.waitFor(firstTurn, "next model-1 low  plan")
			th, err := e.st.GetThread(t.Context(), e.thread)
			if err != nil {
				t.Fatal(err)
			}
			if begun, _ := e.eng.LivePermissionModes(th); begun != plan {
				t.Errorf("the turn is taken for %q", begun)
			}
		})
	}
	run("while it starts", func(e *queueEnv, queued func(provider.SessionRequest) bool) {
		e.adapter.starting = func(req provider.SessionRequest) {
			if queued(req) {
				e.access(plan)
			}
		}
	})
	run("while the Drive is mounted", func(e *queueEnv, queued func(provider.SessionRequest) bool) {
		e.workspace = e.TempDir()
		e.adapter.starting = func(req provider.SessionRequest) {
			if !queued(req) {
				return
			}
			unlock := e.eng.driveLocks.Lock(driveMountID(e.thread))
			go func() {
				defer unlock()
				time.Sleep(200 * time.Millisecond) // It waits for the mount by then.
				if len(e.turns()) != 1 {
					e.Error("the mount didn't hold up the turn")
				}
				e.access(plan)
			}()
		}
	})
	run("as it resumes once more", func(e *queueEnv, queued func(provider.SessionRequest) bool) {
		tries := 0
		e.adapter.refuses = func(req provider.SessionRequest) bool {
			if !queued(req) {
				return false
			}
			tries++
			if tries == 2 {
				e.access(plan)
			}
			return tries == 1
		}
	})
}
