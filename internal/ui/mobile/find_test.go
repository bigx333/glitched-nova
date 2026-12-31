package mobile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func findOnPhone(t *testing.T, tt *ui.Tester, query string) {
	t.Helper()
	tapByLabel(t, tt, "Thread menu")
	advanceFrames(tt, 400*time.Millisecond)
	tapByLabel(t, tt, "Find in chat")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.Focused("Find in chat") {
		t.Fatalf("the field of the search doesn't have the focus; texts=%q", tt.Texts())
	}
	tt.Type(query)
	advanceFrames(tt, 600*time.Millisecond)
}

func TestPhoneFindsInCollapsedCalls(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 40, false)
	changeChat(st, tt, func() {
		items := st.ActiveTurnItems[toolsThread]
		items[8*6+4].OutputPreview = "first line\n" + strings.Repeat("long ", 30) + "the needle in the output\nlast line"
		items[20*6].InputSummary = "grep needle"
	})
	inChat(t, tt, "opened", "Answer 39")
	at := inChat(t, tt, "opened", "Answer 39").Y
	findOnPhone(t, tt, "needle")
	inChat(t, tt, "status", "2 of 2")
	inChat(t, tt, "newest", "grep needle")
	tapByLabel(t, tt, "Next match")
	advanceFrames(tt, 600*time.Millisecond)
	inChat(t, tt, "status", "1 of 2")
	shown := ""
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "…") && strings.Contains(s, "needle in the output") {
			shown = s
		}
	}
	if shown == "" {
		t.Fatalf("the line of the output doesn't show; texts=%q", tt.Texts())
	}
	inChat(t, tt, "output", shown)
	// Android's back closes the search and not the chat.
	tt.Key(0, ui.KeyEscape)
	advanceFrames(tt, 600*time.Millisecond)
	if sh.ActiveThreadID != toolsThread {
		t.Fatal("back leaves the chat")
	}
	stays(t, tt, "closed", "Answer 39", at)
	for _, it := range st.ActiveTurnItems[toolsThread] {
		if sh.ExpandedItems[callStateKey(it)] {
			t.Fatalf("%s is still open", it.ID)
		}
	}
}

// The row shows the line of a match that only the call's sheet has.
func TestPhoneFindsInWhatACallShows(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 40, false)
	changeChat(st, tt, func() {
		it := &st.ActiveTurnItems[toolsThread][20*6]
		it.Kind, it.ToolName, it.TouchedPaths = protocol.TurnItemFileEdit, "Edit", []string{"cmd/nova/gui.go", "lib/thimble.go"}
		it.InputSummary = `{"file_path":"cmd/nova/gui.go","old_string":"hay","new_string":"the needle"}`
	})
	findOnPhone(t, tt, "needle")
	inChat(t, tt, "status", "1 of 1")
	inChat(t, tt, "edit", "+ the needle")
	tapByLabel(t, tt, "Close find")
	advanceFrames(tt, 600*time.Millisecond)
	findOnPhone(t, tt, "nova/gui")
	inChat(t, tt, "status", "1 of 1")
	inChat(t, tt, "title", "Edited cmd/nova/gui.go and 1 more")
	tapByLabel(t, tt, "Close find")
	advanceFrames(tt, 600*time.Millisecond)
	findOnPhone(t, tt, "thimble")
	inChat(t, tt, "status", "1 of 1")
	inChat(t, tt, "file", "lib/thimble.go")
	tapByLabel(t, tt, "Close find")
	advanceFrames(tt, 600*time.Millisecond)
	changeChat(st, tt, func() { st.ActiveTurnItems[toolsThread][20*6].Error = "a\nb\nc\nd needle" })
	findOnPhone(t, tt, "d needle")
	inChat(t, tt, "status", "1 of 1")
	inChat(t, tt, "error", "d needle")
}

func TestPhoneFindLoadsEarlierMessages(t *testing.T) {
	b := newLongChat(40)
	b.msgs[2].Text = "The needle at the start"
	st, tt := openLongChat(t, b, nil)
	findOnPhone(t, tt, "needle")
	inChat(t, tt, "status", "1 of 1")
	inChat(t, tt, "match", "The needle at the start")
	tapByLabel(t, tt, "Close find")
	advanceFrames(tt, 600*time.Millisecond)
	inChat(t, tt, "closed", longText(39))
	if place := st.ChatPlaceOf(toolsThread); place != nil {
		t.Errorf("the search left a place: %+v", place)
	}
}

func TestPhoneFindsInAPlanAndTheAnswerToIt(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 40, false)
	changeChat(st, tt, func() {
		it := &st.ActiveTurnItems[toolsThread][8*6+4]
		it.ToolName = protocol.ToolExitPlan
		it.Meta, _ = json.Marshal(protocol.PlanCall{Plan: "A needle\n\n" + strings.Repeat("A line.\n\n", 60) + "The last needle", Decision: "deny", Note: "Scroll the needle"})
	})
	findOnPhone(t, tt, "needle")
	for _, want := range []struct{ status, text string }{{"3 of 3", "Scroll the needle"}, {"2 of 3", "The last needle"}, {"1 of 3", "A needle"}} {
		inChat(t, tt, "status", want.status)
		inChat(t, tt, "match", want.text)
		tapByLabel(t, tt, "Previous match")
		advanceFrames(tt, 600*time.Millisecond)
	}
}

func TestErrorShownInARow(t *testing.T) {
	long := strings.Repeat("x", 25)
	for s, want := range map[string]int{"": 0, "short": 5, strings.Repeat("x", 90): 60, "a\nb\nc\nd": 5, "a\n" + long + "\nd": 27, long + "\n" + long: 46} {
		if got := errorShown(s); got != want {
			t.Errorf("errorShown(%q) = %d, want %d", s, got, want)
		}
	}
}
