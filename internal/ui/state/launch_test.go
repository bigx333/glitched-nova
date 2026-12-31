package state

import (
	"context"
	"errors"
	"reflect"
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

// Stop without a shutdown hook, either before reaching the hub or with its
// answer still in flight. Only the device file survives.
func TestLaunchSurvivesAForcedStop(t *testing.T) {
	for name, calls := range map[string]int{"offline": 1, "lost reply": 2} {
		t.Run(name, func(t *testing.T) {
			arrived := calls == 2
			d := &device{}
			threads := map[string]protocol.Launch{}
			hub := &flakyHub{}
			st := d.open(t, hub)
			p := protocol.LaunchStartParams{Title: "Go", ProjectName: "Editor", Thread: &protocol.ThreadCreateParams{
				InitialPrompt: "Fix the parser", ProjectID: "proj", HostID: "machine",
				WorktreeMode: "existing_worktree", WorktreePath: "/work", BaseBranch: "topic",
				ProviderID: "provider", ModelID: "m", Effort: protocol.EffortHigh,
				PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess,
				AttachmentIDs: []string{"a"},
			}}
			file := protocol.Attachment{ID: "a", Filename: "example.txt"}
			var atStop []byte
			hub.reply = func(got protocol.LaunchStartParams) (protocol.Launch, error) {
				if l, ok := threads[got.ID]; ok {
					return l, nil
				}
				l := protocol.NewLaunch(got, time.Now())
				l.Rev, l.Status, l.Thread = 2, protocol.LaunchDone, &protocol.Thread{ID: "real"}
				threads[got.ID] = l
				atStop = d.file // after accepting the ID, before returning the reply
				return l, nil
			}
			if arrived {
				connect(st)
			}
			id := st.StartLaunch(p, file)
			p.ID = id
			if arrived {
				d.file = atStop
			} else if len(hub.ids) != 0 {
				t.Fatal("called the hub while disconnected")
			}
			st = d.open(t, hub)
			pl := st.PendingLaunch(id)
			if pl == nil || pl.Failed || !reflect.DeepEqual(pl.request, &p) || !reflect.DeepEqual(pl.Attachments, []protocol.Attachment{file}) || st.ActivePendingStepLabel(id) != "Waiting for the hub" {
				t.Fatalf("restored launch = %+v, file %s", pl, d.file)
			}
			if _, ok := st.FindThread(id); !ok {
				t.Fatal("waiting thread missing from the list")
			}
			connect(st)
			if len(threads) != 1 || st.LaunchedThread(id) != "real" || len(st.UnsentMessages) != 0 || len(hub.ids) != calls {
				t.Fatalf("starts %v, threads %+v, outbox %+v", hub.ids, threads, st.UnsentMessages)
			}
			st = d.open(t, hub)
			connect(st)
			if len(st.UnsentMessages) != 0 || len(hub.ids) != calls {
				t.Fatal("replayed a confirmed launch")
			}
		})
	}
}

func TestRefusedLaunchStaysUntilTakenBackOrRetried(t *testing.T) {
	hub := &flakyHub{reply: func(p protocol.LaunchStartParams) (protocol.Launch, error) {
		return protocol.Launch{}, protocol.NewRPCError(protocol.ErrCodeNotFound, "missing project", false)
	}}
	d := &device{}
	st := d.open(t, hub)
	id := st.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{InitialPrompt: "Try this", ProjectID: "p"}}, protocol.Attachment{ID: "a"})
	connect(st)
	st = d.open(t, hub)
	connect(st)
	if pl := st.PendingLaunch(id); pl == nil || !pl.Failed || pl.Error != "missing project" || len(hub.ids) != 1 {
		t.Fatalf("launch %+v, starts %v", pl, hub.ids)
	}
	st.RetryLaunch(id)
	if len(hub.ids) != 2 || hub.ids[1] != id {
		t.Fatalf("retry %v", hub.ids)
	}
	d.err = errors.New("disk full")
	st.DismissLaunchToDraft(id)
	if st.PendingLaunch(id) == nil || !st.Draft(NewThreadChat("p")).Empty() {
		t.Fatal("took back an unsent launch still on disk")
	}
	d.err = nil
	st.DismissLaunchToDraft(id)
	if draft := st.Draft(NewThreadChat("p")); draft.Text != "Try this" || len(draft.Files) != 1 || len(d.open(t, hub).UnsentMessages) != 0 {
		t.Fatalf("draft %+v, file %s", draft, d.file)
	}
}

