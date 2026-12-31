package mobile

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// todoPhone is a narrow phone in the chat of a working thread with todos.
func todoPhone(t *testing.T, todos ...protocol.TodoItem) (*state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	_, st, sh, tt := busyPhone(t, true, "")
	st.Threads[0].Todos = slices.Clone(todos)
	st.Threads[0].Status = protocol.ThreadStatusWorking
	st.Notify()
	advanceFrames(tt, 200*time.Millisecond)
	return st, sh, tt
}

func someTodos() []protocol.TodoItem {
	return []protocol.TodoItem{
		{ID: "1", Title: "Read the code", Status: "completed"},
		{ID: "2", Title: "Write the fix", Status: "in_progress"},
		{ID: "3", Title: "Run the tests", Status: "pending"},
	}
}

func openTodoSheet(t *testing.T, tt *ui.Tester, strip string) {
	t.Helper()
	tapByLabel(t, tt, strip)
	advanceFrames(tt, 600*time.Millisecond)
}

// wantTodo checks that title is in the list with that status, and only shown.
func wantTodo(t *testing.T, tt *ui.Tester, title, status string) {
	t.Helper()
	if _, ok := tt.AccessByRole(ui.RoleListItem, title+", "+status); !ok {
		t.Errorf("%q is not shown as %s; texts=%q", title, status, tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleCheckBox, title); ok {
		t.Errorf("%q is a check box", title)
	}
	if _, ok := tt.Find("Delete " + title); ok {
		t.Errorf("the user can delete %q", title)
	}
}

func TestPhoneTodosFollowTheAgent(t *testing.T) {
	st, _, tt := todoPhone(t)
	if tt.HasText("To-dos") {
		t.Fatal("a thread without a list shows one")
	}
	set := func(todos []protocol.TodoItem) {
		// As the app does after the hub tells of a change.
		threads := slices.Clone(st.Threads)
		threads[0].Todos = todos
		st.Threads = threads
		st.Touch(state.DomainThreads)
		advanceFrames(tt, 100*time.Millisecond)
	}
	set(someTodos())
	strip, ok := tt.Find("To-dos: 1 of 3 done. Write the fix")
	if !ok || strip.H < HitMin {
		t.Fatalf("the line above the chat is %v; texts=%q", strip, tt.Texts())
	}
	openTodoSheet(t, tt, "To-dos: 1 of 3 done. Write the fix")
	wantTodo(t, tt, "Read the code", "Done")
	wantTodo(t, tt, "Write the fix", "In progress")
	wantTodo(t, tt, "Run the tests", "Open")
	if _, ok := tt.Find("Add a to-do"); ok {
		t.Error("the user can add a to-do")
	}

	// The run ends and leaves items open.
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	set(someTodos())
	wantTodo(t, tt, "Write the fix", "Open")
	if !tt.HasText("2 left") {
		t.Errorf("the line above the chat looks like work; texts=%q", tt.Texts())
	}

	next := someTodos()
	next[1].Status, next[2].Status = "completed", "completed"
	set(next)
	wantTodo(t, tt, "Run the tests", "Done")
	if tt.HasText("3/3") {
		t.Errorf("the line above the chat stays when everything is done; texts=%q", tt.Texts())
	}
	set(nil)
	if tt.HasText("Run the tests") || !tt.HasText("The agent has no to-dos now.") {
		t.Errorf("a list that is gone still shows; texts=%q", tt.Texts())
	}
}

// A Captain, and crew known only from its roster, show their lists too.
func TestPhoneTodosOfCaptainAndCrew(t *testing.T) {
	st, sh, tt := todoPhone(t)
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Captain", Todos: someTodos()}}
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "far", HostID: "host-boat-1", Title: "Far", Todos: someTodos()}}}
	for _, id := range []string{"cap", "far"} {
		messagesLoaded(st, sh, id)
		sh.openThread(st, id)
		advanceFrames(tt, 200*time.Millisecond)
		openTodoSheet(t, tt, "To-dos: 1 of 3 done. 2 left")
		wantTodo(t, tt, "Run the tests", "Open")
		sh.TodoSheetOpen = false
		sh.Sync()
		advanceFrames(tt, 600*time.Millisecond)
	}
}

func TestPhoneTodosLongList(t *testing.T) {
	var todos []protocol.TodoItem
	for i := range 40 {
		todos = append(todos, protocol.TodoItem{ID: fmt.Sprint(i), Title: fmt.Sprintf("Step %d", i), Status: "pending"})
	}
	long := strings.TrimSpace(strings.Repeat("check every screen again ", 8))
	todos[1].Title = long
	_, _, tt := todoPhone(t, todos...)

	// The keyboard is open: the line, the chat and the composer all fit.
	tt.SetInsets(20, 0, 300, 0)
	advanceFrames(tt, 200*time.Millisecond)
	strip, _ := tt.Find("To-dos: 0 of 40 done. Step 0")
	input, ok := tt.Find("Message")
	if !ok || strip.H < HitMin || overlaps(strip, input) || input.Y+input.H > 340 {
		t.Errorf("with the keyboard open the line is at %v and the input at %v", strip, input)
	}
	tt.SetInsets(20, 0, 34, 0)

	openTodoSheet(t, tt, "To-dos: 0 of 40 done. Step 0")
	first, _ := tt.Find("Step 2")
	wrapped, _ := tt.Find(long)
	if wrapped.H < 3*20 || wrapped.X < 0 || wrapped.X+wrapped.W > 320 || overlaps(first, wrapped) {
		t.Errorf("the long text is at %v, the next at %v", wrapped, first)
	}
	tt.Scroll(ui.Point{X: 160, Y: 500}, 0, 100000)
	advanceFrames(tt, 600*time.Millisecond)
	last, ok := tt.Find("Step 39")
	if !ok || last.Y+last.H > 640-34 {
		t.Errorf("the last item is at %v after scrolling to the end", last)
	}
}

// The menu opens the list, and from a list of threads the thread's chat first.
func TestPhoneTodosFromTheMenu(t *testing.T) {
	st, sh, tt := todoPhone(t)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "To-dos")
	wantTexts(t, tt, "The agent has no to-dos now.")

	sh.TodoSheetOpen, sh.ActiveThreadID = false, ""
	sh.Sync()
	sh.openTodos(st, st.Threads[0].ID)
	advanceFrames(tt, 600*time.Millisecond)
	if sh.ActiveThreadID != st.Threads[0].ID {
		t.Error("the to-dos are shown over another screen")
	}
}
