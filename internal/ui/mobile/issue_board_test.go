package mobile

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// boardPhone is a narrow phone with the board of the Issues tab.
func boardPhone(t *testing.T) (*phoneIssueHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub, st, sh, tt := issuePhone(t)
	st.Issues[0].Assignee, st.Issues[0].LabelIDs = "claude", []string{"l1"}
	st.IssueLabels = []protocol.IssueLabel{{ID: "l1", Name: "Parity"}}
	st.IssueStates = append(st.IssueStates, protocol.IssueState{ID: "backlog", Name: "Backlog", Category: protocol.IssueCategoryBacklog})
	st.Touch(state.DomainData)
	boardTap(t, tt, "Show as a board")
	return hub, st, sh, tt
}

func boardTap(t *testing.T, tt *ui.Tester, labels ...string) {
	t.Helper()
	for _, l := range labels {
		tapByLabel(t, tt, l)
		advanceFrames(tt, 900*time.Millisecond)
	}
}

// chipTap taps the chip of a state, which it first swipes into view.
func chipTap(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	for range 6 {
		r := findRect(t, tt, label)
		mid := r.X + r.W/2
		if mid > 20 && mid < 230 {
			break
		}
		swipe(tt, r.Y+r.H/2, max(-120, min(120, 125-mid)))
	}
	boardTap(t, tt, label)
}

// swipe pulls the board sideways with a finger, by dx.
func swipe(tt *ui.Tester, y, dx float32) {
	x := float32(160) - dx/2
	tt.FingerDown(ui.Point{X: x, Y: y})
	for i := range 6 {
		tt.Advance(16 * time.Millisecond)
		tt.FingerMove(ui.Point{X: x + dx*float32(i+1)/6, Y: y})
	}
	tt.FingerUp(ui.Point{X: x + dx, Y: y})
	advanceFrames(tt, 1200*time.Millisecond)
}

func wantColumn(t *testing.T, sh *Shell, tt *ui.Tester, id, card string) {
	t.Helper()
	if got := sh.issues.board.column.Peek(); got != id {
		t.Fatalf("the column is %q, want %q", got, id)
	}
	if card == "" {
		return
	}
	if r := findRect(t, tt, card); r.X < ScreenMargin-0.5 || r.X > ScreenMargin+0.5 || r.X+r.W > 320 {
		t.Errorf("%s is at %v, not at the margin", card, r)
	}
}

const (
	boardTodo = "CAP-2 Keep the draft of a comment, Todo, None priority"
	boardDone = "CAP-3 Old and finished, Done, None priority"
)

