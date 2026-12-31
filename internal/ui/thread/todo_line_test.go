package thread_test

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestTodoLineAboveTheComposer(t *testing.T) {
	tt, st := shellRunChatTester(t, "t", nil)
	set := func(status protocol.ThreadStatus, todos ...protocol.TodoItem) {
		st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Status, th.Todos = status, todos })
		tt.Frame()
	}
	one, two := protocol.TodoItem{Title: "One", Status: "completed"}, protocol.TodoItem{Title: "Two", Status: "in_progress"}
	if tt.HasText("To-dos") {
		t.Error("a thread without a list has the line")
	}
	set(protocol.ThreadStatusWorking, one, two)
	if _, ok := tt.Find("To-dos: 1 of 2 done. Two"); !ok {
		t.Fatalf("no line while the agent works; texts=%q", tt.Texts())
	}
	set(protocol.ThreadStatusIdle, one, two)
	st.ToggleRightPane("t")
	tt.Frame()
	if err := tt.Click("To-dos: 1 of 2 done. 1 left"); err != nil {
		t.Fatal(err)
	}
	if l := st.LayoutForThread("t"); l.HiddenSide != nil || l.Root.FindNode(l.ActivePaneID).ActiveTab().Kind != state.PaneOverview {
		t.Error("a click doesn't open the Overview tab")
	}
	set(protocol.ThreadStatusIdle, one, one)
	if tt.HasText("To-dos") {
		t.Error("the line stays when everything is done")
	}

	// Crew that only its Captain's roster has.
	st.Threads = nil
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "t", Status: protocol.ThreadStatusIdle, Todos: []protocol.TodoItem{one, two}}}}
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("1 left") {
		t.Errorf("no line for crew from a roster; texts=%q", tt.Texts())
	}
}
