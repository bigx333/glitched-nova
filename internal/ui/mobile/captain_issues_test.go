package mobile

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A Captain's menu leads to its issues, an issue opens over them, and Back goes
// the same way.
func TestPhoneCaptainIssues(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	tt.Resize(390, 844)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", Status: protocol.ThreadStatusIdle})
	sh.openThread(st, "cap")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Issues")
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
