package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type phoneTodoHub struct {
	*mockMobileBackend
	todos []protocol.TodoItem
	fail  error
}

func (h *phoneTodoHub) Call(ctx context.Context, method string, params, result any) error {
	if p, ok := params.(protocol.ThreadUpdateParams); ok && p.TodoChange != nil {
		if h.fail != nil {
			return h.fail
		}
		h.todos = p.TodoChange.Apply(h.todos)
		return copyJSON(protocol.Thread{ID: p.ID, Todos: h.todos, TodoChangeDone: true}, result)
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

// todoPhone is a narrow phone in the chat of a thread with todos.
func todoPhone(t *testing.T, todos ...protocol.TodoItem) (*phoneTodoHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be, st, sh, tt := busyPhone(t, true, "")
	hub := &phoneTodoHub{mockMobileBackend: be, todos: todos}
	st.Backend = hub
	st.Threads[0].Todos = slices.Clone(todos)
	st.Notify()
	advanceFrames(tt, 200*time.Millisecond)
	return hub, st, sh, tt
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

func wantChecked(t *testing.T, tt *ui.Tester, title string, want bool) {
	t.Helper()
	box, ok := tt.AccessByRole(ui.RoleCheckBox, title)
	if !ok {
		t.Fatalf("no check box %q; texts=%q", title, tt.Texts())
	}
	if box.Checked != want {
		t.Errorf("%q checked = %v, want %v", title, box.Checked, want)
	}
}

func TestPhoneTodosFollowTheAgent(t *testing.T) {
	_, st, _, tt := todoPhone(t)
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
	wantChecked(t, tt, "Read the code", true)
	wantChecked(t, tt, "Write the fix", false)

	next := someTodos()
	next[1].Status, next[2].Status = "completed", "completed"
	set(next)
	wantChecked(t, tt, "Run the tests", true)
	if !tt.HasText("All done") || !tt.HasText("3/3") {
		t.Errorf("not shown as finished; texts=%q", tt.Texts())
	}
	set(nil)
	if tt.HasText("Run the tests") || !tt.HasText("The agent has no to-dos now.") {
		t.Errorf("a list that is gone still shows; texts=%q", tt.Texts())
	}
}

func TestPhoneTodoTick(t *testing.T) {
	hub, st, _, tt := todoPhone(t, someTodos()...)
	openTodoSheet(t, tt, "To-dos: 1 of 3 done. Write the fix")
	tapByLabel(t, tt, "Run the tests")
	wantChecked(t, tt, "Run the tests", true)
	tapByLabel(t, tt, "Read the code")
	wantChecked(t, tt, "Read the code", false)
	if hub.todos[0].Status != "pending" || hub.todos[2].Status != "completed" {
		t.Errorf("the hub has %+v", hub.todos)
	}

	hub.fail = errors.New("the thread is read-only")
	tapByLabel(t, tt, "Write the fix")
	advanceFrames(tt, 100*time.Millisecond)
	wantChecked(t, tt, "Write the fix", false)
	if st.Threads[0].Todos[1].Status != "in_progress" || !tt.HasText("The change wasn't saved. the thread is read-only") {
		t.Errorf("a failed change: %+v; texts=%q", st.Threads[0].Todos, tt.Texts())
	}
	hub.fail = nil
	tapByLabel(t, tt, "Write the fix")
	advanceFrames(tt, 100*time.Millisecond)
	wantChecked(t, tt, "Write the fix", true)
	if tt.HasText("The change wasn't saved. the thread is read-only") {
		t.Error("the reason stays after a change that was saved")
	}
}

// A Captain, and crew known only from its roster, show their lists too.
func TestPhoneTodosOfCaptainAndCrew(t *testing.T) {
	hub, st, sh, tt := todoPhone(t)
	hub.todos = someTodos()
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Captain", Todos: someTodos()}}
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "far", HostID: "host-boat-1", Title: "Far", Todos: someTodos()}}}
	for id, get := range map[string]func() []protocol.TodoItem{
		"cap": func() []protocol.TodoItem { return st.Captains[0].Todos },
		"far": func() []protocol.TodoItem { return st.CaptainRosters["cap"][0].Todos },
	} {
		hub.todos = someTodos()
		messagesLoaded(st, sh, id)
		sh.openThread(st, id)
		advanceFrames(tt, 200*time.Millisecond)
		openTodoSheet(t, tt, "To-dos: 1 of 3 done. Write the fix")
		tapByLabel(t, tt, "Run the tests")
		if get()[2].Status != "completed" || hub.todos[2].Status != "completed" {
			t.Errorf("%s: shows %+v, the hub has %+v", id, get(), hub.todos)
		}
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
	_, _, _, tt := todoPhone(t, todos...)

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

// A thread without to-dos gets its first one from the menu.
func TestPhoneTodoAddAndDelete(t *testing.T) {
	hub, st, sh, tt := todoPhone(t)
	press(t, tt, "Thread menu")
	pressRow(t, tt, "To-dos")
	wantTexts(t, tt, "The agent has no to-dos now.")
	add := func(title string) {
		t.Helper()
		tapByLabel(t, tt, "New to-do")
		tt.Type(title)
		advanceFrames(tt, 100*time.Millisecond)
		tapByLabel(t, tt, "Save to-do")
		advanceFrames(tt, 200*time.Millisecond)
	}
	if _, ok := tt.Find("New to-do"); ok {
		t.Error("the sheet opens with the keyboard")
	}
	press(t, tt, "Add a to-do")
	add("  ")
	add("Ship it")
	add("Tell the others")
	if len(hub.todos) != 2 || hub.todos[0].Title != "Ship it" || hub.todos[0].Status != "pending" || hub.todos[0].ID == hub.todos[1].ID {
		t.Fatalf("the hub has %+v", hub.todos)
	}
	wantChecked(t, tt, "Tell the others", false)
	tapByLabel(t, tt, "Delete Ship it")
	advanceFrames(tt, 200*time.Millisecond)
	if len(hub.todos) != 1 || hub.todos[0].Title != "Tell the others" {
		t.Fatalf("the hub has %+v", hub.todos)
	}
	wantNoTexts(t, tt, "Ship it")

	// From a list the menu goes to the thread's chat first.
	sh.TodoSheetOpen, sh.ActiveThreadID = false, ""
	sh.Sync()
	sh.openTodos(st, st.Threads[0].ID)
	advanceFrames(tt, 600*time.Millisecond)
	if sh.ActiveThreadID != st.Threads[0].ID {
		t.Error("the to-dos are shown over another screen")
	}
	wantTexts(t, tt, "Tell the others")
}
