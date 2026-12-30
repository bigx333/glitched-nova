package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

type phoneNote struct{ id, title, subtitle string }

// fakePhone stands in for the system. The test runs what is sent to the UI.
type fakePhone struct {
	n       *phoneNotifier
	ui      chan func()
	notes   chan phoneNote
	allowed bool // Changed only while no check runs.
	answer  bool // What the user says when asked.
	saved   []bool
	held    int
}

func newFakePhone(want, allowed bool) *fakePhone {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.ActiveHub.ID = "hub-1"
	st.Preferences.SystemNotifications = false // The desktops' switch.
	f := &fakePhone{ui: make(chan func(), 8), notes: make(chan phoneNote, 8), allowed: allowed}
	f.n = &phoneNotifier{
		st: st, sh: mobile.NewShell(),
		allowed: func() bool { return f.allowed },
		ask:     func() bool { f.allowed = f.answer; return f.answer },
		show: func(id, title, subtitle, _ string) error {
			f.notes <- phoneNote{id, title, subtitle}
			return nil
		},
		save:        func(on bool) { f.saved = append(f.saved, on) },
		keepRunning: func(string) func() { f.held++; return func() { f.held-- } },
		dispatch:    func(fn func()) { f.ui <- fn },
	}
	f.n.start(want, want)
	if want {
		f.runUI()
	}
	return f
}

func (f *fakePhone) runUI() { (<-f.ui)() }

