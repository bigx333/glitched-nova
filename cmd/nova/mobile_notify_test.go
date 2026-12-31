package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

type phoneNote struct{ id, title, body string }

// fakePhone stands in for the system. The test runs what is sent to the UI.
type fakePhone struct {
	n       *phoneNotifier
	ui      chan func()
	notes   chan phoneNote
	allowed bool // Changed only while no check runs.
	answer  bool // What the user says when asked.
	saved   []bool
	open    map[string]string // What was saved of it.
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
		show: func(id, title, body string) error {
			f.notes <- phoneNote{id, title, body}
			return nil
		},
		remove:      func(id string) { f.notes <- phoneNote{id: id} },
		saveOpen:    func(open map[string]string) { f.open = open },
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
	want := func(when, title, body string) {
		t.Helper()
		select {
		case got := <-f.notes:
			if got.title != title || got.body != body {
				t.Fatalf("%s: %+v", when, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no notification", when)
		}
	}

	ask()
	want("a question", "Deploy", "Ship it?")
	b.tellOfRunEnd(st, "th", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	want("the end of a run", "Deploy", "Finished")

	// Of the crew, only what asks or failed.
	st.Subagents = []protocol.Thread{{ID: "crew", Title: "Build", CaptainID: "cap", Kind: protocol.ThreadKindSubagent}}
	b.tellOfRunEnd(st, "crew", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	b.tellOfRunEnd(st, "crew", protocol.RunEndDelta{Status: protocol.RunStatusFailed})
	want("a crew thread that failed", "Build", "Failed")

	// The desktop has the same rule.
	var desktop []string
	d := newClientBackend(nil)
	d.SetNotifyFunc(func(_, title, _, _ string) { desktop = append(desktop, title) })
	st.Preferences.SystemNotifications = true
	d.tellOfRunEnd(st, "crew", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	d.tellOfRunEnd(st, "crew", protocol.RunEndDelta{Status: protocol.RunStatusFailed})
	if len(desktop) != 1 || desktop[0] != "Build" {
		t.Fatalf("the desktop tells %q of crew", desktop)
	}

	// None for the chat on the screen, but again once the app is out of sight.
	sh.ActiveThreadID = "th"
	card := ui.NewTester(func() { st.ShowCards(func() string { return fmt.Sprint("th/r", asked) }) }, 390, 844)
	ask()
	card.Close()
	b.tellOfRunEnd(st, "th", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	f.n.suspend()
	b.tellOfRunEnd(st, "th", protocol.RunEndDelta{Status: protocol.RunStatusFailed, Error: "boom"})
	want("in the background", "Deploy", "Failed: boom")
	f.n.resume()
	f.runUI()

	// None with the switch off.
	sh.ActiveThreadID = ""
	f.n.set(false)
	ask()
	f.n.set(true)
	ask() // The system hasn't answered yet.
	f.runUI()
	b.tellOfRunEnd(st, "th", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	want("only the last one", "Deploy", "Finished")
	if len(f.notes) != 0 {
		t.Fatalf("%d more notifications", len(f.notes))
	}
}

// A notification that asks for an answer goes once there is one, given here or on
// another device, also after the system has ended the app.
func TestPhoneRemovesAnsweredRequests(t *testing.T) {
	f := newFakePhone(true, true)
	st := f.n.st
	b := newClientBackend(nil)
	b.setPhoneNotifier(f.n)
	st.Threads = []protocol.Thread{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}}
	set := func(threadID, id string, status protocol.RuntimeRequestStatus) {
		st.ActiveRequests[threadID] = []protocol.RuntimeRequest{{ID: id, ThreadID: threadID, Title: "Allow Bash", Description: "Build", Status: status}}
	}
	next := func(want phoneNote) {
		t.Helper()
		select {
		case got := <-f.notes:
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("nothing came, want %+v", want)
		}
	}
	list := func() { b.tellOfNewRequests(st, nil, false, func(string) bool { return false }) }
	idA, idB := f.n.link("a"), f.n.link("b")

	set("a", "1", protocol.RequestStatusPending)
	list()
	next(phoneNote{idA, "A", "Allow Bash: Build"})
	set("b", "1", protocol.RequestStatusPending)
	list()
	next(phoneNote{idB, "B", "Allow Bash: Build"})
	set("a", "1", protocol.RequestStatusResolved)
	list()
	next(phoneNote{id: idA})
	if len(f.open) != 2 {
		t.Fatalf("saved %v before it was sure to be gone", f.open)
	}
	f.runUI()
	if len(f.open) != 1 || f.open[idB] != "b/1" {
		t.Fatalf("saved %v", f.open)
	}

	// The end of a run takes the place of the request, and stays.
	b.tellOfRunEnd(st, "b", protocol.RunEndDelta{Status: protocol.RunStatusCompleted})
	next(phoneNote{idB, "B", "Finished"})
	set("b", "1", protocol.RequestStatusResolved)
	list()

	// The app starts again, first on another hub.
	f.n.open = map[string]string{idA: "a/2", idB: "b/2"}
	set("b", "2", protocol.RequestStatusPending)
	b.noteRequest("b/2", true)
	delete(st.ActiveRequests, "a")
	st.ActiveHub.ID = "hub-2"
	f.n.forgetAnswered(func(string) bool { return true })
	st.ActiveHub.ID = "hub-1"
	// The hub couldn't ask the machine of a, or only one thread was listed.
	st.Hosts = []protocol.Host{{ID: "box", Status: protocol.HostStatusOnline}}
	st.Threads[0].HostID = "box"
	list()
	snapshot := func(failed ...string) {
		f.n.forgetAnswered(func(threadID string) bool { return st.RequestsListed(threadID, failed) })
	}
	snapshot("box")
	threads := st.Threads
	st.Threads = nil // Not known yet.
	snapshot("box")
	st.Threads = threads
	if <-f.n.posted; len(f.notes) != 0 {
		t.Fatalf("removed %+v, which may still be open", <-f.notes)
	}
	snapshot("other")
	next(phoneNote{id: idA})
	// The next request comes before the removal is known to be done.
	set("a", "3", protocol.RequestStatusPending)
	list()
	next(phoneNote{idA, "A", "Allow Bash: Build"})
	f.runUI()
	if <-f.n.posted; len(f.notes) != 0 || len(f.open) != 2 || f.open[idA] != "a/3" {
		t.Fatalf("%d more changes, saved %v", len(f.notes), f.open)
	}
}

// The app starts while the hub can't reach a machine, and the request there is
// answered elsewhere. The notification goes once the machine is back.
func TestPhoneRemovesAnAnsweredRequestOnceItsHostIsBack(t *testing.T) {
	for name, back := range map[string]func(r *cdcRefresher) error{
		"host list":          func(r *cdcRefresher) error { return r.refreshTable(protocol.HintEvent{Table: protocol.TableHosts}) },
		"still pending here": func(r *cdcRefresher) error { return r.refreshTable(protocol.HintEvent{Table: protocol.TableHosts}) },
		"events again": func(r *cdcRefresher) error {
			r.enqueue(protocol.HintEvent{Table: protocol.TableThreads, HostIsBack: true})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			var online atomic.Bool
			hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
				status, failed := protocol.HostStatusOnline, []string(nil)
				if !online.Load() {
					status, failed = protocol.HostStatusOffline, []string{"box"}
				}
				switch method {
				case protocol.MethodRequestList:
					if n > 1 { // Of one thread, it says nothing of hosts.
						failed = nil
					}
					return protocol.RequestListResult{FailedHostIDs: failed}, nil
				case protocol.MethodHostList:
					return protocol.HostListResult{Hosts: []protocol.Host{{ID: "box", Enabled: true, Kind: protocol.HostKindMachine, Status: status}}}, nil
				}
				return nil, nil
			})
			b, st, ui := hub.dial(t)
			f := newFakePhone(true, true)
			f.n.st, f.n.dispatch = st, func(fn func()) { b.dispatchUI(st, fn) }
			b.setPhoneNotifier(f.n)
			id := f.n.link("th")
			ui.run(func() { f.n.open = map[string]string{id: "th/1"} })
			if err := b.Hydrate(t.Context(), st); err != nil {
				t.Fatal(err)
			}
			r := newCDCRefresher(t.Context(), b, st)
			defer r.stop()
			// A list of the thread alone doesn't tell.
			if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Scopes: protocol.HintScopes{ThreadID: "th"}}); err != nil {
				t.Fatal(err)
			}
			ui.eventually(t, "the thread's list", func() bool { return st.ActiveRequests["th"] != nil })
			ui.run(func() {
				if f.n.posted != nil {
					t.Error("removed what may still be open")
				}
			})
			if name == "still pending here" { // Its thread was deleted elsewhere.
				ui.run(func() {
					st.ReconcileRuntimeRequests("th", []protocol.RuntimeRequest{{ID: "1", ThreadID: "th", Status: protocol.RequestStatusPending}}, false)
				})
			}
			online.Store(true)
			if err := back(r); err != nil {
				t.Fatal(err)
			}
			ui.eventually(t, "the removal", func() bool { return len(f.notes) == 1 && len(f.n.open) == 0 })
			if got := <-f.notes; got != (phoneNote{id: id}) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestRequestText(t *testing.T) {
	const permission = protocol.RequestKindPermission
	ask := []protocol.ClarifyQuestion{{Prompt: "Which version?"}}
	for want, req := range map[string]protocol.RuntimeRequest{
		"Allow Bash: Build":          {Title: "Allow Bash", Description: "Build"},
		"Version: Which version?":    {Title: "Version", Questions: ask},
		"Which version?":             {Questions: ask},
		"Allow Bash":                 {Title: "Allow Bash"},
		"Same":                       {Title: "Same", Description: "Same"},
		"Open the thread to answer.": {},

		// A permission or a request for secrets says no more than its kind.
		"Allow command execution":     {Kind: permission, Title: "Allow command execution", Command: "cat .env"},
		"Permission requested":        {Kind: permission, Title: "rm x", Description: `[{"content":"x"}]`, RawInput: true},
		"Permission requested: Look":  {Kind: permission, Title: "`cat  .env`", Description: "Look", Command: "cat .env"},
		"Allow execute":               {Kind: permission, Title: "Allow execute", Description: "curl -H 'Auth…", Command: "curl -H 'Authorization: x' example.com"},
		"Allow run":                   {Kind: permission, Title: "Allow run", Description: "curl -H  'Auth...", Command: "curl -H 'Authorization: x' example.com"},
		"Send a message to A?":        {Kind: permission, Title: "Send a message to A?", Description: "The message", ToolName: protocol.ToolCrossThreadSend},
		"Allow Bash: Read the config": {Kind: permission, Title: "Allow Bash", Description: "Read the config", Command: "cat .env"},
		"Credentials requested":       {Kind: protocol.RequestKindEnvRequest, Title: "Credentials requested", Questions: ask, EnvFields: []protocol.EnvRequestField{{Key: "KEY"}}},
	} {
		if got := requestText(req); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestPhoneNotificationOpensItsThread(t *testing.T) {
	f := newFakePhone(true, true)
	st, sh := f.n.st, f.n.sh
	f.n.tell("th", "", "T", "Finished")
	id := (<-f.notes).id
	if applyMobileDeepLink(id, st, sh); sh.ActiveThreadID != "th" {
		t.Fatalf("%s opened %q", id, sh.ActiveThreadID)
	}
	st.ActiveHub.ID = "hub-2"
	if applyMobileDeepLink(id, st, sh); sh.ActiveThreadID != "" || sh.ActiveTab != mobile.TabMore || sh.Page != (mobile.PageRef{Key: "settings/devices"}) || len(st.Toasts) != 1 {
		t.Fatalf("on another hub: thread %q, tab %d, toasts %+v", sh.ActiveThreadID, sh.ActiveTab, st.Toasts)
	}
}

func TestPhoneNotificationGroup(t *testing.T) {
	question := notice.PushLink("th", "hub-1", true)
	run := notice.PushLink("th", "hub-1", false)
	for _, tc := range []struct {
		name   string
		links  []string
		thread string
	}{
		{"same thread", []string{question, run, notice.ThreadLink("th", "hub-1")}, "th"},
		{"other thread", []string{question, notice.PushLink("two", "hub-1", false)}, ""},
		{"other hub", []string{run, notice.PushLink("th", "hub-2", false)}, ""},
		{"one remaining", []string{run}, "th"},
		{"last one dismissed", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePhone(true, true)
			st, sh := f.n.st, f.n.sh
			sh.OpenThreadAt(st, "old", "")
			data, _ := json.Marshal(tc.links)
			link := phoneNotificationLink("nova.threads:" + string(data))
			if !applyMobileDeepLink(link, st, sh) || sh.ActiveThreadID != tc.thread || tc.thread == "" && sh.ActiveTab != mobile.TabInbox {
				t.Errorf("%s opened thread %q, tab %d", link, sh.ActiveThreadID, sh.ActiveTab)
			}
		})
	}
	if phoneNotificationLink(question) != question || phoneNotificationLink(phonePushTestLink) != phonePushTestLink {
		t.Error("changed an individual notification")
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
