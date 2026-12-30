package orchestrator

import (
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
		"send":                    send(protocol.MessageSendParams{}),
		"send with its access":    send(protocol.MessageSendParams{PermissionMode: full}),
		"agent's with its access": send(protocol.MessageSendParams{PermissionMode: full, FromAgent: true}),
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

// The user lowered the access after the agent's was checked against it.
func TestOnlyTheUsersChoiceRaisesTheAccess(t *testing.T) {
	const full, asks = protocol.PermissionFullAccess, protocol.PermissionSupervised
	for _, c := range []struct {
		name      string
		fromAgent bool
		want      protocol.PermissionMode
	}{{"agent", true, asks}, {"user", false, full}} {
		t.Run(c.name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), runsOn)
			e.start()
			e.access(asks)
			e.send(protocol.MessageSendParams{Text: "next", Delivery: "interrupt", PermissionMode: full, FromAgent: c.fromAgent})
			e.waitFor(firstTurn, "next model-0 low  "+string(c.want))
			if got := e.settings(); got != "model-0 low  "+string(c.want) {
				t.Errorf("the thread has %s", got)
			}
		})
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
	for _, c := range []struct {
		name  string
		start func(*queueEnv) error
		want  protocol.PermissionMode
	}{
		{"send", send(protocol.MessageSendParams{}), plan},
		{"agent's with its access", send(protocol.MessageSendParams{PermissionMode: full, FromAgent: true}), plan},
		{"user's with their access", send(protocol.MessageSendParams{PermissionMode: full}), full},
		{"notification", func(e *queueEnv) error {
			_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "interrupt", queuedMessageModeNotification)
			return err
		}, plan},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), runsOn)
			e.start()
			// A session of its own for the next turn.
			e.eng.evictAndCloseSession(e.eng.liveSession(e.thread))
			e.adapter.starting = func(req provider.SessionRequest) {
				if req.PermissionMode == full {
					e.access(plan)
				}
			}
			if err := c.start(e); err != nil {
				t.Fatal(err)
			}
			e.waitFor(firstTurn, "next model-0 low  "+string(c.want))
			th, err := e.st.GetThread(t.Context(), e.thread)
			if err != nil {
				t.Fatal(err)
			}
			if begun, _ := e.eng.LivePermissionModes(th); begun != c.want || th.PermissionMode != plan {
				t.Errorf("the turn is taken for %q, the thread has %q", begun, th.PermissionMode)
			}
		})
	}
}

// The session that takes the place of one that couldn't resume is started with
// the lowered access from the outset.
func TestAnotherSessionForATurnStartsWithTheLoweredAccess(t *testing.T) {
	const full, plan = protocol.PermissionFullAccess, protocol.PermissionPlan
	for _, chosen := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused at once, chosen %v", chosen), func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			e.start()
			var asked []protocol.PermissionMode
			e.adapter.starting = func(req provider.SessionRequest) { asked = append(asked, req.PermissionMode) }
			e.adapter.refuses = func(provider.SessionRequest) bool { return len(asked) == 1 }
			e.adapter.sending = func() { e.access(plan) }
			p := protocol.MessageSendParams{Text: "next", ModelID: "model-1", Delivery: "interrupt"}
			if chosen {
				p.PermissionMode = full
			}
			e.send(p)
			e.waitFor(firstTurn, "next model-1 low  "+string(plan))
			if !slices.Equal(asked, []protocol.PermissionMode{full, plan}) {
				t.Errorf("the sessions were started with %q", asked)
			}
		})
		t.Run(fmt.Sprintf("refused later, chosen %v", chosen), func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), runsOn)
			e.start()
			as := e.eng.liveSession(e.thread)
			as.mu.Lock()
			runID := as.activeRunID
			as.mu.Unlock()
			e.eng.sessionsMu.Lock()
			delete(e.eng.sessions, e.thread) // As tryResumeFallback does.
			e.eng.sessionsMu.Unlock()
			e.access(plan)
			var asked []protocol.PermissionMode
			e.adapter.starting = func(req provider.SessionRequest) { asked = append(asked, req.PermissionMode) }
			e.eng.retryTurnWithSession(nil, resumeRetryState{turnID: "turn", payload: turnStartEffectPayload{
				ThreadID: e.thread, RunID: runID, Text: "first", ProviderID: provider.MockDriverID, ModelID: "model-0", RunOrdinal: 1,
				Permission: string(full), ChosenAccess: chosen,
			}}, sessionAttempt{fresh: true})
			if !slices.Equal(asked, []protocol.PermissionMode{plan}) {
				t.Errorf("the sessions were started with %q", asked)
			}
		})
	}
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
	steer := func(e *queueEnv) error { // Lowered after the steer was stored.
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