func TestPhoneIssueBoard(t *testing.T) {
	hub, st, sh, tt := boardPhone(t)
	// The states are in the hub's order, and it opens on the first with issues.
	wantColumn(t, sh, tt, "todo", boardTodo)
	last := float32(-1000)
	for _, chip := range []string{"Backlog, 0", "Todo, 1", "In progress, 1", "Done, 1"} {
		if r := findRect(t, tt, chip); r.X <= last {
			t.Errorf("%s is at %v, before the one before it", chip, r)
		} else {
			last = r.X
		}
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("written while the view was built: %v", w)
	}
	// The next column looks in.
	if r := findRect(t, tt, phoneIssueRow); r.X >= 320 || r.X < 290 {
		t.Errorf("the next column starts at %v", r.X)
	}

	swipe(tt, 400, -200)
	wantColumn(t, sh, tt, "doing", phoneIssueRow)
	wantTexts(t, tt, "Parity", "claude", "2", "Old and finished")
	swipe(tt, 400, 200)
	wantColumn(t, sh, tt, "todo", boardTodo)
	chipTap(t, tt, "Done, 1")
	wantColumn(t, sh, tt, "done", boardDone)
	chipTap(t, tt, "Backlog, 0")
	wantColumn(t, sh, tt, "backlog", "")
	wantTexts(t, tt, "No issues here")

	// A move leaves the board where it is.
	chipTap(t, tt, "In progress, 1")
	boardTap(t, tt, "Move CAP-1")
	if sh.issues.open.Peek() != "" {
		t.Fatal("Move opened the issue")
	}
	wantTexts(t, tt, "Move to")
	boardTap(t, tt, "Done")
	if hub.issues[0].StateID != "done" || sh.issues.board.moveSheet.Peek() {
		t.Fatalf("state %q, sheet open %v", hub.issues[0].StateID, sh.issues.board.moveSheet.Peek())
	}
	wantColumn(t, sh, tt, "doing", "")

	// It is where it was left after an issue, the list and a turned phone.
	chipTap(t, tt, "Done, 2")
	boardTap(t, tt, boardDone)
	if sh.issues.open.Peek() != "i3" {
		t.Fatalf("a tap on a card opened %q", sh.issues.open.Peek())
	}
	sh.issues.open.Set("")
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "done", boardDone)
	boardTap(t, tt, "Show as a board")
	wantTexts(t, tt, "CAP-2 · Site")
	boardTap(t, tt, "Show as a board")
	tt.Resize(640, 320)
	advanceFrames(tt, 600*time.Millisecond)
	tt.Resize(320, 640)
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "done", boardDone)

	// A new state before it doesn't move it either.
	st.IssueStates = append(st.IssueStates, protocol.IssueState{ID: "triage", Name: "Triage", Category: protocol.IssueCategoryBacklog, Position: -1})
	st.Touch(state.DomainData)
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "done", boardDone)

	boardTap(t, tt, "New issue")
	if f := sh.issues.forms[sh.issues.formFor.Peek()]; f == nil || f.state.Peek() != "done" {
		t.Errorf("the new issue is not for the column on the screen: %+v", f)
	}
	sh.issues.closeSheets()
	advanceFrames(tt, 600*time.Millisecond)

	// Without issues there is no board, so a new one starts as in the list.
	st.SetIssues([]protocol.Issue{})
	st.Touch(state.DomainData)
	advanceFrames(tt, 600*time.Millisecond)
	boardTap(t, tt, "Create an issue")
	if f := sh.issues.forms[sh.issues.formFor.Peek()]; f == nil || f.state.Peek() != "" {
		t.Errorf("the first issue is for a column that isn't on the screen: %+v", f)
	}
	sh.issues.closeSheets()
	advanceFrames(tt, 600*time.Millisecond)

	// Another hub has other states.
	st.ResetForHubSwitch()
	st.Issues, st.IssueStates = phoneIssues(), phoneIssueStates()
	st.Touch(state.DomainData, state.DomainConnection)
	advanceFrames(tt, 600*time.Millisecond)
	if !sh.issues.board.on.Peek() {
		t.Error("another hub shows the list")
	}
	wantColumn(t, sh, tt, "todo", boardTodo)
}

