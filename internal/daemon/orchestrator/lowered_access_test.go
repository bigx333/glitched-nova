package orchestrator

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The user lowers the access after a new turn was asked for and before it is
// stored: it waits for the turn before it to stop.
func TestStartingTurnKeepsTheAccessTheUserLowered(t *testing.T) {
	const full, asks = protocol.PermissionFullAccess, protocol.PermissionSupervised
	send := func(p protocol.MessageSendParams) func(*queueEnv) error {
		return func(e *queueEnv) error {
			p.ThreadID, p.Text, p.Delivery = e.thread, "next", "interrupt"
			_, err := e.eng.SendMessage(e.Context(), "", p)
			return err
		}
	}
	for name, start := range map[string]func(*queueEnv) error{
		"send":                 send(protocol.MessageSendParams{}),
		"send with its access": send(protocol.MessageSendParams{PermissionMode: full}),
		"notification": func(e *queueEnv) error {
			_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "interrupt", queuedMessageModeNotification)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), provider.MockTurnScript{TextChunks: []string{"a"}, WaitUntilStopped: true, StopDelay: 400 * time.Millisecond})
			e.start()
			lowered := make(chan struct{})
			go func() {
				defer close(lowered)
				for e.adapter.Sessions()[0].StopCount() == 0 && t.Context().Err() == nil {
					time.Sleep(5 * time.Millisecond)
				}
				e.access(asks)
			}()
			if err := start(e); err != nil {
				t.Fatal(err)
			}
			<-lowered
			if got := e.settings(); got != "model-0 low  "+string(asks) {
				t.Errorf("the thread has %s", got)
			}
		})
	}
}

// An older app names the access that it shows, which another one may have
// changed since.
func TestAMessageCanLowerTheAccessButNotRaiseIt(t *testing.T) {
	const full, asks, plan = protocol.PermissionFullAccess, protocol.PermissionSupervised, protocol.PermissionPlan
	for named, want := range map[protocol.PermissionMode]protocol.PermissionMode{full: asks, asks: asks, "": asks, plan: plan} {
		for _, delivery := range []string{"interrupt", "queue"} {
			t.Run(fmt.Sprintf("%s %q", delivery, named), func(t *testing.T) {
				e := newQueueEnv(t, openTestStore(t), endsSoon)
				e.start()
				e.access(asks)
				e.send(protocol.MessageSendParams{Text: "next", Delivery: delivery, PermissionMode: named})
				e.waitFor(firstTurn, "next model-0 low  "+string(want))
				if got := e.settings(); got != "model-0 low  "+string(want) {
					t.Errorf("the thread has %s", got)
				}
			})
		}
	}
}

// The turn is stored by then, but the agent doesn't have the message yet.
func TestAccessLoweredAsATurnStarts(t *testing.T) {
	const full, plan = protocol.PermissionFullAccess, protocol.PermissionPlan
	send := func(p protocol.MessageSendParams) func(*queueEnv) error {
		return func(e *queueEnv) error {
			p.ThreadID, p.Text, p.Delivery = e.thread, "next", "interrupt"
			_, err := e.eng.SendMessage(e.Context(), "", p)
			return err
		}
	}
	for name, start := range map[string]func(*queueEnv) error{
		"send":                 send(protocol.MessageSendParams{}),
		"send with its access": send(protocol.MessageSendParams{PermissionMode: full}),
		"notification": func(e *queueEnv) error {
			_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "interrupt", queuedMessageModeNotification)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), runsOn)
			e.start()
			// A session of its own for the next turn.
			e.eng.evictAndCloseSession(e.eng.liveSession(e.thread))
			e.adapter.starting = func(req provider.SessionRequest) {
				if req.PermissionMode == full {
					e.access(plan)
				}
			}
			if err := start(e); err != nil {
				t.Fatal(err)
			}
			e.waitFor(firstTurn, "next model-0 low  "+string(plan))
			th, err := e.st.GetThread(t.Context(), e.thread)
			if err != nil {
				t.Fatal(err)
			}
			if begun, _ := e.eng.LivePermissionModes(th); begun != plan || th.PermissionMode != plan {
				t.Errorf("the turn is taken for %q, the thread has %q", begun, th.PermissionMode)
			}
		})
	}
}

