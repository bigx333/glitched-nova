package mobile

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// busyPhone is a narrow phone showing a thread whose agent works.
func busyPhone(t *testing.T, canSteer bool, setting string) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
	for i := range st.Providers {
		st.Providers[i].Capabilities.SteerInFlight = canSteer
	}
	st.Preferences.BusyDelivery = setting
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	return be, st, sh, tt
}

// A steer the hub queues instead moves from the chat to the queue at once.
func TestPhoneSteerThatMustWait(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	be.sendRes = &protocol.MessageSendResult{Queued: &protocol.QueuedMessage{ID: "q-1", ThreadID: "th-1", Text: "also run the tests"}}
	sh.DraftText = "also run the tests"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	if q := st.QueuedMessages["th-1"]; len(q) != 1 || q[0].ID != "q-1" || len(st.ActiveMessages["th-1"]) != 0 {
		t.Fatalf("queued %+v, chat %+v", q, st.ActiveMessages["th-1"])
	}
}

func TestPhoneSendsWhileTheAgentWorks(t *testing.T) {
	const queueLabel, steerLabel = "Queue the message, Send it after this turn", "Steer the agent, Send it into the current turn"
	for _, tc := range []struct {
		name, setting string
		canSteer      bool
		send, other   string // deliveries
		otherLabel    string
	}{
		{"steer", "", true, "auto", "queue", queueLabel},
		{"queue", "queue", true, "queue", "auto", steerLabel},
		{"provider can't steer", "", false, "queue", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, st, sh, tt := busyPhone(t, tc.canSteer, tc.setting)
			if n := len(sendButtons(tt)); n != 0 {
				t.Fatalf("%d Send buttons with nothing to send", n)
			}
			compose := func(text string) {
				t.Helper()
				sh.DraftText = text
				sh.Sync()
				tt.Frame()
				tt.Frame()
			}
			sent := func(n int, text, delivery string) {
				t.Helper()
				if len(be.sent) != n || be.sent[n-1].Text != text || be.sent[n-1].Delivery != delivery {
					t.Fatalf("sent %+v, want %d with %q as %q", be.sent, n, text, delivery)
				}
				inChat, queued := false, false
				for _, m := range st.ActiveMessages["th-1"] {
					inChat = inChat || m.Text == text
				}
				for _, q := range st.QueuedMessages["th-1"] {
					queued = queued || q.Text == text
				}
				if queued != (delivery == "queue") || inChat == queued {
					t.Fatalf("%q as %q: in the chat %v, queued %v", text, delivery, inChat, queued)
				}
				if !tt.HasText(text) {
					t.Fatalf("%q isn't shown; texts=%q", text, tt.Texts())
				}
				if sh.DraftText != "" || st.Preferences.BusyDelivery != tc.setting {
					t.Fatalf("draft %q, setting %q", sh.DraftText, st.Preferences.BusyDelivery)
				}
			}

			compose("also run the tests")
			if n := len(sendButtons(tt)); n != 1 {
				t.Fatalf("%d Send buttons", n)
			}
			if _, ok := tt.Find("Stop run"); ok {
				t.Fatal("Stop is beside Send")
			}
			hint := map[string]string{"queue": "Hold to queue the message instead, or to stop the run", "auto": "Hold to steer the agent instead, or to stop the run", "": "Hold to stop the run"}[tc.other]
			if b, _ := tt.AccessNamed("Send message"); b.Description != hint {
				t.Fatalf("Send is described as %q, want %q", b.Description, hint)
			}
			buttons := []string{"Attach photos or files", "Send message"}
			right := float32(0)
			for _, name := range buttons {
				r := findRect(t, tt, name)
				if r.W < HitMin || r.H < HitMin || r.X < right || r.X+r.W > 320 || r.Y+r.H > 640 {
					t.Fatalf("%s at %+v is small, clipped, or overlaps what ends at %v", name, r, right)
				}
				right = r.X + r.W
			}

			tapByLabel(t, tt, "Send message")
			sent(1, "also run the tests", tc.send)
			if tc.other != "" {
				compose("and the linter")
				holdByLabel(t, tt, "Send message")
				if len(be.sent) != 1 {
					t.Fatal("holding Send sent the message")
				}
				if r := findRect(t, tt, tc.otherLabel); r.H < HitMin || r.X < 0 || r.X+r.W > 320 || r.Y+r.H > 640-34 {
					t.Fatalf("%s at %+v is small or clipped", tc.otherLabel, r)
				}
				tapByLabel(t, tt, tc.otherLabel)
				sent(2, "and the linter", tc.other)
				advanceFrames(tt, time.Second)
				if _, ok := tt.Find(tc.otherLabel); ok {
					t.Fatal("the sheet is still there")
				}
			} else {
				compose("and the linter")
				r := findRect(t, tt, "Send message")
				at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
				tt.FingerDown(at)
				advanceFrames(tt, 200*time.Millisecond)
				tt.FingerMove(ui.Point{X: at.X, Y: at.Y - 200})
				tt.Frame()
				tt.FingerUp(ui.Point{X: at.X, Y: at.Y - 200})
				tt.Frame()
				if len(be.sent) != 1 {
					t.Fatal("a finger that slid off Send sent the message")
				}
				tapByLabel(t, tt, "Send message")
				sent(2, "and the linter", tc.send)
			}
			advanceFrames(tt, time.Second)
			tapByLabel(t, tt, "Stop run")
			if len(be.stopped) != 1 {
				t.Fatalf("Stop reached the hub %d times", len(be.stopped))
			}
		})
	}
}