func TestPhoneIssueBoardFilters(t *testing.T) {
	_, st, sh, tt := boardPhone(t)
	sh.issues.search.Set("finished")
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "todo", "")
	wantTexts(t, tt, "Old and finished", "Todo  0", "Done  1")
	sh.issues.search.Set("nothing has this")
	tt.Frame()
	wantTexts(t, tt, "No issues match")
	boardTap(t, tt, "Show all issues")
	wantTexts(t, tt, "Keep the draft of a comment")

	// The board stays when the last issue that the filters let pass moves away.
	sh.issues.search.Set("finished")
	chipTap(t, tt, "Done, 1")
	sh.issues.filters.state.Set("done")
	advanceFrames(tt, 600*time.Millisecond)
	boardTap(t, tt, "Move CAP-3", "Todo")
	wantColumn(t, sh, tt, "done", "")
	wantTexts(t, tt, "Done  0", "No issues match")
	boardTap(t, tt, "New issue")
	if f := sh.issues.forms[sh.issues.formFor.Peek()]; f == nil || f.state.Peek() != "done" {
		t.Errorf("the new issue is not for the column on the screen: %+v", f)
	}
	sh.issues.closeSheets()
	advanceFrames(tt, 600*time.Millisecond)
	boardTap(t, tt, "Show all issues")
	st.MoveIssue("i3", "done")
	advanceFrames(tt, 600*time.Millisecond)
	chipTap(t, tt, "Todo, 1")

	// By state it is that column alone.
	sh.issues.filters.state.Set("doing")
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "doing", phoneIssueRow)
	if _, ok := tt.Find("Todo, 1"); ok {
		t.Error("the board has a state that is filtered out")
	}
	sh.issues.filters.state.Set("")
	advanceFrames(tt, 600*time.Millisecond)
	wantColumn(t, sh, tt, "doing", phoneIssueRow)

	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	wantTexts(t, tt, "Not connected to the hub. This board may be out of date.")
	st.Connection = state.ConnConnected

	var many []protocol.Issue
	for i := range 90 {
		many = append(many, protocol.Issue{ID: fmt.Sprint("m", i), Code: fmt.Sprint("CAP-", i), Title: fmt.Sprintf("Issue %02d", i), StateID: "done"})
	}
	st.Issues = many
	st.Touch(state.DomainData, state.DomainConnection)
	advanceFrames(tt, 600*time.Millisecond)
	chipTap(t, tt, "Done, 90")
	wantTexts(t, tt, "Issue 29", "60 left")
	wantNoTexts(t, tt, "Issue 30")
	sh.issues.board.lists["done"].ScrollTo(0, 1e6)
	advanceFrames(tt, 200*time.Millisecond)
	boardTap(t, tt, "Show more, 60 left")
	wantTexts(t, tt, "Issue 79", "10 left")
}

func TestPhoneIssueBoardSelected(t *testing.T) {
	hub, _, sh, tt := boardPhone(t)
	p := sh.issues.picking
	at := findRect(t, tt, boardTodo)
	tt.FingerDown(ui.Point{X: at.X + 40, Y: at.Y + at.H/2})
	tt.Advance(800 * time.Millisecond)
	tt.FingerUp(ui.Point{X: at.X + 40, Y: at.Y + at.H/2})
	advanceFrames(tt, 300*time.Millisecond)
	if !p.on.Peek() || !slices.Equal(p.ids.Peek(), []string{"i2"}) {
		t.Fatalf("a long press selects %v %q", p.on.Peek(), p.ids.Peek())
	}
	if _, ok := tt.Find("Move CAP-2"); ok {
		t.Error("a card has Move while issues are selected")
	}
	// All is about the column on the screen, and adds to what is selected. None
	// takes back that column alone. A chip shows its column at once, so that All
	// never selects what is still to come.
	tapByLabel(t, tt, "In progress, 1")
	wantColumn(t, sh, tt, "doing", phoneIssueRow)
	boardTap(t, tt, "Select all shown", "Select none")
	if got := p.ids.Peek(); !slices.Equal(got, []string{"i2"}) {
		t.Fatalf("None left %q", got)
	}
	sh.issues.filters.state.Set("doing")
	advanceFrames(tt, 600*time.Millisecond)
	boardTap(t, tt, "Select all shown", "Select none")
	if got := p.ids.Peek(); !slices.Equal(got, []string{"i2"}) {
		t.Fatalf("None left %q of what a filter hides", got)
	}
	sh.issues.filters.state.Set("")
	advanceFrames(tt, 600*time.Millisecond)
	boardTap(t, tt, "Select all shown")
	if got := p.ids.Peek(); !slices.Equal(got, []string{"i2", "i1"}) {
		t.Fatalf("selected %q", got)
	}
	wantTexts(t, tt, "2 selected")
	boardTap(t, tt, "Change selected issues", "Set status", "Done")
	if hub.issues[0].StateID != "done" || hub.issues[1].StateID != "done" || p.on.Peek() {
		t.Errorf("states %q %q, selecting %v", hub.issues[0].StateID, hub.issues[1].StateID, p.on.Peek())
	}
	boardTap(t, tt, "Select issues")
	if !p.on.Peek() || len(p.ids.Peek()) != 0 {
		t.Errorf("Select: %v %q", p.on.Peek(), p.ids.Peek())
	}
}
