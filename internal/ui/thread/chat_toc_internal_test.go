package thread

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func tocTestTimeline(n int) ([]timelineEntry, []protocol.Message) {
	var entries []timelineEntry
	var msgs []protocol.Message
	for i := 0; i < n; i++ {
		role, kind := protocol.RoleUser, entryUserMessage
		if i%2 == 1 {
			role, kind = protocol.RoleAssistant, entryAgentMessage
		}
		msgs = append(msgs, protocol.Message{ID: fmt.Sprintf("m%d", i), Role: role, Text: fmt.Sprintf("message %d", i)})
		entries = append(entries,
			timelineEntry{Key: fmt.Sprintf("e%d", i), Kind: kind, MessageIdx: i},
			timelineEntry{Key: fmt.Sprintf("tools%d", i), Kind: entryActivityCluster, MessageIdx: -1},
		)
	}
	return entries, msgs
}

func TestTocItemsOnlyMessages(t *testing.T) {
	msgs := []protocol.Message{
		{ID: "u1", Role: protocol.RoleUser, Text: "hello"},
		{ID: "a1", Role: protocol.RoleAssistant, Text: "hi"},
		{ID: "a2", Role: protocol.RoleAssistant, Reasoning: "thinking only"},
		{ID: "e1", Role: protocol.RoleAssistant, Text: "boom"},
	}
	entries := []timelineEntry{
		{Kind: entryUserMessage, MessageIdx: 0},
		{Kind: entryActivityCluster, MessageIdx: -1},
		{Kind: entryAgentMessage, MessageIdx: 1},
		{Kind: entryDiffCard, MessageIdx: 1},
		{Kind: entryAgentMessage, MessageIdx: 2},
		{Kind: entryErrorRow, MessageIdx: 3},
		{Kind: entryCaptainBootstrap, MessageIdx: 0},
	}
	items := ChatContents(entries, msgs)
	if len(items) != 2 {
		t.Fatalf("want user + agent text messages only, got %+v", items)
	}
	if items[0].MessageID != "u1" || items[0].Role != ContentsUser || items[0].EntryIdx != 0 {
		t.Fatalf("bad user item %+v", items[0])
	}
	if items[1].MessageID != "a1" || items[1].Role != ContentsAgent || items[1].EntryIdx != 2 {
		t.Fatalf("bad agent item %+v", items[1])
	}
}

func TestSelectTocRailItemsCapsAndSamples(t *testing.T) {
	entries, msgs := tocTestTimeline(10)
	items := ChatContents(entries, msgs)
	if got := selectTocRailItems(items, 3); len(got) != 10 {
		t.Fatalf("short threads keep every tick, got %d", len(got))
	}

	entries, msgs = tocTestTimeline(101)
	items = ChatContents(entries, msgs)
	got := selectTocRailItems(items, -1)
	if len(got) != tocMaxRailTicks {
		t.Fatalf("want %d ticks, got %d", tocMaxRailTicks, len(got))
	}
	if got[0].MessageID != "m0" || got[len(got)-1].MessageID != "m100" {
		t.Fatalf("sampling must keep first and last, got %s..%s", got[0].MessageID, got[len(got)-1].MessageID)
	}
	for i := 1; i < len(got); i++ {
		if got[i].EntryIdx <= got[i-1].EntryIdx {
			t.Fatalf("ticks out of order at %d", i)
		}
		// Evenly sampled: 100/19 ≈ 5.3 messages apart.
		gap := (got[i].EntryIdx - got[i-1].EntryIdx) / 2
		if gap < 5 || gap > 6 {
			t.Fatalf("uneven sampling gap %d at %d", gap, i)
		}
	}

	// An active item that sampling skipped replaces its nearest neighbour.
	got = selectTocRailItems(items, 7)
	if len(got) != tocMaxRailTicks {
		t.Fatalf("active item must not exceed the cap, got %d", len(got))
	}
	found := false
	for _, it := range got {
		found = found || it.MessageID == "m7"
	}
	if !found {
		t.Fatalf("active item m7 missing from rail %+v", got)
	}
}

func TestTocRailVisibility(t *testing.T) {
	entries, msgs := tocTestTimeline(4) // 2 user messages
	items := ChatContents(entries, msgs)
	if tocRailVisible(items, 1000) {
		t.Fatal("rail must hide below 3 user messages")
	}
	entries, msgs = tocTestTimeline(5) // 3 user messages
	items = ChatContents(entries, msgs)
	if !tocRailVisible(items, 1000) {
		t.Fatal("rail must show at 3 user messages")
	}
	if tocRailVisible(items, tocMinPaneWidth-1) {
		t.Fatal("rail must hide in a narrow pane")
	}
	if !tocRailVisible(items, 0) {
		t.Fatal("an unmeasured pane must not hide the rail")
	}
}

