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
	st.MergeOlderPage(chat, protocol.MessageListResult{Messages: messages[3:7], HasMore: true})
	st.MergeOlderPage(chat, protocol.MessageListResult{Messages: messages[:3]})
	if got := rows(st); strings.Count(got, "m") != 12 || !strings.HasSuffix(got, "[c11] m11") || strings.Contains(got, " c") {
		t.Errorf("with the earlier messages: %s", got)
	}
	if st.HasEarlierMessages(chat) {
		t.Error("there are still earlier messages")
	}
}

// The copy of a chat whose machine sleeps may miss messages. What it gives
// goes again once the machine is there, so that the missing ones can load.
func TestEarlierMessagesFromACopy(t *testing.T) {
	list := func(from, to int, cached bool) protocol.MessageListResult {
		res := protocol.MessageListResult{HasMore: from > 0, Cached: cached}
		for n := from; n < to; n++ {
			res.Messages = append(res.Messages, message(n, "r"))
		}
		return res
	}
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: chat}}
	st.ApplyMessageList(chat, list(8, 12, false))
	st.ApplyMessageList(chat, list(8, 12, true))
	st.MergeOlderPage(chat, list(1, 3, true))
	st.MergeOlderPage(chat, list(0, 1, true))
	st.ApplyMessageList(chat, list(8, 12, true))
	if got, want := rows(st), "m0 m1 m2 m8 m9 m10 m11"; got != want {
		t.Errorf("while the machine sleeps: %s, want %s", got, want)
	}
	st.ApplyMessageList(chat, list(9, 13, false))
	if got, want := rows(st), "m8 m9 m10 m11 m12"; got != want || !st.HasEarlierMessages(chat) {
		t.Errorf("once it is there: %s, want %s and earlier ones", got, want)
	}
	st.MergeOlderPage(chat, list(0, 8, false))
	st.ApplyMessageList(chat, list(9, 13, false))
	if got := len(st.MessagesFor(chat)); got != 13 || st.HasEarlierMessages(chat) {
		t.Errorf("%d messages after loading all, want 13 and no earlier ones", got)
	}

	// What the app itself had from before stays when the page joins it.
	st.ActiveMessages[chat] = nil
	st.ApplyMessageList(chat, list(8, 12, true))
	st.ApplyMessageList(chat, list(9, 13, false))
	if got, want := rows(st), "m8 m9 m10 m11 m12"; got != want {
		t.Errorf("after the app's own page: %s, want %s", got, want)
	}

	// The machine may have nothing new to tell.
	st.MergeOlderPage(chat, list(1, 3, true))
	same := list(9, 13, false)
	same.Unchanged = true
	if st.UpToDate(chat, same) {
		t.Error("an unchanged page leaves messages from a copy")
	}
	st.ApplyMessageList(chat, same)
	if got := len(st.MessagesFor(chat)); got != 5 || !st.HasEarlierMessages(chat) || !st.UpToDate(chat, same) {
		t.Errorf("%d messages after an unchanged page, want 5 and earlier ones", got)
	}
}

func TestRowsStayWhenCallsFinish(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: chat, ActiveRunID: "r"}}
	st.ActiveMessages[chat] = []protocol.Message{message(1, "r")}
	calls := []protocol.TurnItem{call(2, "r"), call(3, "r")}
	calls[0].Phase, calls[1].Phase, calls[1].MessageID = protocol.TurnPhaseRunning, protocol.TurnPhaseRunning, "m2"
	st.ActiveTurnItems[chat] = calls
	key := func() string { // of the calls, above what the agent does
		e := timeline.Build(st, chat, &st.Threads[0])
		return e[slices.IndexFunc(e, func(e timeline.Entry) bool { return e.Kind == timeline.KindActivityCluster })].Key
	}
	before := key()
	for _, step := range []func(){
		func() { calls[1].Phase = protocol.TurnPhaseDone },
		func() { calls[0].Phase = protocol.TurnPhaseDone },
		func() { st.Threads[0].ActiveRunID = "" },
	} {
		step()
		if got := rows(st); got != "m1 [c2 c3]" || key() != before {
			t.Errorf("got %s, key %s, was %s", got, key(), before)
		}
	}
}

// Messages of the same time stay in the hub's order when a page begins between
// them.
func TestPageThatBeginsBetweenMessagesOfOneTime(t *testing.T) {
	a, b, c := message(1, "r"), message(2, "r"), message(3, "r")
	b.CreatedAt = a.CreatedAt
	st := state.NewAppState(nil)
	page := protocol.MessageListResult{Messages: []protocol.Message{b, c}, HasMore: true}
	st.ApplyMessageList(chat, page)
	st.MergeOlderPage(chat, protocol.MessageListResult{Messages: []protocol.Message{a}})
	st.ApplyMessageList(chat, page)
	if got := rows(st); got != "m1 m2 m3" {
		t.Errorf("got %s", got)
	}
}

// Desktop and phone show a notice by its first line, which opens to the rest.
func TestNoticeRow(t *testing.T) {
	m := protocol.Message{ID: "n", Role: protocol.RoleSystem, Status: "complete", Text: "Full access is turned off\n\nThe settings say so.", Parts: []protocol.ContentPart{{Type: protocol.PartNotice}}}
	if timeline.MessageKind(m) != timeline.KindSummaryCard || timeline.SummaryTitle(m) != "Full access is turned off" || timeline.SummaryDetail(m) != "The settings say so." {
		t.Errorf("kind %d, %q, %q", timeline.MessageKind(m), timeline.SummaryTitle(m), timeline.SummaryDetail(m))
	}
}

