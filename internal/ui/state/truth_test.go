package state

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func textEvent(offset int, delta string) protocol.RealtimeEvent {
	return protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, ThreadID: "t", RunID: "r",
		Text: &protocol.TextDelta{MessageID: "m", Delta: delta, Offset: &offset}}}
}

func listOf(text string) protocol.MessageListResult {
	return protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", ThreadID: "t", RunID: "r", Role: protocol.RoleAssistant, Status: "streaming", Text: text, CreatedAt: time.Unix(1, 0)}}}
}

func TestStreamedTextIsWholeAndOnce(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	text := func() string { return s.ActiveMessages["t"][0].Text }

	// The list is ahead of the events.
	s.ApplyRealtimeEvent(textEvent(0, "The "))
	s.ApplyMessageList("t", listOf("The quick brown"))
	s.ApplyRealtimeEvent(textEvent(4, "quick "))
	s.ApplyRealtimeEvent(textEvent(10, "brown fox"))
	if text() != "The quick brown fox" {
		t.Fatalf("text %q", text())
	}

	// The link breaks: " jumps" (19 to 25) never comes.
	gaps := s.TextGaps("t")
	s.ApplyRealtimeEvent(textEvent(25, " over"))
	s.ApplyRealtimeEvent(textEvent(30, " it"))
	if text() != "The quick brown fox" || s.TextGaps("t") != gaps+1 {
		t.Fatalf("text with a hole %q, %d gaps told", text(), s.TextGaps("t")-gaps)
	}
	s.ApplyMessageList("t", listOf("The quick brown fox jumps o"))
	if text() != "The quick brown fox jumps over it" {
		t.Fatalf("after the list %q", text())
	}
}

// A list that keeps lacking the same text doesn't have the chat read it for ever.
// It starts anew once there is more text, or the stream starts again.
func TestMissingTextIsToldAFewTimes(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	reads := func(text string) int {
		before := s.TextGaps("t")
		for range 50 {
			gaps := s.TextGaps("t")
			s.ApplyMessageList("t", listOf(text))
			if s.TextGaps("t") == gaps {
				break
			}
		}
		return int(s.TextGaps("t") - before)
	}
	s.ApplyMessageList("t", listOf("The "))
	s.ApplyRealtimeEvent(textEvent(10, "brown "))
	if n := reads("The "); n != maxGapTold-1 { // the piece told of it first
		t.Errorf("told %d times more of the same gap, want %d", n, maxGapTold-1)
	}
	s.ApplyRealtimeEvent(textEvent(16, "fox"))
	if n := reads("The "); n != 0 {
		t.Errorf("told %d times more once it gave up", n)
	}
	if n := reads("The qu"); n != maxGapTold {
		t.Errorf("told %d times with more text, want %d", n, maxGapTold)
	}
	s.NoteEventStreamStarted()
	if n := reads("The qu"); n != maxGapTold {
		t.Errorf("told %d times on a new stream, want %d", n, maxGapTold)
	}
	s.ApplyMessageList("t", listOf("The quick "))
	if got := s.ActiveMessages["t"][0].Text; got != "The quick brown fox" {
		t.Errorf("text %q", got)
	}
}

// Missing reasoning and missing text are two gaps, also with as much before each.
func TestMissingReasoningAndTextAreTwoGaps(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	list := func(reasoning string) protocol.MessageListResult {
		res := listOf("abcd")
		res.Messages[0].Reasoning = reasoning
		return res
	}
	s.ApplyMessageList("t", list("1234"))
	thought := 8
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaReasoningDelta, ThreadID: "t", RunID: "r",
		Reasoning: &protocol.ReasoningDelta{MessageID: "m", Delta: "9", Offset: &thought}}})
	s.ApplyRealtimeEvent(textEvent(8, "i"))
	for range 2 * maxGapTold {
		s.ApplyMessageList("t", list("1234"))
	}
	gaps := s.TextGaps("t")
	s.ApplyMessageList("t", list("12345678"))
	if m := s.ActiveMessages["t"][0]; m.Reasoning != "123456789" || s.TextGaps("t") != gaps+1 {
		t.Errorf("reasoning %q, told %d times of the text that still lacks, want 1", m.Reasoning, s.TextGaps("t")-gaps)
	}
}