func TestTocPreviewLabels(t *testing.T) {
	cases := []struct {
		name string
		msg  protocol.Message
		want string
	}{
		{"collapse", protocol.Message{Text: "  fix\n\tthe   rail \n"}, "fix the rail"},
		{"parts", protocol.Message{Parts: []protocol.ContentPart{{Type: "reasoning", Text: "x"}, {Type: "text", Text: "from\nparts"}}}, "from parts"},
		{"image", protocol.Message{Attachments: []protocol.Attachment{{MimeType: "image/png"}}}, "Image attachment"},
		{"file", protocol.Message{Attachments: []protocol.Attachment{{MimeType: "application/pdf"}}}, "File attachment"},
		{"many", protocol.Message{Attachments: []protocol.Attachment{{MimeType: "image/png"}, {MimeType: "text/plain"}, {MimeType: "image/jpeg"}}}, "3 attachments"},
		{"part attachment", protocol.Message{Text: " \n", Parts: []protocol.ContentPart{{Type: "attachment", MimeType: "image/gif"}}}, "Image attachment"},
		{"empty", protocol.Message{}, ""},
	}
	for _, tc := range cases {
		if got := contentsLabel(tc.msg); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	items := ChatContents([]timelineEntry{{Kind: entryUserMessage, MessageIdx: 0}}, []protocol.Message{{ID: "u"}})
	if len(items) != 1 || items[0].Label != "Message" {
		t.Fatalf("empty user message must read \"Message\", got %+v", items)
	}
}

// A part of a reply that streams in makes one label, however long the chat is.
func TestTocKeepsTheLabelsOfUnchangedMessages(t *testing.T) {
	entries, msgs := tocTestTimeline(1000)
	labels := contentsLabels{}
	labels.contents(entries, msgs)
	before := maps.Clone(labels)
	last := &msgs[len(msgs)-1]
	last.Text += " and more"
	items := labels.contents(entries, msgs)
	var made []string
	for id, l := range labels {
		if l != before[id] {
			made = append(made, id)
		}
	}
	if !slices.Equal(made, []string{last.ID}) || !slices.Equal(items, ChatContents(entries, msgs)) {
		t.Errorf("made the labels of %q again, want that of %s", made, last.ID)
	}
	kept := testing.AllocsPerRun(5, func() { labels.contents(entries, msgs) })
	if anew := testing.AllocsPerRun(5, func() { ChatContents(entries, msgs) }); kept > anew/10 {
		t.Errorf("%.0f allocations with the labels kept, %.0f without", kept, anew)
	}
}

func TestTocActiveAndTabDefault(t *testing.T) {
	entries, msgs := tocTestTimeline(6) // entries: m0 u@0, m1 a@2, m2 u@4, m3 a@6, m4 u@8, m5 a@10
	items := ChatContents(entries, msgs)

	if got := ActiveContents(items, 3, 9, false); items[got].MessageID != "m2" {
		t.Fatalf("first visible message should be active, got %s", items[got].MessageID)
	}
	if got := ActiveContents(items, 3, 9, true); items[got].MessageID != "m4" {
		t.Fatalf("at the end the last visible message should be active, got %s", items[got].MessageID)
	}
	if got := ActiveContents(items, 5, 5, false); items[got].MessageID != "m2" {
		t.Fatalf("with only tools in view the message above should be active, got %s", items[got].MessageID)
	}

	if tab := tocPanelTab(tocTabAuto, items, -1); tab != ContentsUser {
		t.Fatal("no active item defaults to Your messages")
	}
	agentActive := ActiveContents(items, 2, 3, false)
	if tab := tocPanelTab(tocTabAuto, items, agentActive); tab != ContentsAgent {
		t.Fatal("tab should follow an active agent message")
	}
	if tab := tocPanelTab(tocTabUser, items, agentActive); tab != ContentsUser {
		t.Fatal("a chosen tab wins over the active item")
	}
	userOnly := ContentsByRole(items, ContentsUser)
	if tab := tocPanelTab(tocTabAgent, userOnly, 0); tab != ContentsUser {
		t.Fatal("agent tab needs agent messages")
	}
}

func TestRenderChatTOCMemoizesEntriesAcrossTicksAndCrewStreaming(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "cap-toc-1"
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Captain", Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusIdle})
	st.UpsertThread(protocol.Thread{ID: "crew-toc-1", Title: "Crew 1", Kind: protocol.ThreadKindSubagent, CaptainID: tid, Status: protocol.ThreadStatusWorking})

	entries, msgs := tocTestTimeline(30) // 15 user + 15 agent => caps at 20 ticks
	st.ActiveMessages[tid] = msgs

	ts := newChatViewState()

	var calls int
	tt := ui.NewTester(func() {
		entriesMemo := ui.NewMemoFunc(func() []timelineEntry {
			st.TrackThreadMessages(tid)
			calls++
			return entries
		}, nil)
		renderChatTOC(st, ts, tid, entriesMemo.Get, func() float32 { return 900 })
	}, 900, 600)
	defer tt.Close()
	tt.Frame()

	if calls != 1 {
		t.Fatalf("initial mount with 20 TOC ticks invoked entries builder %d times, want 1", calls)
	}

	// Crew streaming deltas on another thread must not re-run the Captain's TOC entries builder.
	calls = 0
	for i := 1; i <= 25; i++ {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{
			Type: protocol.RealtimeDelta,
			Delta: &protocol.DeltaEvent{
				Seq:      int64(i),
				ThreadID: "crew-toc-1",
				RunID:    "run-1",
				Kind:     protocol.DeltaTextDelta,
				Text:     &protocol.TextDelta{MessageID: "cm-1", Delta: "tok"},
			},
		})
	}
	tt.Frame()
	if calls != 0 {
		t.Fatalf("crew streaming on another thread invoked Captain TOC entries builder %d times, want 0", calls)
	}

	// An actual update to this thread must invoke the entries builder once (not 80+ times across 20 ticks).
	st.TouchThreadMessages(tid)
	tt.Frame()
	if calls != 1 {
		t.Fatalf("thread message update invoked entries builder %d times across 20 TOC ticks, want 1", calls)
	}
}
