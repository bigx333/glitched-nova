package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The files under a reply open, and Back leads to the chat again.
func TestPhoneFilesOfAReplyOpen(t *testing.T) {
	_, st, sh, tt := filesPhone(t)
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Done.", CreatedAt: time.Unix(1, 0),
		Parts: []protocol.ContentPart{
			{Type: "file", Path: "README.md"},
			{Type: "diff_ref", Path: "src/a.go"},
			{Type: "diff_ref"},
			{Type: "drive_ref", VolumeID: "vol-1", Path: "notes/2026/plan.md"},
			{Type: "mention", Text: "just a name"},
		}}}
	st.Touch(state.DomainData, state.DomainThreads)
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, 300*time.Millisecond)
	for _, tc := range []struct {
		label string
		page  PageRef
	}{
		{"README.md", PageRef{filesPage, fileAt{thread: "th-1", path: "README.md", file: true}.id()}},
		{"src/a.go", PageRef{diffsPage, "th-1?src/a.go"}},
		{"Diffs", PageRef{diffsPage, "th-1"}},
		{"notes/2026/plan.md", PageRef{drivePage, "vol-1//notes/2026/plan.md"}},
	} {
		tapByLabel(t, tt, tc.label)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.Page != tc.page || sh.ActiveThreadID != "" {
			t.Errorf("%s led to %+v in the chat %q", tc.label, sh.Page, sh.ActiveThreadID)
		}
		back(tt)
		if sh.ActiveThreadID != "th-1" {
			t.Fatalf("Back from %s led to %+v", tc.label, sh.currentPlace(st))
		}
		advanceFrames(tt, 300*time.Millisecond)
	}
	if !tt.HasText("just a name") || slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Role == ui.RoleButton && a.Name == "just a name" }) {
		t.Error("a name without a file isn't shown as plain text")
	}
}

func TestPhoneJumpToLatest(t *testing.T) {
	hub := newLongChat(30)
	st, tt := openLongChat(t, hub, nil)
	wantNoTexts(t, tt, "Jump to latest")
	tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -900)
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("Jump to latest") {
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, 900)
		advanceFrames(tt, 600*time.Millisecond)
	}
	wantTexts(t, tt, "Jump to latest")
	if slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, longText(29)) }) {
		t.Fatal("the chat is still at its end")
	}
	tapByLabel(t, tt, "Jump to latest")
	advanceFrames(tt, time.Second)
	wantNoTexts(t, tt, "Jump to latest")

	// It follows what comes, as before.
	hub.msgs = append(hub.msgs, protocol.Message{ID: "long-new", ThreadID: toolsThread, RunID: "new", Role: protocol.RoleAssistant, Status: "complete", Text: "Something new" + strings.Repeat("\n\nMore of it", 30), CreatedAt: time.Now()})
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(slices.Clone(st.ActiveMessages[toolsThread]), hub.msgs[len(hub.msgs)-1])
		st.TouchThreadMessages(toolsThread)
	})
	advanceFrames(tt, time.Second)
	wantNoTexts(t, tt, "Jump to latest")
	// Its own text is taller than the screen, so the message before it is above.
	if r, ok := tt.Find(longText(29)); ok && r.Y > 0 || !slices.Contains(tt.Texts(), "Something new") {
		t.Errorf("the chat stayed at %+v as a message came", r)
	}
}

// A diff under a reply shows the changes as they are now, also after a visit to
// Diffs.
func TestPhoneDiffOfAReplyIsFresh(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	all := phoneDiffFiles()
	hub.files = all[:1]
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Done.", CreatedAt: time.Unix(1, 0),
		Parts: []protocol.ContentPart{{Type: "diff_ref", Path: "README.md"}}}}
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Thread menu")
	press(t, tt, "Diffs")
	wantNoTexts(t, tt, "README.md")
	back(tt)
	hub.files = all[:2] // the agent goes on
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "README.md")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "+1", "@@ -1,1 +1,2 @@")
}
