package mobile

import (
	"maps"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// LIST-01, LIST-02, LIST-07. The mark changes while a finger holds the
// list still. Once released, a working thread can leave the Inbox.
func TestPhoneWorkStartsUnderAFinger(t *testing.T) {
	st, _, tt := navPhone(t)
	const title = "Deploy mobile shell"
	mark := func() ui.Rect {
		r := findRect(t, tt, title)
		return ui.Rect{X: r.X - rowGap - IconRow, Y: r.Y, W: IconRow, H: IconRow}
	}
	idle := colorsIn(tt.Image(), mark())
	at := time.Now()
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.UnreadCount, th.AnsweredAt = 1, &at })
	tt.Frame()
	unread := colorsIn(tt.Image(), mark())
	next := findRect(t, tt, "Chat 0")
	tt.FingerDown(next.Center())
	tt.Frame()
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Status = protocol.ThreadStatusWorking })
	tt.Frame()
	working := colorsIn(tt.Image(), mark())
	if maps.Equal(idle, unread) || maps.Equal(working, unread) || maps.Equal(working, idle) {
		t.Errorf("marks did not change: idle %v, unread %v, working %v", idle, unread, working)
	}
	if got := findRect(t, tt, "Chat 0"); got != next {
		t.Fatalf("Chat 0 moved from %v to %v", next, got)
	}
	tt.FingerCancel()
}

// LIST-03. These reasons should be distinguishable in the Inbox itself.
func TestPhoneInboxSaysWhatTheThreadNeeds(t *testing.T) {
	_, st, _, tt := menuPhone(t)
	last := ""
	for _, reason := range []string{"Allow Bash", "Which color?", "Approve plan", "Error"} {
		st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
			th.Status, th.AttentionReason = protocol.ThreadStatusWaiting, reason
			if reason == "Error" {
				th.Status, th.AttentionReason = protocol.ThreadStatusError, ""
			}
		})
		tt.Frame()
		wantTexts(t, tt, "Deploy mobile shell, "+reason)
		if last != "" {
			wantNoTexts(t, tt, last)
		}
		last = reason
	}
}

// LIST-04, LIST-07. A title can arrive with the chat open or just as
// the user is about to tap the next row in the Inbox.
func TestPhoneGeneratedTitleReachesInboxAndHeader(t *testing.T) {
	for _, inChat := range []bool{false, true} {
		st, sh, tt := navPhone(t)
		next := findRect(t, tt, "Chat 0")
		if inChat {
			sh.openThread(st, "th-1")
			tt.Frame()
		}
		wantTexts(t, tt, "Deploy mobile shell")
		st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Title = "Ship the app" })
		tt.Frame()
		wantNoTexts(t, tt, "Deploy mobile shell")
		wantTexts(t, tt, "Ship the app")
		if !inChat {
			tapRect(tt, next)
			if sh.ActiveThreadID != "n0" {
				t.Fatalf("aimed at Chat 0, opened %q", sh.ActiveThreadID)
			}
		}
	}
}

// LIST-08. The phone opens a result with a tap.
func TestPhoneSearchAcrossProjects(t *testing.T) {
	st, sh, tt := searchPhone(t)
	st.Projects = append(st.Projects, protocol.Project{ID: "other", Name: "Garden"})
	st.UpdateThreadCopies("n1", func(th *protocol.Thread) { th.Title = "Fix watering" })
	st.UpdateThreadCopies("n2", func(th *protocol.Thread) { th.Title, th.ProjectID = "Check water pump", "other" })
	search(t, tt, "water")
	wantTexts(t, tt, "Fix watering", "Check water pump")
	tapByLabel(t, tt, "Check water pump")
	if sh.ActiveThreadID != "n2" {
		t.Fatalf("opened %q", sh.ActiveThreadID)
	}
}
