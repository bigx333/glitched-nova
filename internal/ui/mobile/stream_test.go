package mobile

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// streamChat sends the last prompt through the composer so layout reserves
// room for its reply, just as it does while reading the agent's answer.
func streamChat(tb testing.TB, app string, n int) (*state.AppState, *ui.Tester) {
	tb.Helper()
	st := kindsState(time.Now())
	msgs := make([]protocol.Message, n-2)
	for i := range msgs {
		m := &msgs[i]
		m.ID, m.ThreadID, m.Status = fmt.Sprint(i), kindsThread, "complete"
		m.Role, m.Text = user, "What changed?"
		if i%2 == 1 {
			m.Role, m.Text = agent, "Here's what changed."
		}
	}
	st.ActiveMessages[kindsThread] = msgs
	st.Backend = &mockMobileBackend{messages: map[string][]protocol.Message{kindsThread: msgs}}
	var tt *ui.Tester
	var sh *Shell
	if app == "phone" {
		sh = NewShell()
		sh.MachinesFetched, sh.HubsFetched = true, true
		messagesLoaded(st, sh, kindsThread)
		sh.openThread(st, kindsThread)
		tt = ui.NewTester(func() { RootView(st, sh) }, 390, 800)
	} else {
		tt = ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.ChatView(st, kindsThread)
		}, 920, 800)
	}
	tb.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	const prompt = "What changed?"
	if sh != nil {
		typeDraft(tt, sh, prompt)
		send, ok := tt.Find("Send message")
		if !ok {
			tb.Fatal("no send button")
		}
		tapRect(tt, send)
	} else {
		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			tb.Fatal(err)
		}
		tt.Type(prompt)
		tt.Key(0, ui.KeyEnter)
	}
	tt.Frame()
	if st.PromptSentHere(kindsThread) == "" {
		tb.Fatal("no prompt sent from this chat")
	}
	st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) {
		th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r"
	})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaTextDelta, ThreadID: kindsThread, RunID: "r",
		Text: &protocol.TextDelta{MessageID: "a", Delta: "Here's what changed."},
	}})
	tt.Frame()
	tt.Frame()
	if got := st.ActiveMessages[kindsThread]; len(got) != n || got[n-1].ID != "a" {
		tb.Fatalf("expected a reply after the prompt in %d messages, got %d", n, len(got))
	}
	return st, tt
}

// BenchmarkStreamingPiece measures a real text delta and the frame it draws.
// Bound the length of the reply so only the amount of history varies.
func BenchmarkStreamingPiece(b *testing.B) {
	for _, app := range []string{"desktop", "phone"} {
		for _, n := range []int{30, 3000} {
			b.Run(fmt.Sprintf("%s/%d", app, n), func(b *testing.B) {
				st, tt := streamChat(b, app, n)
				ev := protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
					Kind: protocol.DeltaTextDelta, ThreadID: kindsThread, RunID: "r",
					Text: &protocol.TextDelta{MessageID: "a", Delta: " more"},
				}}
				msg := &st.ActiveMessages[kindsThread][n-1]
				start := msg.Text
				b.ReportAllocs()
				for b.Loop() {
					if len(msg.Text) > 256 {
						msg.Text = start
					}
					st.ApplyRealtimeEvent(ev)
					tt.Frame()
				}
			})
		}
	}
}

func TestStreamingPiecesStayInOrder(t *testing.T) {
	for _, app := range []string{"desktop", "phone"} {
		t.Run(app, func(t *testing.T) {
			st, tt := streamChat(t, app, 2)
			apply := func(d protocol.DeltaEvent) {
				d.ThreadID, d.RunID = kindsThread, "r"
				st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
				advanceFrames(tt, 300*time.Millisecond)
			}
			after := len(st.ActiveMessages[kindsThread][1].Text)
			for _, piece := range []string{"Check", " again"} {
				apply(protocol.DeltaEvent{Kind: protocol.DeltaReasoningDelta, Reasoning: &protocol.ReasoningDelta{
					MessageID: "a", Delta: piece, Thought: &protocol.Thought{Text: after},
				}})
			}
			text := func(piece string) {
				apply(protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a", Delta: piece}})
			}
			text("All")
			text(" clear")
			inOrder(t, app, tt, "what changed.", "Thinking", "Check again", "All clear")

			// A steer can arrive before the last piece of the earlier message.
			addMessage(protocol.Message{ID: "steer", Role: user, Text: "One more thing"})(st, time.Now())
			st.TouchThreadMessages(kindsThread)
			tt.Frame()
			text(" now")
			inOrder(t, app, tt, "Check again", "All clear now", "One more thing")
		})
	}
}

func TestStreamingPhoneContents(t *testing.T) {
	st, tt := streamChat(t, "phone", 6)
	openChatContents(t, tt)
	press(t, tt, "Agent messages")
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaTextDelta, ThreadID: kindsThread, RunID: "r",
		Text: &protocol.TextDelta{MessageID: "a", Delta: " More."},
	}})
	advanceFrames(tt, 500*time.Millisecond)
	if timesShown(tt, "Here's what changed. More.") != 2 {
		t.Fatalf("expected the reply in the chat and its open contents, got %q", tt.Texts())
	}
}