func TestEarlierStepsAcrossPlaces(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveMessages[chat] = []protocol.Message{{ID: "m", RunID: "r", ThreadID: chat, Role: protocol.RoleAssistant, Text: "one two", CreatedAt: start}}
	call := func(id string, at int) protocol.TurnItem {
		return protocol.TurnItem{ID: id, RunID: "r", MessageID: "m", ThreadID: chat, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, CreatedAt: start, Place: &protocol.Place{Text: at}}
	}
	var gap protocol.EarlierItems
	gap.Add(call("a", 0))
	gap.Add(call("b", 3))
	gap.BeforeItemID = "c"
	st.ActiveTurnItems[chat] = []protocol.TurnItem{call("c", 3)}
	st.EarlierSteps[chat] = []protocol.EarlierItems{gap}
	var seen int
	for _, e := range timeline.Rows(st, chat, nil) {
		if e.Kind != timeline.KindActivityCluster {
			continue
		}
		if len(e.Earlier) > 0 && len(e.Items) > 0 {
			t.Fatalf("prefix from different places attributed to %s", e.Key)
		}
		seen += timeline.Stats(e.Items, e.Earlier...).Total
	}
	if seen != 3 {
		t.Fatalf("got %d calls", seen)
	}
}

func TestTodoCountAcrossStepBoundary(t *testing.T) {
	var items []protocol.TurnItem
	for i, name := range []string{"TodoWrite", "update_plan", "mcp__nova__tool_call", "TodoWrite", "TodoWrite", "Bash"} {
		items = append(items, protocol.TurnItem{ID: fmt.Sprint(i), Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: name, InputSummary: `{"name":"todos_set"}`})
	}
	items[3].Phase = protocol.TurnPhaseFailed
	items[1].Place, items[2].Place = &protocol.Place{Text: 2}, &protocol.Place{Text: 2}
	for split := 1; split < len(items); split++ {
		var gap protocol.EarlierItems
		for _, it := range items[:split] {
			gap.Add(it)
		}
		gap.BeforeItemID = items[split].ID
		full, partial := timeline.Stats(items), timeline.Stats(items[split:], gap)
		if full.Total != 5 || partial.Total != full.Total || partial.Failed != 1 {
			t.Fatalf("split %d: partial %+v, loaded %+v", split, partial, full)
		}
	}
}

func TestChildOfHiddenStepIsNotATopLevelFailure(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveMessages[chat] = []protocol.Message{{ID: "m", RunID: "r", ThreadID: chat, Role: protocol.RoleAssistant, Text: "Done"}}
	parent := protocol.TurnItem{ID: "agent", MessageID: "m", ThreadID: chat, RunID: "r", Kind: protocol.TurnItemSubagent, Phase: protocol.TurnPhaseDone}
	child := protocol.TurnItem{ID: "child", MessageID: "m", ThreadID: chat, RunID: "r", ParentID: parent.ID, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed}
	var gap protocol.EarlierItems
	gap.Add(parent)
	gap.BeforeItemID = child.ID
	st.EarlierSteps[chat] = []protocol.EarlierItems{gap}
	st.ActiveTurnItems[chat] = []protocol.TurnItem{child}
	for _, e := range timeline.Build(st, chat, nil) {
		if e.Kind == timeline.KindActivityCluster && len(e.Items) != 0 {
			t.Fatal("child shown on its own while parent is hidden")
		}
	}
	st.EarlierSteps[chat] = nil
	st.ActiveTurnItems[chat] = []protocol.TurnItem{parent, child}
	if work := timeline.Work(st.TurnItemsFor(chat), parent.ID); len(work) != 1 || work[0].ID != "child" {
		t.Fatal("lost the child transcript")
	}
}

// The first step of a gap can be here already, in a row of its own. No two rows
// have the same key then, or one of them wouldn't show.
func TestEarlierStepsInASplitRun(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveMessages[chat] = []protocol.Message{{ID: "m", RunID: "r", ThreadID: chat, Role: protocol.RoleAssistant, Text: "Done", CreatedAt: start}}
	add := func(id string, kind protocol.TurnItemKind) {
		st.ActiveTurnItems[chat] = append(st.ActiveTurnItems[chat], protocol.TurnItem{ID: id, RunID: "r", MessageID: "m", ThreadID: chat, Kind: kind, Phase: protocol.TurnPhaseDone, Title: id, CreatedAt: start.Add(time.Duration(len(id)+int(id[0])) * time.Millisecond)})
	}
	add("a", protocol.TurnItemCommand)
	add("b", protocol.TurnItemKindNotification)
	add("c", protocol.TurnItemCommand)
	add("e", protocol.TurnItemCommand)
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "a", BeforeItemID: "e"}, MessageID: "m", Rows: 1, Calls: 1, Span: 4}
	st.EarlierSteps[chat] = []protocol.EarlierItems{gap}
	keys, gaps, rows := map[string]bool{}, 0, 0
	for _, e := range timeline.Rows(st, chat, nil) {
		if keys[e.Key] {
			t.Errorf("two rows are %q", e.Key)
		}
		keys[e.Key] = true
		gaps += len(e.Earlier)
		if e.Kind == timeline.KindActivityCluster {
			rows++
		}
	}
	if gaps != 1 || rows != 2 {
		t.Fatalf("%d gaps in %d rows", gaps, rows)
	}
}