func TestTabsGoWhereTheyShould(t *testing.T) {
	s := NewAppState(nil)
	for _, id := range []string{"a", "b"} {
		s.UpsertThread(protocol.Thread{ID: id, Title: id})
	}
	order := func() string {
		var out []string
		for _, tab := range s.Tabs {
			out = append(out, tab.Route.ID)
		}
		return strings.Join(out, ",")
	}
	first := s.ActiveTab().ID // New thread
	one := s.NewTab(Route{Kind: RouteThread, ID: "a"}).ID
	two := s.NewTab(Route{Kind: RouteThread, ID: "b"}).ID
	if s.MoveTab(one, two); order() != ",b,a" {
		t.Fatalf("dropped on its right neighbour: %q", order())
	}
	if s.MoveTab(one, two); order() != ",a,b" {
		t.Fatalf("dropped on its left neighbour: %q", order())
	}

	// A deleted thread is in no tab and no history.
	s.SelectTab(one)
	s.Navigate(Route{Kind: RouteThread, ID: "b"})
	s.Navigate(Route{Kind: RouteThread, ID: "a"})
	s.SelectTab(two)
	s.RemoveThread("b")
	if s.ActiveTabID != first || len(s.Tabs) != 2 {
		t.Fatalf("the deleted thread keeps a tab: %+v", s.Tabs)
	}
	for _, tab := range s.Tabs {
		for _, r := range tab.History {
			if r.ID == "b" {
				t.Fatalf("Back leads to the deleted thread: %+v", tab.History)
			}
		}
		if tab.HistoryIdx < 0 || tab.HistoryIdx >= len(tab.History) || tab.History[tab.HistoryIdx].Key() != tab.Route.Key() {
			t.Fatalf("history and place differ: %+v", tab)
		}
	}

	// Going to the New thread tab that is open tells the views.
	s.SelectTab(one)
	before := s.Track(DomainNav)
	s.NewTab(Route{Kind: RouteNew})
	if s.Track(DomainNav) == before {
		t.Fatal("no view hears of the tab")
	}
}

func TestAutopilotsFlagStaysWithoutARequest(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusIdle, NeedsAttention: true})
	s.ApplyMessageList("t", protocol.MessageListResult{})
	if th, _ := s.FindThread("t"); !th.NeedsAttention {
		t.Fatal("opening the thread took it from Needs you")
	}
	s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusWaiting, NeedsAttention: true})
	s.ApplyMessageList("t", protocol.MessageListResult{})
	if th, _ := s.FindThread("t"); th.NeedsAttention {
		t.Fatal("a thread whose question is answered still needs you")
	}
}

func TestGitChangeOfAnotherMachine(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "here", WorktreePath: "/w", Branch: "main"})
	s.UpsertThread(protocol.Thread{ID: "there", HostID: "vps", WorktreePath: "/w", Branch: "main"})
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaGitChange, HostID: "vps",
		GitChange: &protocol.GitChangeDelta{WorktreePath: "/w", Branch: "fix"}}})
	here, _ := s.FindThread("here")
	there, _ := s.FindThread("there")
	if here.Branch != "main" || there.Branch != "fix" {
		t.Fatalf("here %s, there %s", here.Branch, there.Branch)
	}
}

func TestOldCommandOutputIsForgotten(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "busy", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	s.UpsertThread(protocol.Thread{ID: "idle"})
	put := func(threadID, item string) {
		s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, ThreadID: threadID,
			CommandOutput: &protocol.CommandOutputDelta{ItemID: item, Chunk: "x"}}})
	}
	put("busy", "first")
	for i := range 500 {
		put("idle", fmt.Sprint(i))
	}
	out := func(threadID, item string) string { return s.CommandOutputs[ItemKey{threadID, item}].Text }
	if n := len(s.CommandOutputs); n > maxCommandOutputs {
		t.Fatalf("the output of %d commands is kept", n)
	}
	if out("busy", "first") == "" || out("idle", "499") == "" || out("idle", "0") != "" {
		t.Fatal("kept the wrong ones")
	}
}

