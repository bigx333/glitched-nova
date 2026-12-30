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

func settledShown(tt *ui.Tester) (rows int) {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Settled thread ") && !strings.Contains(s, ",") {
			rows++
		}
	}
	return rows
}

// A long list makes only the rows in view, and they follow their threads.
func TestInboxMakesTheRowsInView(t *testing.T) {
	st, sh, tt := settledPhone(500)
	defer tt.Close()
	wantTexts(t, tt, "Settled thread 0", "Settled, 500, expanded")
	if n := settledShown(tt); n < 5 || n > 40 {
		t.Fatalf("%d rows are made", n)
	}
	sh.InboxScroll.ScrollTo(0, 1e6)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 499")
	wantNoTexts(t, tt, "Settled thread 0")

	st.Threads[499].Title = "Renamed on the desktop"
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Renamed on the desktop")
	wantNoTexts(t, tt, "Settled thread 499")

	// Reopened elsewhere, it leaves this list for the Inbox.
	st.Threads[499].Settled, st.Threads[499].Disposition = false, protocol.DispositionOpen
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	wantNoTexts(t, tt, "Renamed on the desktop")
	wantTexts(t, tt, "Settled thread 498")
	if n := countActivityBuckets(st, "", tt.Now()); n.settled != 499 || n.inbox != 1 {
		t.Errorf("counts: %+v", n)
	}
	press(t, tt, "Filter Inbox")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Renamed on the desktop")
	if y := sh.InboxScroll.Y(); y != 0 {
		t.Errorf("a list of one is scrolled by %v", y)
	}
}

// After an empty list the next one starts at its top, and folding a group far
// down leaves something to see.
func TestInboxScrollAfterEmptyAndFolded(t *testing.T) {
	_, sh, tt := settledPhone(500)
	defer tt.Close()
	sh.InboxScroll.ScrollTo(0, 5000)
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Filter Snoozed")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "No snoozed threads.")
	press(t, tt, "Filter Settled")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 0")
	if y := sh.InboxScroll.Y(); y != 0 {
		t.Errorf("the list starts at %v", y)
	}

	press(t, tt, "Settled, 500, expanded")
	advanceFrames(tt, 300*time.Millisecond)
	if n := settledShown(tt); n != 0 {
		t.Errorf("a folded group shows %d rows", n)
	}
	press(t, tt, "Settled, 500, collapsed")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 0")
}

// The rows of a group are one card: only its ends are round.
func TestInboxItems(t *testing.T) {
	st := groupedPhone(groupedThreads())
	sh := NewShell()
	perHub(sh, newGroupsUI).folded["pinned"] = true
	var got []string
	for _, it := range newInboxView(st, sh, time.Now()).items {
		s := it.key
		for _, f := range []struct {
			on   bool
			name string
		}{{it.first, " first"}, {it.last, " last"}} {
			if f.on {
				s += f.name
			}
		}
		got = append(got, s)
	}
	want := []string{
		"group-needs-you first", "thread-asks first last", "group-pinned",
		"group-bucket-inbox", "thread-new first", "thread-first", "thread-second last",
		"group-automations", "thread-auto first last",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// Far down the list a row still swipes aside.
func TestInboxSwipe(t *testing.T) {
	st, sh, tt := settledPhone(500)
	defer tt.Close()
	drag := func(label string, dx float32) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("no %q; texts=%q", label, tt.Texts())
		}
		at := func(i float32) ui.Point { return ui.Point{X: r.X + 20 + dx*i/10, Y: r.Y + r.H/2} }
		tt.FingerDown(at(0))
		tt.Frame()
		for i := range 10 {
			tt.FingerMove(at(float32(i + 1)))
			tt.Advance(16 * time.Millisecond)
		}
		tt.FingerUp(at(10))
	}
	hub := st.Backend.(*mockMobileBackend)

	sh.InboxScroll.ScrollTo(0, 5000)
	advanceFrames(tt, 300*time.Millisecond)
	var title string
	for _, s := range tt.Texts() {
		if r, ok := tt.Find(s); ok && strings.HasPrefix(s, "Settled thread ") && r.Y > 350 && r.Y < 600 {
			title = s
			break
		}
	}
	drag(title, 200)
	advanceFrames(tt, time.Second)
	press(t, tt, "Back to inbox")
	if len(hub.updated) != 1 || *hub.updated[0].Disposition != protocol.DispositionOpen || !strings.HasPrefix(title, "Settled thread "+strings.TrimPrefix(hub.updated[0].ID, "s")) {
		t.Errorf("%q sent %+v", title, hub.updated)
	}
}
