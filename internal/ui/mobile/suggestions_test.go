package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

func newChatScene(w, h float32) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.startNewThread(g.st)
		g.sh.DraftProjectID = g.st.Projects[0].ID
		g.sh.touch()
		g.tt.Resize(w, h)
	}
}

func newChatPhone(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	sh.startNewThread(st)
	sh.DraftProjectID = "proj-1"
	return be, st, sh, newPhoneTester(st, sh)
}

func starterRow(s thread.HomeStarter) string { return s.Title + ", " + s.Hint }

// The phone offers what the desktop's Home does. A starter fills the composer
// and sends nothing.
func TestPhoneStartersFillTheComposer(t *testing.T) {
	be, st, sh, tt := newChatPhone(t)
	st.Pulls = []protocol.PullRequest{{ID: "o/r#7", ProjectID: "proj-1", Number: 7, Title: "Fix tables", State: protocol.PullStateOpen}}
	st.Issues = []protocol.Issue{{ID: "i", Code: "NOVA-3", ProjectID: "proj-1", Title: "High", Priority: protocol.IssuePriorityHigh}}
	st.Touch(state.DomainData)
	advanceFrames(tt, time.Second)
	starters := thread.HomeStarters(st, &st.Projects[0])
	if len(starters) != 4 {
		t.Fatalf("%d starters", len(starters))
	}
	for _, item := range starters {
		if !hasAccess(tt, starterRow(item)) {
			t.Errorf("no %q in %q", starterRow(item), tt.Texts())
		}
	}
	// pressRow scrolls to the end, so each starter is brought into view here.
	tap := func(i int) {
		t.Helper()
		tt.Scroll(ui.Point{X: 195, Y: 300}, 0, -2000)
		tt.Scroll(ui.Point{X: 195, Y: 300}, 0, 150)
		advanceFrames(tt, 300*time.Millisecond)
		press(t, tt, starterRow(starters[i]))
	}
	tap(1)
	if sh.DraftText != starters[1].Prompt || !sh.ComposerEl.Focused() {
		t.Errorf("the composer has %q, focus %v", sh.DraftText, sh.ComposerEl.Focused())
	}
	tap(3)
	if sh.DraftText != starters[3].Prompt {
		t.Errorf("another starter gives %q", sh.DraftText)
	}
	sh.setDraftText("Mine")
	advanceFrames(tt, time.Second)
	tap(3)
	if want := starters[3].Prompt + "\n\nMine"; sh.DraftText != want {
		t.Errorf("over a text of the user: %q", sh.DraftText)
	}
	tap(1)
	if want := starters[1].Prompt + "\n\nMine"; sh.DraftText != want {
		t.Errorf("another starter over a text of the user: %q", sh.DraftText)
	}
	if len(be.created) != 0 {
		t.Errorf("a starter sent %+v", be.created)
	}
}

func TestPhoneJumpsBackIn(t *testing.T) {
	_, st, sh, tt := newChatPhone(t)
	recent := thread.HomeRecentThreads(st, thread.HomeRecentShown)
	if len(recent) == 0 || !tt.HasText("Jump back in") {
		t.Fatalf("%d threads, texts %q", len(recent), tt.Texts())
	}
	pressRow(t, tt, "View all threads")
	if sh.ActiveTab != TabInbox || sh.ComposingNew || tt.HasText("Jump back in") {
		t.Errorf("tab %d, texts %q", sh.ActiveTab, tt.Texts())
	}
	st.Issues = []protocol.Issue{{ID: "i", Code: "NOVA-3", ProjectID: "proj-1", Title: "High"}}
	sh.issues.open.Set("i")
	sh.startNewThread(st)
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "View all threads")
	if sh.issues.open.Peek() != "" || !tt.HasText("Inbox") {
		t.Errorf("shows the issue again: %q", tt.Texts())
	}

	tt.Resize(320, 568)
	sh.startNewThread(st)
	advanceFrames(tt, time.Second)
	tt.Scroll(ui.Point{X: 160, Y: 200}, 0, 2000)
	advanceFrames(tt, time.Second)
	left := sh.ChatScroll.Y()
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, threadDisplayTitle(recent[0])+", ") {
			pressRow(t, tt, a.Name)
			break
		}
	}
	if sh.ActiveThreadID != recent[0].ID {
		t.Errorf("opened %q, want %q", sh.ActiveThreadID, recent[0].ID)
	}
	if tt.HasText("Jump back in") {
		t.Error("a thread shows suggestions")
	}
	back(tt)
	advanceFrames(tt, time.Second)
	if got := sh.ChatScroll.Y(); left == 0 || got != left || !sh.ComposingNew {
		t.Errorf("back at %v, left at %v", got, left)
	}
}