// Two machines may give a command the same ID. What was loaded stays until it
// is forgotten as a whole.
func TestCommandOutputBelongsToItsThread(t *testing.T) {
	s := NewAppState(nil)
	put := func(threadID, item, chunk string, replace bool) {
		s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, ThreadID: threadID,
			CommandOutput: &protocol.CommandOutputDelta{ItemID: item, Chunk: chunk, Replace: replace}}})
	}
	a, b := ItemKey{"a", "1"}, ItemKey{"b", "1"}
	put("a", "1", "here", false)
	put("b", "1", "there", false)
	s.SetFullOutput(a, "all")
	put("a", "1", "late", false)
	put("a", "1", "again", true)
	s.DropPartialOutput(a)
	if got := s.CommandOutputs[a]; got != (CommandOutput{Text: "all", Full: true}) || s.CommandOutputs[b] != (CommandOutput{Text: "there"}) {
		t.Fatalf("a has %+v, b has %+v", got, s.CommandOutputs[b])
	}
	s.DropPartialOutput(b)
	for i := range maxCommandOutputs {
		s.SetFullOutput(ItemKey{"c", fmt.Sprint(i)}, "x")
	}
	if len(s.CommandOutputs) != maxCommandOutputs || s.CommandOutputs[a].Full {
		t.Fatalf("%d are kept, a has %+v", len(s.CommandOutputs), s.CommandOutputs[a])
	}
	// What can be loaded again goes also from an open thread, live output doesn't.
	s.UpsertThread(protocol.Thread{ID: "open", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
	put("open", "live", "tail", false)
	for i := range maxCommandOutputs {
		s.SetFullOutput(ItemKey{"open", fmt.Sprint(i)}, "x")
	}
	if len(s.CommandOutputs) != maxCommandOutputs || s.CommandOutputs[ItemKey{"open", "live"}].Text != "tail" {
		t.Fatalf("%d are kept, the live output is %+v", len(s.CommandOutputs), s.CommandOutputs[ItemKey{"open", "live"}])
	}
}

func TestLateCopyOfTextKeepsHowTheTurnEnded(t *testing.T) {
	s := NewAppState(nil)
	apply := func(d protocol.DeltaEvent) {
		d.ThreadID, d.RunID = "t", "r"
		s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	}
	text := func(delta string, offset int, done bool) {
		apply(protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "m", Delta: delta, Offset: &offset, Done: done}})
	}
	status := func(want string) {
		t.Helper()
		if got := s.ActiveMessages["t"][0]; got.Status != want {
			t.Fatalf("status %q with text %q, want %q", got.Status, got.Text, want)
		}
	}
	text("All done", 0, false)
	apply(protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, TurnEnd: &protocol.TurnEndDelta{MessageID: "m", Outcome: "aborted"}})
	text("done", 4, false)
	status("aborted")
	text("done", 4, true)
	status("aborted")
	// The message goes on, with its pieces out of order.
	text(" more", 12, false)
	text(" and", 8, false)
	status("streaming")
	text("", 17, true)
	status("complete")
	if got := s.ActiveMessages["t"][0].Text; got != "All done and more" {
		t.Fatalf("text %q", got)
	}
}

// A turn that ended while the app was away ended then, not as the app heard of it.
func TestLateEndOfATurnKeepsItsTime(t *testing.T) {
	s := NewAppState(nil)
	at := time.Now().Add(-time.Hour)
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaTurnEnd, ThreadID: "t", RunID: "r", Timestamp: at, TurnEnd: &protocol.TurnEndDelta{MessageID: "m", Outcome: "settled"}}})
	s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaTextDelta, ThreadID: "t", RunID: "r", Timestamp: at.Add(-time.Minute), Text: &protocol.TextDelta{MessageID: "m", Delta: "Late"}}})
	if got := s.ActiveMessages["t"][0].UpdatedAt; !got.Equal(at) {
		t.Errorf("the message ended at %v, want %v", got, at)
	}
}