func TestPhoneTellsOfWhatTheDesktopTellsOf(t *testing.T) {
	f := newFakePhone(true, true)
	st, sh := f.n.st, f.n.sh
	st.Threads = []protocol.Thread{{ID: "th", Title: "Deploy"}}
	b := newClientBackend(nil)
	b.setPhoneNotifier(f.n)
	asked := 0
	ask := func() {
		asked++
		b.tellOfRequest(st, protocol.RuntimeRequest{ID: fmt.Sprint("r", asked), ThreadID: "th", Title: "Ship it?"}, nil)
	}
	want := func(when, title, subtitle string) {
		t.Helper()
		select {
		case got := <-f.notes:
			if got.title != title || got.subtitle != subtitle {
				t.Fatalf("%s: %+v", when, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no notification", when)
		}
	}

	ask()
	want("a question", "Nova needs your input", "Ship it?")
	b.tellOfRunEnd(st, "th", protocol.RunStatusCompleted, "")
	want("the end of a run", "Turn completed", "Deploy")

	// Of the crew, only what asks or failed.
	st.Subagents = []protocol.Thread{{ID: "crew", Title: "Build", CaptainID: "cap", Kind: protocol.ThreadKindSubagent}}
	b.tellOfRunEnd(st, "crew", protocol.RunStatusCompleted, "")
	b.tellOfRunEnd(st, "crew", protocol.RunStatusFailed, "")
	want("a crew thread that failed", "Run failed", "Build")

	// The desktop has the same rule.
	var desktop []string
	d := newClientBackend(nil)
	d.SetNotifyFunc(func(title, _, _, _ string) { desktop = append(desktop, title) })
	st.Preferences.SystemNotifications = true
	d.tellOfRunEnd(st, "crew", protocol.RunStatusCompleted, "")
	d.tellOfRunEnd(st, "crew", protocol.RunStatusFailed, "")
	if len(desktop) != 1 || desktop[0] != "Run failed" {
		t.Fatalf("the desktop tells %q of crew", desktop)
	}

	// None for the chat on the screen, but again once the app is out of sight.
	sh.ActiveThreadID = "th"
	ask()
	f.n.suspend()
	b.tellOfRunEnd(st, "th", protocol.RunStatusFailed, "boom")
	want("in the background", "Run failed", "Deploy")
	f.n.resume()
	f.runUI()

	// None with the switch off.
	sh.ActiveThreadID = ""
	f.n.set(false)
	ask()
	f.n.set(true)
	ask() // The system hasn't answered yet.
	f.runUI()
	b.tellOfRunEnd(st, "th", protocol.RunStatusCompleted, "")
	want("only the last one", "Turn completed", "Deploy")
	if len(f.notes) != 0 {
		t.Fatalf("%d more notifications", len(f.notes))
	}
}

// A question whose card the user has in front of them gives no notification.
func TestNoNotificationForACardOnScreen(t *testing.T) {
	question := func(st *state.AppState, b *clientBackend, threadID, id string) {
		ev := protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRuntimeRequest, ThreadID: threadID, RuntimeRequest: &protocol.RuntimeRequestDelta{
				Request: protocol.RuntimeRequest{ID: id, ThreadID: threadID, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: id}},
		}}
		st.ApplyRealtimeEvent(ev)
		b.handleSideEffectsOnUI(st, ev, nil)
	}
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain}
	threads := []protocol.Thread{captain, {ID: "crew", CaptainID: "cap"}, {ID: "alone"}}

	check := func(t *testing.T, st *state.AppState, b *clientBackend, show func(threadID string), told func(quiet bool) string) {
		st.Captains, st.Threads = []protocol.Thread{captain}, threads
		for i, tc := range []struct {
			open, asks string
			quiet      bool
		}{
			{"cap", "crew", true},
			{"cap", "cap", true},
			{"cap", "alone", false},
			{"crew", "crew", true},
			{"crew", "cap", false},
			{"", "crew", false},
		} {
			show(tc.open)
			id := fmt.Sprint("q", i)
			question(st, b, tc.asks, id)
			if tc.quiet {
				id = ""
			}
			if got := told(tc.quiet); got != id {
				t.Errorf("%q open, %q asks: told of %q, want %q", tc.open, tc.asks, got, id)
			}
		}
	}

	t.Run("phone", func(t *testing.T) {
		f := newFakePhone(true, true)
		b := newClientBackend(nil)
		b.setPhoneNotifier(f.n)
		told := func(quiet bool) string { // It comes from a goroutine.
			wait := 10 * time.Second
			if quiet {
				wait = 100 * time.Millisecond
			}
			select {
			case n := <-f.notes:
				return n.subtitle
			case <-time.After(wait):
				return ""
			}
		}
		check(t, f.n.st, b, func(id string) { f.n.sh.ActiveThreadID = id }, told)
		f.n.sh.ActiveThreadID = "cap"
		f.n.suspend()
		if question(f.n.st, b, "crew", "hidden"); told(false) != "hidden" {
			t.Error("not told of a crew question while the app is hidden")
		}
	})
	t.Run("desktop", func(t *testing.T) {
		st, b, open, last := state.NewAppState(nil), newClientBackend(nil), "", ""
		st.Sound.SetMuted(true)
		st.Preferences.SystemNotifications = true
		b.SetNotifyFunc(func(_, subtitle, _, _ string) { last = subtitle })
		b.setChatOnScreen(func() string { return open })
		check(t, st, b, func(id string) { open = id }, func(bool) string {
			got := last
			last = ""
			return got
		})
	})
}

func TestPhoneNotificationOpensItsThread(t *testing.T) {
	f := newFakePhone(true, true)
	st, sh := f.n.st, f.n.sh
	f.n.tell("th", "Turn completed", "", "")
	id := (<-f.notes).id
	if applyMobileDeepLink(id, st, sh); sh.ActiveThreadID != "th" {
		t.Fatalf("%s opened %q", id, sh.ActiveThreadID)
	}
	st.ActiveHub.ID = "hub-2"
	if applyMobileDeepLink(id, st, sh); sh.ActiveThreadID != "" || sh.ActiveTab != mobile.TabMachines || len(st.Toasts) != 1 {
		t.Fatalf("on another hub: thread %q, tab %d, toasts %+v", sh.ActiveThreadID, sh.ActiveTab, st.Toasts)
	}
}