func TestPhoneGetsStarted(t *testing.T) {
	_, st, sh, tt := newChatPhone(t)
	st.Projects, st.Threads = nil, nil
	sh.DraftHostID, sh.DraftProjectID = "host-boat-1", ""
	st.Touch(state.DomainData, state.DomainThreads)
	advanceFrames(tt, time.Second)
	if tt.HasText("Get started") {
		t.Error("says what is missing before the hub has answered")
	}
	st.ProjectsListed = true
	st.Touch(state.DomainData)
	advanceFrames(tt, time.Second)
	if !tt.HasText("Get started") || !tt.HasText("0 of 3") || tt.HasText("Explain this codebase") {
		t.Fatalf("texts %q", tt.Texts())
	}
	pressRow(t, tt, "Start a thread, Describe a task in the composer")
	if !sh.ComposerEl.Focused() {
		t.Error("the composer has no focus")
	}
	pressRow(t, tt, "Add a project, Point Nova at a folder or a git repository")
	if !sh.ProjectSheetOpen || sh.addingProject || sh.DraftHostID != "host-boat-1" {
		t.Errorf("no sheet to add a project to the chat's machine, %q", sh.DraftHostID)
	}
	sh.ProjectSheetOpen = false
	sh.projectSheetSig.Set(false)
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Connect a provider, Sign in to a coding agent CLI")
	if sh.Page.Key != settingsPage("models") {
		t.Errorf("opened %+v", sh.Page)
	}
}

// Without a project, the starters are about the first one, as on the desktop, and
// put the chat into it.
func TestPhoneStarterPicksItsProject(t *testing.T) {
	_, st, sh, tt := newChatPhone(t)
	sh.DraftProjectID = ""
	sh.touch()
	advanceFrames(tt, time.Second)
	starters := thread.HomeStarters(st, &st.Projects[0])
	press(t, tt, starterRow(starters[0]))
	if sh.DraftProjectID != "" {
		t.Errorf("continuing a thread picks %q", sh.DraftProjectID)
	}
	pressRow(t, tt, starterRow(starters[len(starters)-1]))
	if p := sh.newThreadParams(st); p.ProjectID != "proj-1" || sh.DraftText != starters[len(starters)-1].Prompt {
		t.Errorf("starts %+v with %q", p, sh.DraftText)
	}
}

// The suggestions take the room that is left, and scroll.
func TestSuggestionsLeaveTheComposerWhole(t *testing.T) {
	_, st, _, tt := newChatPhone(t)
	composer := func(size [2]float32) ui.Rect {
		t.Helper()
		for _, name := range []string{"Message", "Send message"} {
			a, ok := tt.AccessNamed(name)
			if r := a.Bounds; !ok || r.Empty() || r != a.UnclippedBounds || r.Y+r.H > size[1] {
				t.Errorf("at %v %q shows %v of %v", size, name, r, a.UnclippedBounds)
			}
		}
		a, _ := tt.AccessNamed("Message")
		return a.Bounds
	}
	few := st.Threads
	many := append(slices.Clone(few), protocol.Thread{ID: "x", Title: "X"}, protocol.Thread{ID: "y", Title: "Y"})
	for _, size := range [][2]float32{{320, 568}, {320, 640}, {390, 400}} { // the last as over a keyboard
		tt.Resize(size[0], size[1])
		var at []ui.Rect
		for _, threads := range [][]protocol.Thread{nil, many} {
			st.Threads = threads
			st.Touch(state.DomainThreads)
			advanceFrames(tt, time.Second)
			at = append(at, composer(size))
		}
		if at[0] != at[1] {
			t.Errorf("at %v the composer moves from %v to %v", size, at[0], at[1])
		}
	}
}