// sendButtons are the buttons on screen that would send the draft.
func sendButtons(tt *ui.Tester) []ui.AccessInfo {
	return slices.DeleteFunc(tt.AccessAll(), func(a ui.AccessInfo) bool {
		return a.Role != ui.RoleButton || !strings.HasPrefix(a.Name, "Send") && !strings.HasPrefix(a.Name, "Queue") && !strings.HasPrefix(a.Name, "Steer")
	})
}

// holdByLabel holds what is labeled label for a second.
func holdByLabel(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	r := findRect(t, tt, label)
	at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.FingerDown(at)
	advanceFrames(tt, time.Second)
	tt.FingerUp(at)
	advanceFrames(tt, time.Second)
}

// The agent starts and stops while the user types: the text box, the chips,
// Attach and the round button stay where they are.
func TestPhoneComposerStaysPutAsTheAgentStartsAndStops(t *testing.T) {
	const accessChip = "Access Supervised"
	_, st, sh, tt := busyPhone(t, true, "")
	set := func(working bool, draft string) map[string]ui.Rect {
		t.Helper()
		changeChat(st, tt, func() {
			st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
			if working {
				st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
			}
			sh.DraftText = draft
			sh.Sync()
		})
		action, other := "Send message", "Stop run"
		if working && draft == "" {
			action, other = other, action
		}
		if _, ok := tt.Find(other); ok || sh.DraftText != draft {
			t.Fatalf("working %v, draft %q: %s shows %v", working, sh.DraftText, other, ok)
		}
		out := map[string]ui.Rect{"action": findRect(t, tt, action)}
		for _, l := range []string{"Message", "Attach photos or files", accessChip} {
			out[l] = findRect(t, tt, l)
		}
		return out
	}
	set(true, "")
	if chip, attach := findRect(t, tt, accessChip), findRect(t, tt, "Attach photos or files"); chip.X+chip.W > attach.X+1 {
		t.Fatalf("the last chip is at %+v, want it clear of Attach at %+v", chip, attach)
	}
	want := set(false, "")
	for _, draft := range []string{"", "also run"} {
		for _, working := range []bool{true, false} {
			if got := set(working, draft); !maps.Equal(got, want) {
				t.Errorf("working %v, draft %q: %+v, want %+v", working, draft, got, want)
			}
		}
	}
}

// A second tap on Send, once the draft is gone, must not stop the agent.
func TestPhoneDoubleTapOnSendDoesNotStop(t *testing.T) {
	be, _, sh, tt := busyPhone(t, true, "")
	sh.DraftText = "also run the tests"
	sh.Sync()
	tt.Frame()
	r := findRect(t, tt, "Send message")
	tapRect(tt, r)
	if stop := findRect(t, tt, "Stop run"); stop != r {
		t.Fatalf("Stop is at %+v, Send was at %+v", stop, r)
	}
	tapRect(tt, r)
	// Another one comes down at once, and lifts when Stop works.
	at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.FingerDown(at)
	advanceFrames(tt, 2*time.Second)
	tt.FingerUp(at)
	tt.Frame()
	if len(be.sent) != 1 || len(be.stopped) != 0 {
		t.Fatalf("sent %d, stopped %d", len(be.sent), len(be.stopped))
	}
	tapRect(tt, r)
	if len(be.stopped) != 1 {
		t.Fatalf("a tap on Stop stopped %d", len(be.stopped))
	}
}

