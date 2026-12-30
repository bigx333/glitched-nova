package mobile

import (
	"errors"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A Captain's menu leads to its issues, an issue opens over them, and Back goes
// the same way.
func TestPhoneCaptainIssues(t *testing.T) {
	hub, st, sh, tt := issuePhone(t)
	tt.Resize(390, 844)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	sh.openThread(st, "cap")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Issues")
	// Issues of others don't mean that the hub's list is there.
	wantTexts(t, tt, "Captain Issues", "Loading issues…")
	wantNoTexts(t, tt, "No Captain issues")
	hub.fail = errors.New("the database is locked")
	refreshIssues(st, sh.issues)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Couldn't load the issues", "the database is locked")
	hub.fail = nil
	tapByLabel(t, tt, "Try again")
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Captain Issues", "No Captain issues", "Issues assigned to this Captain appear here.")

	// It is live, and has those of this Captain only.
	put := time.Now()
	issues := phoneIssues()
	issues[0].CaptainID, issues[2].CaptainID, issues[1].CaptainID = "cap", "cap", "other"
	st.Issues = append(issues, protocol.Issue{ID: "i9", Code: "CAP-9", Title: "Put away", StateID: "todo", CaptainID: "cap", ArchivedAt: &put})
	st.Touch(state.DomainData)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "In progress", "Show the issues on the phone", "CAP-1 · High · Nova", "Done")
	wantNoTexts(t, tt, "Keep the draft of a comment", "Put away", "Old and finished", "Select")
	tapByLabel(t, tt, "Show done, 1")
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Old and finished")

	press(t, tt, phoneIssueRow)
	if sh.issues.open.Peek() != "i1" {
		t.Fatalf("%q is open: %q", sh.issues.open.Peek(), tt.Texts())
	}
	wantTexts(t, tt, "Looking into it.")
	back(tt)
	wantTexts(t, tt, "Captain Issues", "Old and finished")
	back(tt)
	if sh.ActiveThreadID != "cap" {
		t.Errorf("Back leads to %q", sh.ActiveThreadID)
	}

	// The Issues tab is as before: its closed issues still wait for a tap.
	sh.ShowTab(TabIssues)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Keep the draft of a comment", "Select")
	wantNoTexts(t, tt, "Old and finished")
}

func TestOnlyACaptainHasTheIssuesRow(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	for kind, want := range map[protocol.ThreadKind]bool{protocol.ThreadKindCaptain: true, protocol.ThreadKindThread: false} {
		th := protocol.Thread{ID: "t-" + string(kind), Kind: kind, Title: "T", Status: protocol.ThreadStatusIdle}
		st.UpsertThread(th)
		if got := slices.ContainsFunc(threadMenuRows(st, NewShell(), th), func(r threadMenuRow) bool { return r.title == "Issues" }); got != want {
			t.Errorf("%s: the row shows %v", kind, got)
		}
	}
}

// A selection on the Issues tab leaves the rows of a Captain alone.
func TestCaptainIssuesAreNotSelected(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	st.Issues[0].CaptainID = "cap"
	sh.issues.picking.start("i1") // on the Issues tab
	sh.openPage(captainIssuesPage, "cap")
	advanceFrames(tt, 300*time.Millisecond)
	r, ok := tt.Find(phoneIssueRow)
	if !ok {
		t.Fatalf("no row: %q", tt.Texts())
	}
	tapRect(tt, r)
	advanceFrames(tt, 300*time.Millisecond)
	if sh.issues.open.Peek() != "i1" {
		t.Error("a tap doesn't open the issue")
	}
}

// The pages of a thread go with it, also from the way back.
func TestPagesOfADeletedThreadGo(t *testing.T) {
	for _, page := range []PageRef{{captainIssuesPage, "cap"}, {diffsPage, "cap"}, {diffsPage, "cap?a/b.go"}, {filesPage, fileAt{thread: "cap", path: "a:b?.go", file: true}.id()}, {artifactsPage, "cap"}, {linkedPage, "cap"}} {
		for _, covered := range []bool{false, true} {
			_, st, sh, tt := issuePhone(t)
			st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
			sh.openThread(st, "th-1")
			advanceFrames(tt, 100*time.Millisecond)
			sh.openThread(st, "cap")
			advanceFrames(tt, 100*time.Millisecond)
			sh.openPage(page.Key, page.ID)
			advanceFrames(tt, 100*time.Millisecond)
			if covered {
				sh.issues.open.Set("i1")
				advanceFrames(tt, 100*time.Millisecond)
			}
			st.RemoveThread("other")
			if sh.Page != page {
				t.Fatalf("%+v goes with another thread", page)
			}
			st.RemoveThread("cap")
			advanceFrames(tt, 100*time.Millisecond)
			if covered {
				if sh.issues.open.Peek() != "i1" {
					t.Errorf("%+v: the issue over it is gone", page)
				}
				back(tt)
			}
			if sh.ActiveThreadID != "th-1" || sh.issues.open.Peek() != "" {
				t.Errorf("%+v, covered %v: at thread %q, page %+v", page, covered, sh.ActiveThreadID, sh.Page)
			}
		}
	}
}

// An issue and a chat that were opened from such a page stay on the way back.
func TestWhatWasOpenedFromAPageOfADeletedThreadStays(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	wait := func() { advanceFrames(tt, 100*time.Millisecond) }
	sh.openThread(st, "cap")
	wait()
	sh.openPage(captainIssuesPage, "cap")
	wait()
	sh.issues.open.Set("i1")
	wait()
	sh.issues.open.Set("i2") // which i1 relates to
	wait()
	sh.openThread(st, "th-1")
	wait()
	st.RemoveThread("cap")
	wait()
	var way []string
	for range 4 {
		way = append(way, sh.issues.open.Peek()+"/"+sh.ActiveThreadID+"/"+sh.Page.Key)
		back(tt)
	}
	if want := []string{"i2/th-1/", "i2//", "i1//", "//"}; !slices.Equal(way, want) {
		t.Errorf("the way back is %q, want %q", way, want)
	}
}

// What was unfolded is of one hub, as another may have the same IDs.
func TestUnfoldedIssuesAreOfOneHub(t *testing.T) {
	_, _, sh, _ := issuePhone(t)
	sh.issues.more["cap/done"], sh.issues.more["/done"] = issueRowsMore, issueRowsMore
	sh.issues.leaveHub()
	if len(sh.issues.more) != 0 {
		t.Errorf("still unfolded: %v", sh.issues.more)
	}
}
