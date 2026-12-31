package provider

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

type roomSession struct {
	emit  func(AgentEvent)
	close func() error
	ends  func() // What its reader does at last.
}

// roomSessions are sessions of each adapter, with room for one event.
func roomSessions(ctrl *TurnControl, events chan AgentEvent) map[string]roomSession {
	req, done := SessionRequest{ThreadID: "t"}, make(chan struct{})
	_, stdin := io.Pipe()
	claude := &claudeSession{req: req, ctrl: ctrl, stdin: stdin, events: events, done: done}
	codex := &codexSession{req: req, ctrl: ctrl, stdin: stdin, events: events, done: done}
	acp := &acpSession{req: req, ctrl: ctrl, stdin: stdin, events: events, done: done}
	return map[string]roomSession{
		"claude": {claude.emit, claude.Close, func() { close(done); claude.closeEvents() }},
		"codex":  {codex.emit, codex.Close, func() { close(done); codex.closeEvents() }},
		"acp":    {acp.emit, acp.Close, func() { close(done); acp.closeEvents() }},
	}
}

func eachRoomSession(t *testing.T, limit time.Duration, do func(t *testing.T, s roomSession, events chan AgentEvent)) {
	for _, name := range []string{"claude", "codex", "acp"} {
		for _, cancel := range []bool{false, true} {
			t.Run(map[bool]string{false: "close ", true: "cancel "}[cancel]+name, func(t *testing.T) {
				ctrl, events := NewTurnControl(context.Background()), make(chan AgentEvent, 1)
				ctrl.roomLimit = limit
				s := roomSessions(ctrl, events)[name]
				go func() {
					for range 40 {
						s.emit(AgentEvent{Kind: EventHeartbeat})
					}
					s.ends()
				}()
				for len(events) == 0 {
					time.Sleep(time.Millisecond)
				}
				if cancel {
					ctrl.Cancel()
				}
				do(t, s, events)
			})
		}
	}
}

func TestCloseLosesNothingToASlowReader(t *testing.T) {
	eachRoomSession(t, 10*time.Second, func(t *testing.T, s roomSession, events chan AgentEvent) {
		got := make(chan int)
		go func() {
			n := 0
			for range events {
				n++
				time.Sleep(5 * time.Millisecond)
			}
			got <- n
		}()
		_ = s.close()
		if n := <-got; n != 40 {
			t.Errorf("%d of 40 events arrived", n)
		}
	})
}

// All events together have the limit, not each.
func TestCloseDoesNotNeedAReader(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	eachRoomSession(t, 200*time.Millisecond, func(t *testing.T, s roomSession, events chan AgentEvent) {
		began, closed := time.Now(), make(chan struct{})
		go func() { _ = s.close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			t.Fatal("it waits for somebody to read the events")
		}
		if took := time.Since(began); took < 100*time.Millisecond {
			t.Errorf("it gave up after %s", took)
		}
		n := 0
		for range events { // Until it is closed.
			n++
		}
		if n != 1 || strings.Count(logged.String(), "the last 39 events") != 1 || strings.Count(logged.String(), "\n") != 1 {
			t.Errorf("%d events arrived, the log has %q", n, logged.String())
		}
		logged.Reset() // The next reader begins later.
	})
}
