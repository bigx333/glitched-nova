package mobile

import (
	"testing"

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
	sh.MessagesLoaded["th-1"] = true
	tt := newPhoneTester(st, sh)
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
	const queueLabel, steerLabel = "Queue: send after this turn", "Steer: send into the current turn"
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
			if _, ok := tt.Find("Send message"); ok {
				t.Fatal("there is nothing to send yet")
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
			buttons := []string{"Send message", "Stop run"}
			if tc.other != "" {
				buttons = []string{tc.otherLabel, "Send message", "Stop run"}
			} else {
				for _, l := range []string{queueLabel, steerLabel} {
					if _, ok := tt.Find(l); ok {
						t.Fatalf("a provider that can't steer must not offer %q", l)
					}
				}
			}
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
				tapByLabel(t, tt, tc.otherLabel)
				sent(2, "and the linter", tc.other)
			}
			tapByLabel(t, tt, "Stop run")
			if len(be.stopped) != 1 {
				t.Fatalf("Stop reached the hub %d times", len(be.stopped))
			}
		})
	}
}
