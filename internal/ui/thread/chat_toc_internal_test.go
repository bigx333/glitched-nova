package thread

import (
	"fmt"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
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
	items := tocItemsFromEntries(entries, msgs)
	if len(items) != 2 {
		t.Fatalf("want user + agent text messages only, got %+v", items)
	}
	if items[0].MessageID != "u1" || items[0].Role != tocRoleUser || items[0].EntryIdx != 0 {
		t.Fatalf("bad user item %+v", items[0])
	}
	if items[1].MessageID != "a1" || items[1].Role != tocRoleAgent || items[1].EntryIdx != 2 {
		t.Fatalf("bad agent item %+v", items[1])
	}
}

func TestSelectTocRailItemsCapsAndSamples(t *testing.T) {
	entries, msgs := tocTestTimeline(10)
	items := tocItemsFromEntries(entries, msgs)
	if got := selectTocRailItems(items, 3); len(got) != 10 {
		t.Fatalf("short threads keep every tick, got %d", len(got))
	}

	entries, msgs = tocTestTimeline(101)
	items = tocItemsFromEntries(entries, msgs)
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
	items := tocItemsFromEntries(entries, msgs)
	if tocRailVisible(items, 1000) {
		t.Fatal("rail must hide below 3 user messages")
	}
	entries, msgs = tocTestTimeline(5) // 3 user messages
	items = tocItemsFromEntries(entries, msgs)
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
		if got := tocPreviewLabel(tc.msg); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	items := tocItemsFromEntries([]timelineEntry{{Kind: entryUserMessage, MessageIdx: 0}}, []protocol.Message{{ID: "u"}})
	if len(items) != 1 || items[0].Label != "Message" {
		t.Fatalf("empty user message must read \"Message\", got %+v", items)
	}
}

func TestTocActiveAndTabDefault(t *testing.T) {
	entries, msgs := tocTestTimeline(6) // entries: m0 u@0, m1 a@2, m2 u@4, m3 a@6, m4 u@8, m5 a@10
	items := tocItemsFromEntries(entries, msgs)

	if got := tocActiveIndex(items, 3, 9, false); items[got].MessageID != "m2" {
		t.Fatalf("first visible message should be active, got %s", items[got].MessageID)
	}
	if got := tocActiveIndex(items, 3, 9, true); items[got].MessageID != "m4" {
		t.Fatalf("at the end the last visible message should be active, got %s", items[got].MessageID)
	}
	if got := tocActiveIndex(items, 5, 5, false); items[got].MessageID != "m2" {
		t.Fatalf("with only tools in view the message above should be active, got %s", items[got].MessageID)
	}

	if tab := tocPanelTab(tocTabAuto, items, -1); tab != tocRoleUser {
		t.Fatal("no active item defaults to Your messages")
	}
	agentActive := tocActiveIndex(items, 2, 3, false)
	if tab := tocPanelTab(tocTabAuto, items, agentActive); tab != tocRoleAgent {
		t.Fatal("tab should follow an active agent message")
	}
	if tab := tocPanelTab(tocTabUser, items, agentActive); tab != tocRoleUser {
		t.Fatal("a chosen tab wins over the active item")
	}
	userOnly := tocItemsByRole(items, tocRoleUser)
	if tab := tocPanelTab(tocTabAgent, userOnly, 0); tab != tocRoleUser {
		t.Fatal("agent tab needs agent messages")
	}
}

// The rail marks the message in view even with the pointer away: its
// envelope is drawn brighter than the rest, and only its own.
func TestTocWaveMarksActiveMessage(t *testing.T) {
	entries, msgs := tocTestTimeline(4)
	items := tocItemsFromEntries(entries, msgs)
	active := ui.NewSignal("")
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		box := ui.Box().Style(s.Width(tocRailWidth), s.Height(160))
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			drawMessageWave(p, r, items, "", active.Peek(), ui.Untrack(theme.Current))
		})
		ui.Effect(func() { active.Get(); box.Repaint() })
	}, 60, 160)
	slotInk := func(i int) (sum int) {
		img := tt.Image()
		scale := img.Bounds().Dy() / 160
		for y := i * 40 * scale; y < (i+1)*40*scale; y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				sum += int(img.RGBAAt(x, y).G) + int(img.RGBAAt(x, y).R) + int(img.RGBAAt(x, y).B)
			}
		}
		return sum
	}
	before := []int{slotInk(0), slotInk(1), slotInk(2), slotInk(3)}
	active.Set(items[2].MessageID)
	tt.Frame()
	after := []int{slotInk(0), slotInk(1), slotInk(2), slotInk(3)}
	if after[2] <= before[2] {
		t.Fatalf("active message not raised: slot ink %d -> %d", before[2], after[2])
	}
	if after[0] != before[0] {
		t.Fatalf("a message far from the active one changed: %d -> %d", before[0], after[0])
	}
	if a, h, n := tocWaveAlpha("m", "", "m"), tocWaveAlpha("m", "m", "m"), tocWaveAlpha("m", "", "x"); !(h > a && a > n) {
		t.Fatalf("alphas hovered %v > active %v > rest %v", h, a, n)
	}
}