func TestWaitingCaptainStaysWithItsHub(t *testing.T) {
	d := &device{}
	captain := protocol.CaptainCreateParams{Title: "Review", ProjectID: "p", HostID: "box", ModelID: "m", AutoStart: true}
	hub := &flakyHub{reply: func(p protocol.LaunchStartParams) (protocol.Launch, error) {
		if p.Captain == nil || !reflect.DeepEqual(*p.Captain, captain) {
			t.Fatalf("got %+v", p)
		}
		l := protocol.NewLaunch(p, time.Now())
		l.Rev = 1
		return l, nil
	}}
	st := d.open(t, hub)
	st.OpenNewCaptainModal()
	d.err = errors.New("disk full")
	if id := st.StartLaunch(protocol.LaunchStartParams{Captain: &captain}); id != "" || !st.ShowNewCaptainModal {
		t.Fatal("closed the Captain form before saving the launch")
	}
	d.err = nil
	id := st.StartLaunch(protocol.LaunchStartParams{Captain: &captain})
	if st.ShowNewCaptainModal {
		t.Fatal("kept the Captain form after saving the launch")
	}
	st = d.open(t, hub)
	st.ShowCaptains(nil)
	if len(st.Captains) != 1 || st.Captains[0].ID != id || !st.PendingLaunch(id).Waiting {
		t.Fatalf("captains %+v", st.Captains)
	}
	st.SwitchToHub(HubProfileView{ID: "b"})
	connect(st)
	if st.PendingLaunch(id) != nil || len(hub.ids) != 0 {
		t.Fatal("another hub got the Captain")
	}
	st.SetConnection(ConnReconnecting)
	st.SwitchToHub(HubProfileView{ID: "a"})
	connect(st)
	if len(hub.ids) != 1 || hub.ids[0] != id || len(st.UnsentMessages[id]) != 1 || st.UnsentMessages[id][0].LaunchStatus != protocol.LaunchRunning {
		t.Fatalf("starts %v, outbox %+v", hub.ids, st.UnsentMessages)
	}
}

func TestLaunchKeptThroughSetupAndFailure(t *testing.T) {
	d := &device{}
	hub := &flakyHub{reply: func(p protocol.LaunchStartParams) (protocol.Launch, error) {
		l := protocol.NewLaunch(p, time.Now())
		l.Rev = 1
		return l, nil
	}}
	st := d.open(t, hub)
	connect(st)
	p := protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{
		InitialPrompt: "read this", ProjectID: "p", AttachmentIDs: []string{"a"},
	}}
	id := st.StartLaunch(p, protocol.Attachment{ID: "a"})
	p.ID = id
	st = d.open(t, hub)
	if pl := st.PendingLaunch(id); pl == nil || pl.InitialPrompt != "read this" || len(pl.Attachments) != 1 || pl.Failed {
		t.Fatalf("offline during setup: %+v", pl)
	}
	connect(st)
	if len(hub.ids) != 1 {
		t.Fatalf("restarted a known launch: %v", hub.ids)
	}
	l := protocol.NewLaunch(p, time.Now())
	l.Rev, l.Status, l.Error = 2, protocol.LaunchFailed, "worktree gone"
	st.ApplyLaunch(l)
	st = d.open(t, hub)
	st.ApplyLaunches(nil, time.Now().Add(time.Minute))
	if pl := st.PendingLaunch(id); pl == nil || !pl.CanEditPrompt() || pl.Error != l.Error || len(pl.Attachments) != 1 {
		t.Fatalf("lost failed setup: %+v", pl)
	}
	st.RetryLaunch(id)
	if len(hub.calls) != 2 || hub.calls[1] != protocol.MethodLaunchRetry {
		t.Fatalf("calls: %v", hub.calls)
	}
	l.Rev, l.Status, l.Thread = 3, protocol.LaunchDone, &protocol.Thread{ID: "real"}
	st.ApplyLaunch(l)
	if len(d.open(t, hub).UnsentMessages) != 0 {
		t.Fatal("copy left after the thread started")
	}
}

func TestUnknownLaunchOutcomeExpiresWithoutAnotherStart(t *testing.T) {
	d := &device{}
	hub := &flakyHub{lost: 5}
	st := d.open(t, hub)
	connect(st)
	id := st.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{InitialPrompt: "only once"}})
	msg := st.UnsentMessages[id][0]
	msg.At = time.Now().Add(-waitingLimit - time.Minute)
	st.SaveUnsentMessage(id, msg)
	st = d.open(t, hub)
	connect(st)
	for range 2 {
		pl := st.PendingLaunch(id)
		if pl == nil || !pl.Failed || pl.InitialPrompt != "only once" || pl.RetryFn != nil {
			t.Fatalf("expired launch: %+v", pl)
		}
		st.RetryLaunch(id)
		st = d.open(t, hub)
		connect(st)
	}
	if len(hub.ids) != 1 {
		t.Fatalf("started again after the hub could have forgotten: %v", hub.ids)
	}
}
