package mobile

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// noMessages is a hub that takes no message.
type noMessages struct{ *diffsHub }

func (noMessages) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, errors.New("no")
}

type refusesMessages struct{ *diffsHub }

func (refusesMessages) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false)
}

// openDiffsFile opens the first file, whose changes are one of a line that went
// and three that came.
func openDiffsFile(st *state.AppState, sh *Shell, tt *ui.Tester) string {
	name := phoneDiffFiles()[0].Path
	sh.openPage(diffsPage, "th-1?"+name)
	advanceFrames(tt, 300*time.Millisecond)
	return name
}

// tapLine taps the number of the n-th row of the diff on the screen.
func tapLine(t *testing.T, tt *ui.Tester, n int) {
	t.Helper()
	head, ok := tt.Find("@@ -210,5 +210,7 @@ func (s *Shell) renderInbox(st *state.AppState) {")
	if !ok {
		t.Fatalf("no diff; texts=%q", tt.Texts())
	}
	p := ui.Point{X: 24, Y: head.Y + head.H + 16 + float32(n)*18}
	tt.FingerDown(p)
	tt.Frame()
	tt.FingerUp(p)
	advanceFrames(tt, 300*time.Millisecond)
}

func TestPhoneReview(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	name := openDiffsFile(st, sh, tt)
	review := perHub(sh, newDiffsUI).review("th-1")
	write := func(text string) {
		t.Helper()
		press(t, tt, "Comment")
		review.Draft().Set(text)
		tt.Frame()
	}
	press(t, tt, "Comment")
	wantTexts(t, tt, name+":210")
	_ = tt.Click("Queue comment") // Nothing is written yet.
	advanceFrames(tt, 300*time.Millisecond)
	if n, _ := review.Queued(); n != 0 {
		t.Fatal("an empty comment is queued")
	}
	review.Draft().Set("Why?")
	tt.Frame()
	press(t, tt, "Queue comment")
	wantTexts(t, tt, "Why?", "Queued · L210", "1 queued inline comment")
	write("Drop it")
	press(t, tt, "Queue comment")
	press(t, tt, "Remove queued comment L210")
	wantTexts(t, tt, "1 queued inline comment")
	write("Name it")
	press(t, tt, "Queue comment")
	back(tt)
	wantTexts(t, tt, "2 queued comments", "2 queued inline comments")

	// What the hub doesn't take waits in the thread, whole.
	st.Backend = noMessages{hub}
	press(t, tt, "Send Review (2)")
	wantNoTexts(t, tt, "queued inline comment")
	wantTexts(t, tt, "It waits above the thread's message box.")
	openDiffsFile(st, sh, tt)
	wantNoTexts(t, tt, "Name it", "Sent · L210")
	st.Backend, st.Toasts = hub, nil
	unsent := st.Unsent("th-1")
	if len(unsent) != 1 || !unsent[0].MayHaveArrived {
		t.Fatalf("unsent %+v", unsent)
	}
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Not sent, or no answer came (1)")
	st.Backend = refusesMessages{hub}
	press(t, tt, "Send again: "+unsent[0].Text)
	wantTexts(t, tt, "Not sent, or no answer came (1)")
	if len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, protocol.MayHaveArrived) {
		t.Errorf("refused after no answer: toasts %+v", st.Toasts)
	}
	st.Backend, st.Toasts = hub, nil
	press(t, tt, "Send again: "+unsent[0].Text)
	if len(st.Unsent("th-1")) != 0 || len(hub.sent) != 1 || hub.sent[0].CommandID != unsent[0].CommandID || hub.sent[0].ThreadID != "th-1" || !strings.Contains(hub.sent[0].Text, "Review feedback (2 inline comments)") || !strings.Contains(hub.sent[0].Text, name+":210") {
		t.Fatalf("sent %+v", hub.sent)
	}
	openDiffsFile(st, sh, tt)
	write("By itself")
	press(t, tt, "Send comment")
	wantTexts(t, tt, "By itself", "Sent · L210")
	if len(hub.sent) != 2 || !strings.Contains(hub.sent[1].Text, "By itself") {
		t.Fatalf("sent %+v", hub.sent)
	}
}