func TestPhoneNotificationSwitchShowsWhatTheSystemAllows(t *testing.T) {
	f := newFakePhone(false, false)
	turnOn := func() {
		f.n.sh.NotificationsOn = true // As the switch does.
		f.n.set(true)
		f.runUI()
	}
	turnOn() // The user refuses.
	if f.n.sh.NotificationsOn || f.saved[len(f.saved)-1] || len(f.n.st.Toasts) != 1 || !strings.Contains(f.n.st.Toasts[0].Body, "settings") {
		t.Fatalf("refused: on %v, saved %v, toasts %+v", f.n.sh.NotificationsOn, f.saved, f.n.st.Toasts)
	}
	f.answer = true
	turnOn()
	if !f.n.sh.NotificationsOn || !f.saved[len(f.saved)-1] {
		t.Fatalf("allowed: on %v, saved %v", f.n.sh.NotificationsOn, f.saved)
	}
	for _, allowed := range []bool{false, true} { // Changed in the phone's settings.
		f.n.suspend()
		f.allowed = allowed
		f.n.resume()
		f.runUI()
		if f.n.sh.NotificationsOn != allowed {
			t.Fatalf("allowed %v in the settings, the switch shows %v", allowed, f.n.sh.NotificationsOn)
		}
	}
}

func TestPhoneAsksOnceByItself(t *testing.T) {
	for _, answer := range []bool{true, false} {
		f := newFakePhone(false, false)
		f.answer = answer
		f.n.suspend()
		if f.n.st.OnMessageAccepted(); f.n.chosen || len(f.saved) != 0 {
			t.Fatal("asked in the background")
		}
		f.n.resume()
		f.n.st.OnMessageAccepted()
		f.runUI()
		if f.n.sh.NotificationsOn != answer || f.saved[len(f.saved)-1] != answer || len(f.n.st.Toasts) != 0 {
			t.Fatalf("answer %v: on %v, saved %v, toasts %+v", answer, f.n.sh.NotificationsOn, f.saved, f.n.st.Toasts)
		}
		asked := len(f.saved)
		if f.n.st.OnMessageAccepted(); len(f.saved) != asked {
			t.Fatalf("answer %v: asked again", answer)
		}
	}
	f := newFakePhone(false, false)
	f.n.set(false) // The user used the switch.
	if f.n.st.OnMessageAccepted(); f.n.want {
		t.Fatal("asked a user who turned the switch off")
	}
}

func TestPhoneKeepsRunningOnlyWhileAnAgentWorks(t *testing.T) {
	f := newFakePhone(true, true)
	st := f.n.st
	f.n.suspend()
	if f.held != 0 {
		t.Fatal("runs on with nothing to wait for")
	}
	st.Subagents = []protocol.Thread{{ID: "crew", Kind: protocol.ThreadKindSubagent, Status: protocol.ThreadStatusWorking, ActiveRunID: "r"}}
	f.n.suspend()
	if f.held != 1 {
		t.Fatal("doesn't run on while crew works")
	}
	if f.n.workChanged(); f.n.idle != nil {
		t.Fatal("lets go while crew works")
	}
	st.Subagents[0].NeedsAttention = true // It asked, which the user heard of.
	if f.n.workChanged(); f.n.idle == nil || f.held != 1 {
		t.Fatal("must let go, but not before the notification is out")
	}
	f.n.idle.Reset(0)
	if f.runUI(); f.held != 0 {
		t.Fatal("still held with nothing to wait for")
	}

	st.Subagents[0].NeedsAttention = false
	f.n.suspend()
	f.n.max.Reset(0)
	if f.runUI(); f.held != 0 {
		t.Fatal("held longer than the system allows")
	}
	f.n.suspend()
	f.n.max.Reset(0)
	late := <-f.ui // The time is up, just as the app comes back.
	if f.n.resume(); f.held != 0 {
		t.Fatal("still held when the app is back")
	}
	f.runUI()
	f.n.suspend()
	if late(); f.held != 1 {
		t.Fatal("an old timer ended the new hold")
	}
}