// However often an agent is started for a turn, it gets no more access than the
// thread has by then.
func TestEveryStartHasNoMoreThanTheThreadsAccess(t *testing.T) {
	const full, plan = protocol.PermissionFullAccess, protocol.PermissionPlan
	modes := []protocol.PermissionMode{full, plan}
	setup := func(t *testing.T) (*queueEnv, *[]protocol.PermissionMode) {
		e := newQueueEnv(t, openTestStore(t), endsSoon)
		e.start()
		asked := new([]protocol.PermissionMode)
		e.adapter.starting = func(req provider.SessionRequest) { *asked = append(*asked, req.PermissionMode) }
		return e, asked
	}
	next := protocol.MessageSendParams{Text: "next", ModelID: "model-1", Delivery: "interrupt", PermissionMode: full}
	t.Run("it quit as it started", func(t *testing.T) {
		e, asked := setup(t)
		e.adapter.quits = func(provider.SessionRequest) error {
			if len(*asked) > 1 {
				return nil
			}
			e.access(plan)
			return &provider.StartError{Err: errors.New("quit"), Temporary: true}
		}
		e.send(next)
		e.waitFor(firstTurn, "next model-1 low  plan")
		if !slices.Equal(*asked, modes) {
			t.Errorf("it was started with %q", *asked)
		}
	})
	t.Run("it couldn't resume, and refused the turn", func(t *testing.T) {
		e, asked := setup(t)
		e.adapter.refuses = func(provider.SessionRequest) bool { return len(*asked) == 1 }
		e.adapter.sending = func() { e.access(plan) }
		e.send(next)
		e.waitFor(firstTurn, "next model-1 low  plan")
		if !slices.Equal(*asked, modes) {
			t.Errorf("it was started with %q", *asked)
		}
	})
	t.Run("it couldn't resume, and said so later", func(t *testing.T) {
		e, asked := setup(t)
		as := e.eng.liveSession(e.thread)
		as.mu.Lock()
		runID := as.activeRunID
		as.mu.Unlock()
		e.eng.sessionsMu.Lock()
		delete(e.eng.sessions, e.thread) // As tryResumeFallback does.
		e.eng.sessionsMu.Unlock()
		e.access(plan)
		e.eng.retryTurnWithSession(nil, resumeRetryState{turnID: "turn", payload: turnStartEffectPayload{
			ThreadID: e.thread, RunID: runID, Text: "first", ProviderID: provider.MockDriverID, ModelID: "model-0", RunOrdinal: 1, Permission: string(full),
		}}, sessionAttempt{fresh: true})
		if !slices.Equal(*asked, modes[1:]) {
			t.Errorf("it was started with %q", *asked)
		}
	})
}

// An app names no access with an ordinary message. A queued one still runs
// with no more than the thread had when it was sent.
func TestQueuedMessageKeepsTheAccessItWasSentUnder(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	e.access(protocol.PermissionPlan)
	e.queue(protocol.MessageSendParams{Text: "next", ModelID: "model-0", Effort: protocol.EffortLow})
	e.queue(protocol.MessageSendParams{Text: "plain"})
	e.access(protocol.PermissionFullAccess)
	e.waitFor(firstTurn, "next model-0 low  plan", "plain model-0 low  plan")
}

func TestRevisedDraftKeepsTheAccessTheUserLowered(t *testing.T) {
	const full, asks, plan = protocol.PermissionFullAccess, protocol.PermissionSupervised, protocol.PermissionPlan
	e, root := subagentFixture(t)
	d, err := e.DraftSubagent(t.Context(), protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	mode := asks
	if _, err := e.store.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: d.Thread.ID, PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ revised, want protocol.PermissionMode }{{full, asks}, {"", asks}, {plan, plan}, {asks, plan}} {
		res, err := e.DraftSubagent(t.Context(), protocol.SubagentDraftParams{ParentThreadID: root.ID, Ref: d.Thread.ID, Title: "To " + string(c.revised), PermissionMode: c.revised})
		if err != nil || res.Thread.PermissionMode != c.want || res.Thread.Title != "To "+string(c.revised) {
			t.Errorf("revised to %q it is %q with %q, %v", c.revised, res.Thread.Title, res.Thread.PermissionMode, err)
		}
	}
	// The user lowers it while a revision that names no access is under way.
	stale := d.Thread
	stale.PermissionMode = ""
	if got, err := e.store.ReviseSubagentDraft(t.Context(), stale, "ship"); err != nil || got.PermissionMode != plan {
		t.Errorf("the draft has %q, %v", got.PermissionMode, err)
	}
}

// A session with more access than the thread has by now gets no more messages:
// it could take one for a turn of its own.
func TestNoSteerIntoASessionWithMoreAccess(t *testing.T) {
	const plan = protocol.PermissionPlan
	send := func(e *queueEnv) error {
		_, err := e.eng.SendMessage(e.Context(), "", protocol.MessageSendParams{ThreadID: e.thread, Text: "next"})
		return err
	}
	notify := func(e *queueEnv) error {
		_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "auto", queuedMessageModeNotification)
		return err
	}
	steer := func(e *queueEnv) error { // Lowered while the stored steer waits for the thread.
		e.access(protocol.PermissionFullAccess)
		unlock := e.eng.threadLocks.Lock(e.thread)
		go func() {
			defer unlock()
			time.Sleep(200 * time.Millisecond)
			e.access(plan)
		}()
		return e.eng.runProviderTurnSteer(e.Context(), turnSteerEffectPayload{ThreadID: e.thread, SteerID: "s", Text: "next", StopEpoch: e.eng.threadStopEpoch(e.thread)})
	}
	for name, deliver := range map[string]func(*queueEnv) error{"message": send, "notification": notify, "steer under way": steer} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			e.start()
			e.access(plan)
			if err := deliver(e); err != nil {
				t.Fatal(err)
			}
			e.waitFor(firstTurn, "next model-0 low  plan")
			if n := len(e.adapter.Sessions()[0].RecordedSteers()); n != 0 {
				t.Errorf("%d steers", n)
			}
		})
	}
}

