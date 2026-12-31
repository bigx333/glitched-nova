package state

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// flakyHub loses the first replies to launch.start.
type flakyHub struct {
	BaseBackend
	mu    sync.Mutex
	lost  int
	ids   []string
	calls []string
	reply func(p protocol.LaunchStartParams) (protocol.Launch, error)
}

func (h *flakyHub) Call(_ context.Context, method string, params, result any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, method)
	p, ok := params.(protocol.LaunchStartParams)
	if !ok {
		return nil
	}
	h.ids = append(h.ids, p.ID)
	if len(h.ids) <= h.lost {
		return errors.New("connection lost")
	}
	l, err := h.reply(p)
	if err == nil {
		*result.(*protocol.Launch) = l
	}
	return err
}

func TestStartLaunchResendsUntilTheHubAnswers(t *testing.T) {
	hub := &flakyHub{lost: 2, reply: func(p protocol.LaunchStartParams) (protocol.Launch, error) {
		l := protocol.NewLaunch(p, time.Now())
		l.Rev = 1
		return l, nil
	}}
	s := NewAppState(hub)
	applied := make(chan func(), 1)
	s.asyncDispatch = func(fn func()) { applied <- fn }
	taken := 0
	s.OnMessageAccepted = func() { taken++ }
	id := s.StartLaunch(protocol.LaunchStartParams{Title: "Go", Thread: &protocol.ThreadCreateParams{InitialPrompt: "go"}})
	select {
	case fn := <-applied:
		fn()
	case <-time.After(10 * time.Second):
		t.Fatal("the launch was never delivered")
	}
	if len(hub.ids) != 3 || hub.ids[0] != id || hub.ids[2] != id {
		t.Fatalf("starts = %v, want the same ID three times", hub.ids)
	}
	if pl := s.PendingLaunch(id); pl == nil || pl.Failed || pl.confirmedAt.IsZero() || taken != 1 {
		t.Fatalf("pending launch = %+v, heard of it %d times", pl, taken)
	}
}

func TestStartLaunchOnOlderHubSaysSo(t *testing.T) {
	s := NewAppState(&flakyHub{reply: func(protocol.LaunchStartParams) (protocol.Launch, error) {
		return protocol.Launch{}, protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown method "launch.start"`, false)
	}})
	s.OnMessageAccepted = func() { t.Error("heard of a launch that the hub refused") }
	id := s.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{}})
	if pl := s.PendingLaunch(id); pl == nil || !pl.Failed || pl.Error != launchDeliveryError(protocol.NewRPCError(protocol.ErrCodeNotFound, protocol.MethodLaunchStart, false)) {
		t.Fatalf("pending launch = %+v", pl)
	}
}

func TestApplyLaunchMirrorsTheHub(t *testing.T) {
	hub := &flakyHub{}
	s := NewAppState(hub)
	// Another client's launch shows up without taking over the screen.
	l := protocol.NewLaunch(protocol.LaunchStartParams{ID: "pending-a", Title: "Fix", Thread: &protocol.ThreadCreateParams{HostID: "cloud:boat", InitialPrompt: "fix"}}, time.Now())
	l.Rev = 5
	s.ApplyLaunch(l)
	if th, ok := s.FindThread("pending-a"); !ok || th.Status != protocol.ThreadStatusWorking || s.ActiveRoute().ID == "pending-a" {
		t.Fatalf("placeholder = %+v, route %+v", th, s.ActiveRoute())
	}
	// A thread list from the hub does not have the placeholder.
	s.Threads = nil
	s.SyncPendingThreadFlags()
	if _, ok := s.FindThread("pending-a"); !ok {
		t.Fatal("a thread refresh dropped the placeholder")
	}

	// The thread already ended. The record, which has it as created, and an
	// update that comes late must not set it back to working.
	s.Threads = append(s.Threads, protocol.Thread{ID: "th-1", Status: protocol.ThreadStatusIdle})
	done := l
	done.Rev, done.Status, done.Thread = 7, protocol.LaunchDone, &protocol.Thread{ID: "th-1", Status: protocol.ThreadStatusWorking}
	s.ApplyLaunch(done)
	s.ApplyLaunch(l)
	if th, ok := s.FindThread("th-1"); !ok || th.Status != protocol.ThreadStatusIdle {
		t.Fatalf("launched thread = %+v", th)
	}
	if _, ok := s.FindThread("pending-a"); ok || s.LaunchedThread("pending-a") != "th-1" {
		t.Fatalf("placeholder left, LaunchedThread = %q", s.LaunchedThread("pending-a"))
	}

	// Dismissing tells the hub, and its records in flight stay ignored.
	b := l
	b.ID = "pending-b"
	s.ApplyLaunch(b)
	s.DismissPendingLaunch("pending-b")
	b.Rev++
	s.ApplyLaunch(b)
	if s.PendingLaunch("pending-b") != nil || len(hub.calls) != 1 || hub.calls[0] != protocol.MethodLaunchDismiss {
		t.Fatalf("dismissed launch = %+v, calls %v", s.PendingLaunch("pending-b"), hub.calls)
	}
	// A hub that still lists it missed the dismissal and is told again.
	s.ApplyLaunches([]protocol.Launch{b}, time.Now())
	if s.PendingLaunch("pending-b") != nil || len(hub.calls) != 2 || hub.calls[1] != protocol.MethodLaunchDismiss {
		t.Fatalf("calls after a lost dismissal = %v", hub.calls)
	}

	// One dismissed elsewhere is missing from the hub's list.
	c := l
	c.ID = "pending-c"
	s.ApplyLaunch(c)
	s.ApplyLaunches(nil, time.Now().Add(time.Second))
	if s.PendingLaunch("pending-c") != nil || s.LaunchedThread("pending-c") != "" {
		t.Fatal("a launch dismissed elsewhere is still shown")
	}
}

func TestAFailedLaunchGetsItsFilesFromAnUpdatedHub(t *testing.T) {
	st := NewAppState(nil)
	l := protocol.Launch{ID: "pending-1", Rev: 3, Status: protocol.LaunchFailed, Prompt: "read this", Error: "no space left"}
	st.ApplyLaunch(l)
	l.Rev, l.Attachments = 4, []protocol.Attachment{{ID: "f", Filename: "notes.txt"}}
	st.ApplyLaunch(l)
	msgs := st.ActiveMessages["pending-1"]
	if len(msgs) != 1 || msgs[0].Text != "read this" || len(msgs[0].Attachments) != 1 {
		t.Errorf("messages %+v, want the prompt with its file", msgs)
	}
	if d := st.DismissPendingLaunch("pending-1"); d.Text != "read this" || len(d.Files) != 1 {
		t.Errorf("draft %+v, want the prompt with its file", d)
	}
}
