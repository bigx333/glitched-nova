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

// roomSession has room for one event, and a reader with 40.
type roomSession struct {
	events chan AgentEvent
	done   chan struct{} // Its reader has nothing more to say.
	end    func()
}

func eachRoomSession(t *testing.T, limit time.Duration, do func(t *testing.T, s roomSession)) {
	run := func(name string, start func(ctrl *TurnControl, s roomSession) (emit func(AgentEvent), closeEvents, end func())) {
		t.Run(name, func(t *testing.T) {
			s := roomSession{events: make(chan AgentEvent, 1), done: make(chan struct{})}
			ctrl := NewTurnControl(context.Background())
			ctrl.roomLimit = limit
			emit, closeEvents, end := start(ctrl, s)
			s.end = end
			go func() {
				for range 40 {
					emit(AgentEvent{Kind: EventHeartbeat})
				}
				close(s.done)
				closeEvents()
			}()
			for len(s.events) == 0 {
				time.Sleep(time.Millisecond)
			}
			do(t, s)
		})
	}
	_, stdin := io.Pipe()
	req := SessionRequest{ThreadID: "t"}
	for _, how := range []string{"close", "cancel", "input"} {
		pick := func(ctrl *TurnControl, close func() error) func() {
			if how == "cancel" {
				return ctrl.Cancel
			}
			return func() { _ = close() }
		}
		run("codex/"+how, func(ctrl *TurnControl, r roomSession) (func(AgentEvent), func(), func()) {
			s := &codexSession{req: req, ctrl: ctrl, stdin: stdin, events: r.events, done: r.done}
			if how == "input" { // After a failed answer to a plan nobody closes the session.
				return s.emit, s.closeEvents, s.closeInput
			}
			return s.emit, s.closeEvents, pick(ctrl, s.Close)
		})
		if how == "input" {
			continue
		}
		run("claude/"+how, func(ctrl *TurnControl, r roomSession) (func(AgentEvent), func(), func()) {
			s := &claudeSession{req: req, ctrl: ctrl, stdin: stdin, events: r.events, done: r.done}
			return s.emit, s.closeEvents, pick(ctrl, s.Close)
		})
		run("acp/"+how, func(ctrl *TurnControl, r roomSession) (func(AgentEvent), func(), func()) {
			s := &acpSession{req: req, ctrl: ctrl, stdin: stdin, events: r.events, done: r.done}
			return s.emit, s.closeEvents, pick(ctrl, s.Close)
		})
	}
}

func TestEndedSessionLosesNothingToASlowReader(t *testing.T) {
	eachRoomSession(t, 10*time.Second, func(t *testing.T, s roomSession) {
		got := make(chan int)
		go func() {
			n := 0
			for range s.events {
				n++
				time.Sleep(5 * time.Millisecond)
			}
			got <- n
		}()
		s.end()
		if n := <-got; n != 40 {
			t.Errorf("%d of 40 events arrived", n)
		}
	})
}

// All events together have the limit, not each.
func TestEndedSessionDoesNotNeedAReader(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	eachRoomSession(t, 200*time.Millisecond, func(t *testing.T, s roomSession) {
		began := time.Now()
		go s.end()
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			t.Fatal("it waits for somebody to read the events")
		}
		if took := time.Since(began); took < 100*time.Millisecond {
			t.Errorf("it gave up after %s", took)
		}
		n := 0
		for range s.events { // Until it is closed.
			n++
		}
		if n != 1 || strings.Count(logged.String(), "the last 39 events") != 1 || strings.Count(logged.String(), "\n") != 1 {
			t.Errorf("%d events arrived, the log has %q", n, logged.String())
		}
		logged.Reset() // The next reader begins later.
	})
}
