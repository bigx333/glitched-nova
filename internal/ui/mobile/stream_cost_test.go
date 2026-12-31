package mobile

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// streamingChat is a chat of n messages with a reply that streams in after a
// prompt sent from here. part brings some more of it and draws a frame.
func streamingChat(t testing.TB, n int) (st *state.AppState, tt *ui.Tester, part func(text string)) {
	st = seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Long", ProjectID: "proj-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "live"})
	var msgs []protocol.Message
	var items []protocol.TurnItem
	at := time.Now().Add(-100 * time.Hour)
	for i := range n {
		role, text, run := protocol.RoleUser, fmt.Sprintf("Question %d", i), ""
		at = at.Add(time.Minute)
		if i%2 == 1 {
			run = fmt.Sprint("r", i)
			role, text = protocol.RoleAssistant, fmt.Sprintf("Answer %d.%s", i, strings.Repeat("\n\nMore words that wrap where the window is narrow, as they are many.", 5))
			for k := range 2 {
				items = append(items, protocol.TurnItem{ID: fmt.Sprintf("i%d-%d", i, k), ThreadID: "t", RunID: run, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "Run", InputSummary: "go test", CreatedAt: at, UpdatedAt: at})
			}
		}
		msgs = append(msgs, protocol.Message{ID: fmt.Sprintf("m%05d", i), ThreadID: "t", RunID: run, Role: role, Status: "complete", Text: text, CreatedAt: at})
	}
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	messagesLoaded(st, sh, "t")
	sh.openThread(st, "t")
	tt = ui.NewTester(func() { RootView(st, sh) }, 390, 844)
	t.Cleanup(tt.Close)
	settle := func() {
		for range 60 {
			tt.Advance(16 * time.Millisecond)
		}
	}
	settle()
	st.Dispatch(func() {
		st.ActiveMessages["t"], st.ActiveTurnItems["t"] = msgs, items
		st.PostMessage(protocol.MessageSendParams{ThreadID: "t", Text: "Go on"}, nil, false, true)
		st.Touch(state.DomainMessages, state.DomainData)
	})
	settle()
	part = func(text string) {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			ThreadID: "t", RunID: "live", Kind: protocol.DeltaTextDelta, Timestamp: time.Now(), Text: &protocol.TextDelta{MessageID: "live", Delta: text},
		}})
		tt.Advance(16 * time.Millisecond)
	}
	part("The reply")
	settle()
	if len(st.ActiveMessages["t"]) != n+2 || len(st.ActiveTurnItems["t"]) != len(items) || st.PromptSentHere("t") == "" {
		t.Fatalf("%d messages, %d calls, prompt %q", len(st.ActiveMessages["t"]), len(st.ActiveTurnItems["t"]), st.PromptSentHere("t"))
	}
	return st, tt, part
}

// One more part of a reply is as much work in a long chat as in a short one.
func TestPhoneAPartOfAReplyCostsTheSameInALongChat(t *testing.T) {
	work := func(n int) float64 {
		_, _, part := streamingChat(t, n)
		return testing.AllocsPerRun(20, func() { part("w ") })
	}
	if short, long := work(100), work(1000); long > short*1.3 {
		t.Errorf("a part of a reply takes %.0f allocations after 100 messages and %.0f after 1000", short, long)
	}
}

func BenchmarkStreamedPart(b *testing.B) {
	for _, n := range []int{300, 3000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			_, _, part := streamingChat(b, n)
			b.ReportAllocs()
			for b.Loop() {
				part("w ")
			}
		})
	}
}

func TestPhoneContentsNameTheReplyThatStreamsIn(t *testing.T) {
	st, tt, part := streamingChat(t, 10)
	openChatContents(t, tt)
	tapByLabel(t, tt, "Agent messages")
	advanceFrames(tt, 400*time.Millisecond)
	for _, more := range []string{"", " goes", " on"} {
		part(more)
		advanceFrames(tt, 100*time.Millisecond)
		want := st.ActiveMessages["t"][11].Text
		if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return s == want }) {
			t.Errorf("the contents have no %q; texts=%q", want, tt.Texts())
		}
	}
}
