package timeline_test

import (
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
)

// turn draws the rows of a chat with one reply: "text", ~thought~, [calls],
// {files edited} and | for its end.
func turn(st *state.AppState) string {
	th, _ := st.FindThread(chat)
	var out []string
	for _, e := range timeline.Build(st, chat, th) {
		switch e.Kind {
		case timeline.KindAgentMessage:
			m := st.MessagesFor(chat)[e.MessageIdx]
			if s := e.Part.Text(m); s != "" {
				out = append(out, fmt.Sprintf("%q", s))
			}
			if e.Part.End {
				out = append(out, "|")
			}
		case timeline.KindThinking:
			out = append(out, "~"+e.Part.Thinking(st.MessagesFor(chat)[e.MessageIdx])+"~")
		case timeline.KindDiffCard:
			out = append(out, "{"+strings.Join(e.DiffPaths, " ")+"}")
		case timeline.KindActivityCluster:
			var ids []string
			for _, it := range e.Items {
				ids = append(ids, it.ID)
			}
			out = append(out, "["+strings.Join(ids, " ")+"]")
		}
	}
	return strings.Join(out, " ")
}

func TestTurnInTheOrderItHappened(t *testing.T) {
	at := func(id string, text, thought int) protocol.TurnItem {
		return protocol.TurnItem{ID: id, MessageID: "m1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Place: &protocol.Place{Text: text, Thought: thought}}
	}
	edit := func(it protocol.TurnItem, file string) protocol.TurnItem {
		it.Kind, it.TouchedPaths = protocol.TurnItemFileEdit, []string{file}
		return it
	}
	old := func(it protocol.TurnItem) protocol.TurnItem { it.Place = nil; return it }
	const text, thinking = "One.\n\nTwo.", "A.\n\nB.\n\nC."
	thoughts := []protocol.Thought{{At: 0, Text: 0}, {At: 2, Text: 4}}
	for _, tc := range []struct {
		name string
		msg  protocol.Message
		run  string // that goes on
		call []protocol.TurnItem
		want string
	}{
		{"text, call, text", protocol.Message{Text: text}, "", []protocol.TurnItem{at("a", 4, 0), at("b", 4, 0)}, `"One." [a b] "Two." |`},
		{"thoughts among texts and calls", protocol.Message{Text: text, Reasoning: thinking, Thoughts: thoughts}, "",
			[]protocol.TurnItem{at("a", 0, 2), at("b", 4, 6), at("c", 4, 10)}, `~A.~ [a] "One." ~B.~ [b] ~C.~ [c] "Two." |`},
		{"no place noted", protocol.Message{Text: text, Reasoning: thinking}, "", []protocol.TurnItem{old(at("a", 0, 0)), old(at("b", 0, 0))}, "[a b] ~A.\n\nB.\n\nC.~ \"One.\\n\\nTwo.\" |"},
		{"a call at the end", protocol.Message{Text: "One."}, "", []protocol.TurnItem{at("a", 4, 0)}, `"One." [a] |`},
		{"a call at the end of what is written so far", protocol.Message{Text: "One."}, "r", []protocol.TurnItem{at("a", 4, 0)}, `"One." [a]`},
		{"only calls", protocol.Message{}, "", []protocol.TurnItem{at("a", 0, 0)}, `[a]`},
		{"stopped after a call", protocol.Message{Status: "aborted"}, "", []protocol.TurnItem{at("a", 0, 0)}, `[a] |`},
		{"one card for the files", protocol.Message{Text: text}, "", []protocol.TurnItem{edit(at("a", 0, 0), "x"), edit(at("b", 4, 0), "y"), at("c", 10, 0)}, `[a] "One." [b] {x y} "Two." [c] |`},
		{"the text is still on its way", protocol.Message{Text: "On", Status: "streaming"}, "r", []protocol.TurnItem{at("a", 4, 0)}, `"On" [a]`},
		{"shorter than it was, as a secret is hidden", protocol.Message{Text: "é."}, "", []protocol.TurnItem{at("a", 1, 0), at("b", 40, 0)}, `[a] "é." [b] |`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.msg
			m.ID, m.ThreadID, m.RunID, m.Role = "m1", chat, "r", protocol.RoleAssistant
			if m.Status == "" {
				m.Status = "complete"
			}
			st := state.NewAppState(nil)
			st.Threads = []protocol.Thread{{ID: chat, ActiveRunID: tc.run}}
			st.ActiveMessages[chat], st.ActiveTurnItems[chat] = []protocol.Message{m}, tc.call
			if got := turn(st); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A place can be off by some bytes, as when a secret in the text was complete,
// and so hidden, only after the call. All of the text still shows once.
func TestTextShowsOnceWhereverItIsCut(t *testing.T) {
	const text = "Der Schlüssel ist [KEY]. Then more."
	for at := 0; at <= len(text)+20; at++ {
		st := state.NewAppState(nil)
		st.Threads = []protocol.Thread{{ID: chat}}
		st.ActiveMessages[chat] = []protocol.Message{{ID: "m1", ThreadID: chat, RunID: "r", Role: protocol.RoleAssistant, Status: "complete", Text: text}}
		st.ActiveTurnItems[chat] = []protocol.TurnItem{{ID: "a", MessageID: "m1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Place: &protocol.Place{Text: at}}}
		th, _ := st.FindThread(chat)
		shown, calls := "", 0
		for _, e := range timeline.Build(st, chat, th) {
			switch e.Kind {
			case timeline.KindAgentMessage:
				shown += e.Part.Text(st.MessagesFor(chat)[e.MessageIdx])
			case timeline.KindActivityCluster:
				calls += len(e.Items)
			}
		}
		if shown != text || calls != 1 {
			t.Errorf("cut at %d: %q with %d calls", at, shown, calls)
		}
	}
}

// A row keeps its key as the turn goes on, or it would be made again.
func TestRowsOfATurnKeepTheirKeys(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: chat, ActiveRunID: "r"}}
	send := func(d protocol.DeltaEvent) {
		d.ThreadID, d.RunID = chat, "r"
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	}
	n := func(n int) *int { return &n }
	var before []string
	for i, d := range []protocol.DeltaEvent{
		{Kind: protocol.DeltaReasoningDelta, Reasoning: &protocol.ReasoningDelta{MessageID: "m", Delta: "Hm.", Offset: n(0), Thought: &protocol.Thought{}}},
		{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "m", Delta: "One.", Offset: n(0)}},
		{Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{ItemID: "a", MessageID: "m", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, Place: &protocol.Place{Text: 4, Thought: 3}}},
		{Kind: protocol.DeltaReasoningDelta, Reasoning: &protocol.ReasoningDelta{MessageID: "m", Delta: "\n\nOh.", Offset: n(3), Thought: &protocol.Thought{At: 3, Text: 4}}},
		{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "m", Delta: "\n\nTwo.", Offset: n(4)}},
	} {
		send(d)
		var keys []string
		for _, e := range timeline.Build(st, chat, &st.Threads[0]) {
			if e.Kind != timeline.KindWaitingMarker {
				keys = append(keys, e.Key)
			}
		}
		if len(keys) != i+1 || strings.Join(keys[:i], " ") != strings.Join(before, " ") {
			t.Fatalf("step %d: rows %q after %q", i, keys, before)
		}
		before = keys
	}
	if got, want := turn(st), `~Hm.~ "One." [a] ~Oh.~ "Two." |`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestSubagentWorkIsUnderItsCall(t *testing.T) {
	task := protocol.TurnItem{ID: "task", MessageID: "m1", Kind: protocol.TurnItemSubagent, Phase: protocol.TurnPhaseDone, Place: &protocol.Place{Text: 4}}
	under := func(id, parent string, kind protocol.TurnItemKind) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ParentID: parent, MessageID: "m1", Kind: kind, Phase: protocol.TurnPhaseDone, OutputPreview: "x"}
	}
	items := []protocol.TurnItem{task, under("read", "task", protocol.TurnItemFileRead), under("said", "task", protocol.TurnItemSubagentText), under("inner", "task", protocol.TurnItemSubagent), under("deep", "inner", protocol.TurnItemCommand)}
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: chat}}
	m := message(1, "r")
	m.Text = "One.\n\nTwo."
	st.ActiveMessages[chat], st.ActiveTurnItems[chat] = []protocol.Message{m}, items
	if got, want := turn(st), `"One." [task] "Two." |`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if work := timeline.Work(items, "task"); len(work) != 3 || work[0].ID != "read" || work[2].ID != "inner" {
		t.Errorf("work %v", work)
	}
	// Without its call, a step shows once there is nothing more to load.
	st.ActiveTurnItems[chat] = items[1:]
	if got, want := turn(st), `[read inner] "One.`+`\n\nTwo." |`; got != want {
		t.Errorf("without the call: got %s, want %s", got, want)
	}
	st.NoteEarlierMessages(chat)
	if got := turn(st); strings.Contains(got, "read") {
		t.Errorf("the call may still load, but its work shows: %s", got)
	}
}