func TestPhoneReviewIsKept(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	openDiffsFile(st, sh, tt)
	d := perHub(sh, newDiffsUI)
	press(t, tt, "Comment")
	d.review("th-1").Draft().Set("Half a thought")
	tt.Frame()
	d.sheets[diffsNote].Set(false)
	advanceFrames(tt, time.Second)
	// It stays with its line, whatever else is chosen.
	place := ":210"
	wantTexts(t, tt, "Unfinished comment on "+path.Base(phoneDiffFiles()[0].Path)+place)
	tapLine(t, tt, 1)
	press(t, tt, "Comment")
	if got := d.review("th-1").Draft().Peek(); got != "Half a thought" || !strings.HasSuffix(d.review("th-1").DraftPlace(), place) {
		t.Errorf("the comment is %q on %s", got, d.review("th-1").DraftPlace())
	}
	d.sheets[diffsNote].Set(false)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, time.Second)
	press(t, tt, "Continue comment")
	press(t, tt, "Discard comment")
	wantNoTexts(t, tt, "Unfinished", "queued inline")
	openDiffsFile(st, sh, tt)
	press(t, tt, "Comment")
	d.review("th-1").Draft().Set("A whole thought")
	tt.Frame()
	press(t, tt, "Queue comment")
	press(t, tt, "Show comment L210")
	wantTexts(t, tt, "Review comment")
	if n, _ := d.onlyDrafts().(*diffsUI).review("th-1").Queued(); n != 1 {
		t.Errorf("%d queued comments are kept", n)
	}
}

func TestPhoneChosenLines(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	name := openDiffsFile(st, sh, tt)
	_ = tt.Click("Revert this change")
	_ = tt.Click("Add to chat")
	advanceFrames(tt, 300*time.Millisecond)
	if st.Modal != nil || sh.ActiveThreadID != "" {
		t.Fatal("something was done with no line chosen")
	}
	tapLine(t, tt, 1) // the line that went
	wantTexts(t, tt, "Chosen: inbox_with_a_long_name_for_a_file.go:211")
	press(t, tt, "Revert this change")
	if st.Modal == nil {
		t.Fatal("it doesn't ask")
	}
	press(t, tt, "Revert")
	if p, ok := hub.done[0].(protocol.GitRevertParams); !ok || p.Path != name || p.Change != 0 || p.WorktreePath != "/srv/work" || p.HostID != "h-1" {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	press(t, tt, "Undo")
	if p, ok := hub.done[1].(protocol.GitRevertParams); !ok || p.Undo != "undo-1" {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}

	sh.DraftText = "Look:"
	sh.syncDraft(st)
	wantTexts(t, tt, "Chosen: ") // The diff is as it was.
	press(t, tt, "Add to chat")
	if sh.ActiveThreadID != "th-1" || !strings.Contains(sh.DraftText, "ui.ScrollView().Children(func() {") || !strings.Contains(sh.DraftText, name) {
		t.Errorf("in %q the draft is %q", sh.ActiveThreadID, sh.DraftText)
	}
	back(tt)
	wantTexts(t, tt, "Tap the number of a line")
}

// Lines around a deletion aren't the deletion.
func TestPhoneChangeAt(t *testing.T) {
	v := panes.NewDiffReview().OneColumn(protocol.DiffFile{Path: "a.txt", Status: "modified", Patch: "@@ -1,4 +1,4 @@\n a\n-b\n c\n-d\n+D\n"}, 80)
	for _, c := range []struct {
		side       editor.DiffSide
		start, end int
		want       int
	}{
		{editor.DiffNew, 0, 1, -1}, // a and c
		{editor.DiffNew, 2, 2, 1},
		{editor.DiffNew, 0, 2, 1},
		{editor.DiffOld, 1, 1, 0},
		{editor.DiffOld, 0, 0, -1},
		{editor.DiffOld, 1, 3, -1}, // two changes
	} {
		if got := changeAt(v, diffsLines{editor.DiffLineRange{Side: c.side, Start: c.start, End: c.end}, true}); got != c.want {
			t.Errorf("lines %d to %d of side %v are of change %d, want %d", c.start, c.end, c.side, got, c.want)
		}
	}
	if got := changeAt(v, diffsLines{}); got != -1 {
		t.Errorf("no lines are of change %d", got)
	}
}

func TestPhoneReviewOffline(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	openDiffsFile(st, sh, tt)
	press(t, tt, "Comment")
	perHub(sh, newDiffsUI).review("th-1").Draft().Set("Later")
	tt.Frame()
	press(t, tt, "Queue comment")
	st.Connection = state.ConnDisconnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	_ = tt.Click("Send Review (1)")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "1 queued inline comment", "Later")

	if len(hub.sent) != 0 {
		t.Errorf("sent %+v", hub.sent)
	}
	st.Connection = state.ConnConnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Send Review (1)")
	if len(hub.sent) != 1 {
		t.Errorf("sent %+v once it is back", hub.sent)
	}
}