// Stop becomes Send while a finger is on it: the tap does nothing. The next
// press without a finger, here a key, counts also after one that slid off.
func TestPhoneStopThatBecomesSendUnderTheFinger(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	advanceFrames(tt, time.Second)
	r := findRect(t, tt, "Stop run")
	at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	draft := func(text string) {
		changeChat(st, tt, func() {
			sh.DraftText = text
			sh.Sync()
		})
	}
	tt.FingerDown(at)
	tt.Frame()
	draft("also run the tests")
	tt.FingerUp(at)
	tt.Frame()
	if len(be.sent) != 0 || len(be.stopped) != 0 {
		t.Fatalf("sent %d, stopped %d", len(be.sent), len(be.stopped))
	}

	draft("")
	advanceFrames(tt, time.Second)
	tt.FingerDown(at)
	tt.Frame()
	off := ui.Point{X: at.X, Y: at.Y - 200}
	tt.FingerMove(off)
	tt.FingerUp(off)
	tt.Frame()
	draft("also run the tests")
	if err := tt.Focus("Send message"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(be.sent) != 1 || len(be.stopped) != 0 {
		t.Fatalf("sent %d, stopped %d", len(be.sent), len(be.stopped))
	}
}

// With something typed, Stop is in the sheet that holding Send opens.
func TestPhoneStopsWithADraft(t *testing.T) {
	for _, canSteer := range []bool{true, false} {
		be, _, sh, tt := busyPhone(t, canSteer, "")
		sh.DraftText = "also run the tests"
		sh.Sync()
		tt.Frame()
		holdByLabel(t, tt, "Send message")
		if r := findRect(t, tt, "Stop run"); r.H < HitMin || r.X < 0 || r.X+r.W > 320 || r.Y+r.H > 640-34 {
			t.Errorf("Stop at %+v is small or clipped", r)
		}
		tapByLabel(t, tt, "Stop run")
		if len(be.stopped) != 1 || len(be.sent) != 0 || sh.DraftText != "also run the tests" {
			t.Errorf("steer %v: stopped %d, sent %d, draft %q", canSteer, len(be.stopped), len(be.sent), sh.DraftText)
		}
	}
}

// The agent may be done before the user picks from the sheet.
func TestPhoneOtherWayAfterTheAgentIsDone(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	sh.DraftText = "also run the tests"
	sh.Sync()
	tt.Frame()
	holdByLabel(t, tt, "Send message")
	changeChat(st, tt, func() { st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, "" })
	tapByLabel(t, tt, "Queue the message, Send it after this turn")
	if len(be.sent) != 1 || be.sent[0].Delivery != "auto" || len(st.QueuedMessages["th-1"]) != 0 {
		t.Fatalf("sent %+v, queued %+v", be.sent, st.QueuedMessages["th-1"])
	}
}

// The agent finishes while a finger is on Send: the sheet opens all the same.
func TestPhoneAgentFinishesWhileSendIsHeld(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	sh.DraftText = "also run the tests"
	sh.Sync()
	tt.Frame()
	r := findRect(t, tt, "Send message")
	at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.FingerDown(at)
	advanceFrames(tt, 200*time.Millisecond)
	changeChat(st, tt, func() { st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, "" })
	advanceFrames(tt, time.Second)
	tt.FingerUp(at)
	advanceFrames(tt, time.Second)
	if len(be.sent) != 0 {
		t.Fatalf("sent %+v before the user chose", be.sent)
	}
	tapByLabel(t, tt, "Queue the message, Send it after this turn")
	if len(be.sent) != 1 || sh.DraftText != "" {
		t.Fatalf("sent %+v, draft %q", be.sent, sh.DraftText)
	}
}

func TestPhoneLowerAccessWithDraft(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	sh.DraftText = "check"
	sh.Sync()
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
		th.PermissionMode, th.LivePermissionMode = protocol.PermissionSupervised, protocol.PermissionFullAccess
	})
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Lower access starts next turn.") {
		t.Fatalf("no warning: %q", tt.Texts())
	}
	if r := findRect(t, tt, "Stop"); r.X < 0 || r.X+r.W > 320 || r.Y+r.H > 640 {
		t.Fatalf("Stop clipped at %+v", r)
	}
	tapByLabel(t, tt, "Stop")
	if !slices.Equal(be.stopped, []string{"th-1"}) {
		t.Fatalf("stopped %v", be.stopped)
	}
}

func TestPhoneCanSteerAtRunStart(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	changeChat(st, tt, func() {
		th := &st.Threads[0]
		th.PermissionMode = protocol.PermissionSupervised
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRunStart, ThreadID: "th-1", RunID: "run-2",
			RunStart: &protocol.RunStartDelta{RunID: "run-2", ProviderID: th.ProviderID, LivePermissionMode: protocol.PermissionSupervised},
		}})
	})
	sh.DraftText = "one more thing"
	sh.Sync()
	tt.Frame()
	if th := st.Threads[0]; th.LivePermissionMode != protocol.PermissionSupervised || st.AccessNotice(th.ID) != "" || !st.CanSteer(th.ID, th.ProviderID, th.HostID) {
		t.Fatalf("at run start: live %q, notice %q", th.LivePermissionMode, st.AccessNotice(th.ID))
	}
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || be.sent[0].Delivery != "auto" {
		t.Fatalf("sent %+v", be.sent)
	}
}
