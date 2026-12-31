package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type stopHub struct {
	state.BaseBackend
	stops int
	sent  []string
}

func (h *stopHub) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	h.sent = append(h.sent, p.Text)
	return protocol.MessageSendResult{}, nil
}

func (h *stopHub) StopThread(context.Context, protocol.ThreadStopParams) error {
	h.stops++
	return nil
}

// wantAction checks which of the two the round button is.
func wantAction(t *testing.T, tt *ui.Tester, after, want string) ui.AccessInfo {
	t.Helper()
	tt.Frame()
	other := map[string]string{"Stop": "Send", "Send": "Stop"}[want]
	b, ok := tt.AccessByRole(ui.RoleButton, want)
	if _, both := tt.AccessByRole(ui.RoleButton, other); !ok || both {
		t.Fatalf("%s: %s is there %v, %s %v; %q", after, want, ok, other, both, tt.Texts())
	}
	return b
}

// While the agent works the button is Stop, and Send as soon as something is
// typed or pasted.
func TestStopTurnsToSendWhileTyping(t *testing.T) {
	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindThread, protocol.ThreadKindCaptain} {
		t.Run(string(kind), func(t *testing.T) {
			hub := &stopHub{}
			st := state.NewAppState(hub)
			st.Sound.SetMuted(true)
			th := protocol.Thread{ID: "th", Title: "Deploy", Kind: kind, Status: protocol.ThreadStatusWorking, ActiveRunID: "r", LivePermissionMode: protocol.PermissionSupervised}
			st.UpsertThread(th)
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, s.Color{})
				ChatView(st, "th")
			}, 900, 700)
			t.Cleanup(tt.Close)
			wantAction(t, tt, "nothing typed", "Stop")
			if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
				t.Fatal(err)
			}
			tt.Type(" ")
			wantAction(t, tt, "a space", "Stop")
			tt.Type("a")
			if b := wantAction(t, tt, "a letter", "Send"); b.Disabled {
				t.Error("Send is off")
			}
			tt.Key(0, ui.KeyBackspace)
			wantAction(t, tt, "it deleted", "Stop")
			tt.Type("/")
			wantAction(t, tt, "a slash", "Send")
			tt.Key(0, ui.KeyBackspace)
			tt.Key(0, ui.KeyBackspace)
			tt.SetClipboard("and the linter")
			tt.Key(ui.Cmd, ui.KeyV)
			wantAction(t, tt, "a paste", "Send")

			// The agent can be stopped with a draft, which stays.
			tt.Key(ui.Cmd, ui.KeyPeriod)
			if hub.stops != 1 || !strings.Contains(fmt.Sprint(tt.AccessAll()), "and the linter") {
				t.Fatalf("%d stops with a draft; %q", hub.stops, tt.Texts())
			}
			st.UpsertThread(th)
			st.Touch(state.DomainThreads)

			// Send clears the draft. The second click of a double click hits
			// the Stop in its place, which takes it only later.
			wantAction(t, tt, "it works on", "Send")
			if err := tt.Click("Send"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(hub.sent, []string{"and the linter"}) {
				t.Fatalf("sent %q", hub.sent)
			}
			wantAction(t, tt, "it is sent", "Stop")
			noStop := func() {
				t.Helper()
				if err := tt.Click("Stop"); err != nil || hub.stops != 1 {
					t.Fatalf("%v; %d stops right after Send", err, hub.stops)
				}
			}
			noStop()
			// Another Send starts the time again.
			tt.Advance(400 * time.Millisecond)
			if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
				t.Fatal(err)
			}
			tt.Type("b")
			tt.Frame()
			if err := tt.Click("Send"); err != nil || len(hub.sent) != 2 {
				t.Fatalf("%v, sent %q", err, hub.sent)
			}
			tt.Frame()
			tt.Advance(500 * time.Millisecond)
			noStop()
			tt.Advance(300 * time.Millisecond)
			if err := tt.Click("Stop"); err != nil || hub.stops != 2 {
				t.Fatalf("%v, %d stops", err, hub.stops)
			}
		})
	}
}

// Attachments, linked threads, an upload and a draft given back count too.
func TestStopTurnsToSendForWhatIsAttached(t *testing.T) {
	_, cs, tt, sent := composerOptsFixture(t, func(o *composerOptions) {
		o.IsHome, o.ThreadID, o.SubmitLabel, o.IsRunning, o.OnStop = false, "th", "Send", true, func() {}
	})
	wantAction(t, tt, "nothing", "Stop")
	cs.uploads.Peek().Pending.Set(1)
	if b := wantAction(t, tt, "an upload", "Send"); b.Disabled {
		t.Error("Send is off during the upload")
	}
	cs.waitToSend("", "")
	if b := wantAction(t, tt, "sent during the upload", "Send"); !b.Disabled {
		t.Error("Send is on while the message waits")
	}
	cs.waitToSend("", "queue")
	if cs.uploads.Peek().Delivery != "" {
		t.Error("sent again, it goes another way")
	}
	cs.uploads.Peek().Cancel()
	cs.uploads.Peek().Pending.Set(0)
	wantAction(t, tt, "the upload is gone", "Stop")
	cs.Attachments.Set([]composerAttachment{{ID: "a", Filename: "a.txt"}})
	wantAction(t, tt, "a file", "Send")
	cs.Attachments.Set(nil)
	wantAction(t, tt, "it removed", "Stop")
	cs.LinkedThreads.Set([]protocol.LinkedThreadRef{{ThreadID: "x", Title: "Other"}})
	wantAction(t, tt, "a linked thread", "Send")
	cs.LinkedThreads.Set(nil)
	wantAction(t, tt, "it removed", "Stop")
	cs.Draft.Set("from before")
	wantAction(t, tt, "a draft given back", "Send")
	if err := tt.Click("Send"); err != nil || !slices.Equal(*sent, []string{"from before"}) {
		t.Fatalf("%v, sent %q", err, *sent)
	}
}

func TestLowerAccessLeavesStopBesideTheDraft(t *testing.T) {
	hub := &stopHub{}
	st := state.NewAppState(hub)
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Deploy", Status: protocol.ThreadStatusWorking, ActiveRunID: "r",
		PermissionMode: protocol.PermissionSupervised, LivePermissionMode: protocol.PermissionFullAccess})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
		t.Fatal(err)
	}
	tt.Type("check")
	tt.Frame()
	if !tt.HasText("Lower access starts next turn.") {
		t.Fatalf("no warning: %q", tt.Texts())
	}
	if err := tt.Click("Stop"); err != nil || hub.stops != 1 {
		t.Fatalf("Stop: %v, %d calls", err, hub.stops)
	}
	tt.Frame()
	if tt.HasText("Lower access starts next turn.") {
		t.Fatal("warning after Stop")
	}
}
