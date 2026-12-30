package orchestrator

import (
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
