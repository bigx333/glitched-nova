package shell_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func stillTester(t *testing.T, mode state.SidebarMode) (*state.AppState, *ui.Tester) {
	t.Helper()
	st := seedTestState()
	st.Captains, st.Sidebar.Mode, st.Sidebar.ThreadGrouping = nil, mode, state.GroupFlat
	now := time.Now()
	var threads []protocol.Thread
	for _, id := range []string{"Alpha", "Bravo", "Charlie", "Delta"} {
		threads = append(threads, protocol.Thread{ID: id, Title: id + " task", Status: protocol.ThreadStatusIdle, UpdatedAt: now})
	}
	st.ShowThreads(threads)
	tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); shell.RootView(st, shell.RouteRenderer{}) }, 1280, 820)
	t.Cleanup(tt.Close)
	tt.Frame()
	return st, tt
}

func setStatus(st *state.AppState, tt *ui.Tester, id string, status protocol.ThreadStatus) {
	st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Status = status })
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
}

var away = ui.Point{X: 900, Y: 400}

func TestRowsStayUnderTheMouse(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarHybrid, state.SidebarSplit, state.SidebarModeActivity} {
		t.Run(string(mode), func(t *testing.T) {
			st, tt := stillTester(t, mode)
			aim := center(rowBounds(t, tt, "Bravo task"))
			tt.MoveTo(aim)
			setStatus(st, tt, "Delta", protocol.ThreadStatusWorking)
			st.UpsertThread(protocol.Thread{ID: "new", Title: "Another task", Status: protocol.ThreadStatusIdle})
			st.UpsertThread(protocol.Thread{ID: "sub", Title: "Helper", Kind: protocol.ThreadKindSubagent, ParentThreadID: "Alpha"})
			st.Touch(state.DomainThreads, state.DomainData)
			tt.Frame()
			assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")
			if tt.HasText("Another task") {
				t.Fatal("a new thread came in between")
			}
			ids := shell.VisibleSidebarThreadIDs(st, tt.Now())
			if want := []string{"Alpha", "Bravo", "Charlie", "Delta"}; !slices.Equal(ids, want) {
				t.Fatalf("the keyboard goes by %v, the list shows %v", ids, want)
			}
			tt.ClickAt(aim)
			if r := st.ActiveRoute(); r.ID != "Bravo" {
				t.Fatalf("aimed at Bravo, opened %q", r.ID)
			}

			tt.MoveTo(away)
			tt.Frame()
			if !tt.HasText("Another task") || !tt.HasText("Working") {
				t.Fatalf("the list didn't catch up; texts=%q", tt.Texts())
			}
		})
	}
}

// What the user does to a thread shows at once, and a thread they start too.
func TestRowsTheUserMovesGoAtOnce(t *testing.T) {
	st, tt := stillTester(t, state.SidebarHybrid)
	tt.MoveTo(center(rowBounds(t, tt, "Bravo task")))
	setStatus(st, tt, "Alpha", protocol.ThreadStatusWorking)
	st.UpdateThreadCopies("Charlie", func(th *protocol.Thread) { th.Pinned = true })
	st.Touch(state.DomainThreads)
	tt.Frame()
	assertShown(t, tt, "Charlie task", "Alpha task", "Bravo task", "Delta task")

	st.UpsertThread(protocol.Thread{ID: "mine", Title: "My new task", Status: protocol.ThreadStatusIdle})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "mine"})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("My new task") {
		t.Fatal("the thread that was just started isn't there")
	}
	st.Navigate(state.Route{Kind: state.RouteNew})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("My new task") {
		t.Fatal("the new thread went away again")
	}
	st.UpdateThreadCopies("Bravo", func(th *protocol.Thread) { th.Archived = true })
	st.Touch(state.DomainThreads)
	tt.Frame()
	if tt.HasText("Bravo task") {
		t.Fatal("the archived thread is still there")
	}
	st.UpdateThreadCopies("Bravo", func(th *protocol.Thread) { th.Archived = false })
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("Bravo task") {
		t.Fatal("the thread that was taken out of the archive isn't back")
	}
}

// A mouse left on the list doesn't keep it old.
func TestRowsMoveAgainUnderARestingMouse(t *testing.T) {
	st, tt := stillTester(t, state.SidebarHybrid)
	tt.MoveTo(center(rowBounds(t, tt, "Bravo task")))
	setStatus(st, tt, "Delta", protocol.ThreadStatusWorking)
	assertShown(t, tt, "Alpha task", "Bravo task", "Charlie task", "Delta task")
	tt.Advance(31 * time.Second)
	assertShown(t, tt, "Delta task", "Alpha task", "Bravo task", "Charlie task")
}

func TestSidebarSaysThatThreadsLoad(t *testing.T) {
	st := seedTestState()
	st.Threads, st.Captains = nil, nil
	tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); shell.RootView(st, shell.RouteRenderer{}) }, 1280, 820)
	t.Cleanup(tt.Close)
	if !tt.HasText("Loading threads…") || tt.HasText("No threads yet") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: 100, Y: 300}) // The first list shows also under the mouse.
	st.ShowThreads([]protocol.Thread{{ID: "a", Title: "First task", Status: protocol.ThreadStatusIdle}})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("First task") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	st.ShowThreads(nil)
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("No threads yet") || tt.HasText("Loading threads…") {
		t.Fatalf("texts=%q", tt.Texts())
	}
}

func TestSidebarTimesGoOn(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarHybrid, state.SidebarModeActivity} {
		st, tt := stillTester(t, mode)
		for i := range st.Threads {
			st.Threads[i].UpdatedAt = tt.Now()
		}
		st.Touch(state.DomainThreads)
		tt.Frame()
		if !tt.HasExactText("now") {
			t.Fatalf("%s: texts=%q", mode, tt.Texts())
		}
		tt.Advance(3*time.Minute + time.Second)
		if !tt.HasExactText("3m") || tt.HasExactText("now") {
			t.Errorf("%s: after 3 minutes: %q", mode, tt.Texts())
		}
	}
}

func TestPaletteFindsAThreadByPartOfItsTitle(t *testing.T) {
	st, _ := stillTester(t, state.SidebarHybrid)
	st.ShowThreads([]protocol.Thread{{ID: "x", Title: "Tidy the gap list"}, {ID: "y", Title: "Gather apple listings"}})
	all := func(shell.PaletteItem) bool { return true }
	for query, want := range map[string]string{"gap list": "x", "tidy": "x", "the ga": "x"} {
		if items := shell.PaletteItems(st, query, all); len(items) == 0 || items[0].Route.ID != want {
			t.Errorf("%q: first is %+v", query, items[0].Title)
		}
	}
	if items := shell.PaletteItems(st, "write a parser", all); items[0].ID != "quick-new-thread" {
		t.Errorf("a new prompt: first is %+v", items[0].Title)
	}
}