// Agents take a mode that they don't know for one that asks, which allows more
// than Plan.
func TestAnUnknownStoredAccessCountsAsPlan(t *testing.T) {
	for stored, want := range map[protocol.PermissionMode]protocol.PermissionMode{"what": protocol.PermissionPlan, "ask": protocol.PermissionSupervised} {
		e := newQueueEnv(t, openTestStore(t), endsSoon)
		e.start()
		e.access(stored)
		e.send(protocol.MessageSendParams{Text: "next", Delivery: "interrupt"})
		e.waitFor(firstTurn, "next model-0 low  "+string(want))
	}
}

func TestCompactionHasNoMoreThanTheThreadsAccess(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	stale, err := e.st.GetThread(t.Context(), e.thread)
	if err != nil {
		t.Fatal(err)
	}
	e.access(protocol.PermissionPlan)
	var got protocol.PermissionMode
	e.adapter.starting = func(req provider.SessionRequest) { got = req.PermissionMode }
	calledOff := func() bool { return false }
	if _, err := e.eng.compactConversation(t.Context(), e.adapter, stale, "s", "model-0", "", true, calledOff); err != nil || got != protocol.PermissionPlan {
		t.Errorf("it was started with %q, %v", got, err)
	}
}

func TestNoCompactionIfTheAccessIsLoweredAsItStarts(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	th, err := e.st.GetThread(t.Context(), e.thread)
	if err != nil {
		t.Fatal(err)
	}
	before := e.turns()
	e.adapter.starting = func(provider.SessionRequest) { e.access(protocol.PermissionPlan) }
	out, err := e.eng.compactConversation(t.Context(), e.adapter, th, "s", "model-0", "", true, func() bool { return true })
	if err != nil || !out.calledOff || out.compacted || out.problem == "" {
		t.Errorf("it ended with %+v, %v", out, err)
	}
	if got := e.turns(); !slices.Equal(got, before) {
		t.Errorf("the agent was asked: %q", got)
	}
}

// A thread without an access of its own follows the default, also when the user
// lowers that as a turn starts.
func TestATurnLeavesTheThreadOnTheDefaultAccess(t *testing.T) {
	const full, plan = protocol.PermissionFullAccess, protocol.PermissionPlan
	for name, start := range map[string]func(*queueEnv) error{
		"send": func(e *queueEnv) error {
			_, err := e.eng.SendMessage(e.Context(), "", protocol.MessageSendParams{ThreadID: e.thread, Text: "next", Delivery: "interrupt"})
			return err
		},
		"notification": func(e *queueEnv) error {
			_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "interrupt", queuedMessageModeNotification)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), runsOn)
			e.start()
			e.access("")
			e.defaultAccess(full)
			e.eng.evictAndCloseSession(e.eng.liveSession(e.thread))
			e.adapter.starting = func(req provider.SessionRequest) {
				if req.PermissionMode == full {
					e.defaultAccess(plan)
				}
			}
			if err := start(e); err != nil {
				t.Fatal(err)
			}
			e.waitFor(firstTurn, "next model-0 low  plan")
			if got := e.settings(); got != "model-0 low  " {
				t.Errorf("the thread has %s", got)
			}
		})
	}
}

func TestAMessageThatLowersTheDefaultAccessIsKept(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	e.access("")
	e.defaultAccess(protocol.PermissionFullAccess)
	e.send(protocol.MessageSendParams{Text: "next", Delivery: "interrupt", PermissionMode: protocol.PermissionPlan})
	e.waitFor(firstTurn, "next model-0 low  plan")
	if got := e.settings(); got != "model-0 low  plan" {
		t.Errorf("the thread has %s", got)
	}
}

// The other machine has a default of its own.
func TestADraftForAnotherMachineTakesTheAccessAlong(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	e.access("")
	e.defaultAccess(protocol.PermissionPlan)
	got, err := e.eng.DraftSubagent(t.Context(), protocol.SubagentDraftParams{ParentThreadID: e.thread, Title: "There", Prompt: "Go", HostID: "peer"})
	if err != nil || got.Thread.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the draft has %q, %v", got.Thread.PermissionMode, err)
	}
}

func (e *queueEnv) defaultAccess(mode protocol.PermissionMode) {
	e.Helper()
	if _, err := e.st.UpdatePreferences(e.Context(), fmt.Appendf(nil, `{"defaultPermissions":%q}`, mode)); err != nil {
		e.Error(err)
	}
}
