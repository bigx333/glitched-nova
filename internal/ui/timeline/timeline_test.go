package timeline_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

const chat = "t"

var start = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

// at is n minutes after the start.
func at(n int) time.Time { return start.Add(time.Duration(n) * time.Minute) }

func message(n int, run string) protocol.Message {
	return protocol.Message{ID: fmt.Sprintf("m%d", n), ThreadID: chat, RunID: run, Role: protocol.RoleAssistant, Status: "complete", Text: "reply", CreatedAt: at(n)}
}

// call is a finished tool call of message n.
func call(n int, run string) protocol.TurnItem {
	return protocol.TurnItem{ID: fmt.Sprintf("c%d", n), ThreadID: chat, RunID: run, MessageID: fmt.Sprintf("m%d", n), Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, CreatedAt: at(n).Add(time.Second)}
}

// rows are the chat's rows: a message by its ID, calls as [c1 c2].
func rows(st *state.AppState) string {
	th, _ := st.FindThread(chat)
	var out []string
	for _, e := range timeline.Build(st, chat, th) {
		switch {
		case e.MessageIdx >= 0:
			out = append(out, st.MessagesFor(chat)[e.MessageIdx].ID)
		case len(e.Items) > 0:
			ids := make([]string, len(e.Items))
			for i, it := range e.Items {
				ids[i] = it.ID
			}
			out = append(out, "["+strings.Join(ids, " ")+"]")
		}
	}
	return strings.Join(out, " ")
}

func TestCallsWithoutTheirMessage(t *testing.T) {
	running := func(it protocol.TurnItem) protocol.TurnItem { it.Phase = protocol.TurnPhaseRunning; return it }
	for _, tc := range []struct {
		name     string
		active   string // the thread's active run
		messages []protocol.Message
		items    []protocol.TurnItem
		want     string
	}{
		{"of messages missing in between", "", []protocol.Message{message(1, "r1"), message(5, "r5"), message(6, "r6")},
			[]protocol.TurnItem{call(1, "r1"), call(2, "r2"), call(3, "r3"), call(6, "r6")}, "[c1] m1 [c2 c3] m5 [c6] m6"},
		{"from before the messages", "", []protocol.Message{message(5, "r5"), message(6, "r6")},
			[]protocol.TurnItem{call(2, "r2")}, "m5 m6"},
		{"from before the messages, of the same long run", "", []protocol.Message{message(5, "r"), message(6, "r")},
			[]protocol.TurnItem{call(2, "r"), call(3, "r"), call(6, "r")}, "m5 [c6] m6"},
		{"from before the messages, of the run that goes on", "r", []protocol.Message{message(5, "r"), message(6, "r")},
			[]protocol.TurnItem{call(2, "r"), call(3, "r")}, "m5 m6"},
		{"of a message to come in the run", "r", []protocol.Message{message(5, "r")},
			[]protocol.TurnItem{call(5, "r"), call(6, "r"), running(call(7, "r"))}, "[c5] m5 [c6 c7]"},
		{"of a run whose first message is to come", "r2", []protocol.Message{message(5, "r1")},
			[]protocol.TurnItem{call(6, "r2"), running(call(7, "r2"))}, "m5 [c6 c7]"},
		{"of a run that has just ended", "", []protocol.Message{message(5, "r1")},
			[]protocol.TurnItem{call(6, "r2")}, "m5 [c6]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			st.Threads = []protocol.Thread{{ID: chat, ActiveRunID: tc.active}}
			st.ActiveMessages[chat], st.ActiveTurnItems[chat] = tc.messages, tc.items
			if got := rows(st); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A chat that is opened after many messages came has the ones from before in
// the app's cache. The hub's latest page doesn't reach back to them.
func TestCatchingUpWithALongChat(t *testing.T) {
	var messages []protocol.Message
	var items []protocol.TurnItem
	for n := range 12 {
		run := fmt.Sprintf("r%d", n)
		messages, items = append(messages, message(n, run)), append(items, call(n, run))
	}
	page := func(from, to int) protocol.MessageListResult {
		return protocol.MessageListResult{Messages: slices.Clone(messages[from:to]), TurnItems: items[:to], HasMore: from > 0}
	}
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: chat}}
	st.ApplyMessageList(chat, page(0, 3))
	st.ApplyMessageList(chat, page(7, 11))
	st.ApplyMessageList(chat, page(8, 12)) // one more message came
	if got, want := rows(st), "[c7] m7 [c8] m8 [c9] m9 [c10] m10 [c11] m11"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if !st.HasEarlierMessages(chat) {
		t.Error("nothing says that there are earlier messages")
	}
	st.MergeOlderMessages(chat, messages[3:7])
	st.MergeOlderMessages(chat, messages[:3])
	if got := rows(st); strings.Count(got, "m") != 12 || !strings.HasSuffix(got, "[c11] m11") || strings.Contains(got, " c") {
		t.Errorf("with the earlier messages: %s", got)
	}
	if st.HasEarlierMessages(chat) {
		t.Error("there are still earlier messages")
	}
}
