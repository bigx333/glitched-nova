package thread_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func homeTester(st *state.AppState) *ui.Tester {
	return ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}, 1280, 900)
}

func homeTestState() (*state.AppState, *mockBackend) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-6",
		Models: []protocol.ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true}},
	}})
	return st, mb
}

// Starters come from real state: one without data is hidden, and a click
// fills the composer without sending anything.
func TestHomeStartersFollowStateAndOnlyFillComposer(t *testing.T) {
	st, mb := homeTestState()
	st.Projects = []protocol.Project{{ID: "p1", Name: "glitched-nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	tt := homeTester(st)

	if !tt.HasText("Explain this codebase") {
		t.Fatalf("expected the explain starter; texts=%q", tt.Texts())
	}
	for _, hidden := range []string{"Continue last thread", "Review pull requests", "Jump back in"} {
		if tt.HasText(hidden) {
			t.Fatalf("%q must hide without its data; texts=%q", hidden, tt.Texts())
		}
	}

	st.Threads = []protocol.Thread{{ID: "t1", Kind: protocol.ThreadKindThread, ProjectID: "p1", Title: "Refactor composer", UpdatedAt: time.Now()}}
	st.Pulls = []protocol.PullRequest{{ID: "o/r#7", ProjectID: "p1", Number: 7, Title: "Fix tables", State: protocol.PullStateOpen}}
	st.IssueStates = []protocol.IssueState{{ID: "todo", Category: protocol.IssueCategoryUnstarted}, {ID: "done", Category: protocol.IssueCategoryCompleted}}
	st.Issues = []protocol.Issue{
		{ID: "i1", Code: "NOVA-1", ProjectID: "p1", Title: "Closed but urgent", StateID: "done", Priority: protocol.IssuePriorityUrgent},
		{ID: "i2", Code: "NOVA-2", ProjectID: "p1", Title: "Low", StateID: "todo", Priority: protocol.IssuePriorityLow},
		{ID: "i3", Code: "NOVA-3", ProjectID: "p1", Title: "High", StateID: "todo", Priority: protocol.IssuePriorityHigh},
	}
	st.Sidebar.Open = true
	st.Touch(state.DomainSidebar, state.DomainThreads, state.DomainData)
	tt.Frame()
	if tt.HasText("Jump back in") {
		t.Fatal("recent threads duplicate the visible sidebar")
	}
	st.Sidebar.Open = false
	st.Touch(state.DomainSidebar)
	tt.Frame()
	for _, want := range []string{"Continue last thread", "Review pull requests", "Pick up NOVA-3", "Jump back in", "Refactor composer"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q; texts=%q", want, tt.Texts())
		}
	}

	if err := tt.Click("Review pull requests"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if info, _ := tt.AccessNamed("Ask anything, / for commands, @ for context"); !strings.HasPrefix(info.Value, "Review the open pull requests in glitched-nova:\n- #7 Fix tables") {
		t.Fatalf("expected the starter prompt in the composer, got %q", info.Value)
	}
	if len(mb.createdThreads) != 0 || len(mb.sentMessages) != 0 {
		t.Fatalf("a starter must send nothing; created=%d sent=%d", len(mb.createdThreads), len(mb.sentMessages))
	}

	if err := tt.Click("Open Refactor composer"); err != nil {
		t.Fatal(err)
	}
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != "t1" {
		t.Fatalf("Jump back in must open the thread, got %+v", r)
	}
}

// With no project the setup checklist replaces the starters, shows done
// states from real state, and each row acts through an existing entry point.
func TestHomeSetupChecklist(t *testing.T) {
	st, _ := homeTestState()
	tt := homeTester(st)

	if !tt.HasText("Get started") || !tt.HasText("1 of 3") || tt.HasText("Explain this codebase") {
		t.Fatalf("expected the checklist with the provider step done; texts=%q", tt.Texts())
	}
	if err := tt.Click("Connect a provider"); err != nil {
		t.Fatal(err)
	}
	if r := st.ActiveRoute(); r.Kind != state.RouteSettings || r.Section != "models" {
		t.Fatalf("expected the models settings section, got %+v", r)
	}
}

func TestHomeProjectTasksUseOwningThread(t *testing.T) {
	st, backend := homeTestState()
	st.Projects = []protocol.Project{{ID: "p1", Name: "Sample", RootPath: "/tmp/sample"}}
	st.Threads = []protocol.Thread{
		{ID: "other", ProjectID: "p2", Todos: []protocol.TodoItem{{ID: "1", Title: "Unrelated", Status: "pending"}}},
		{ID: "owner", ProjectID: "p1", Todos: []protocol.TodoItem{{ID: "1", Title: "Review stream", Status: "pending"}}},
	}
	tt := homeTester(st)
	tt.Frame() // the inspector mounts after the workspace is measured
	if tt.HasText("Unrelated") {
		t.Fatal("task from unselected project")
	}
	if err := tt.Click("Toggle Review stream"); err != nil {
		t.Fatalf("%v %q", err, tt.Texts())
	}
	tt.Frame()
	if len(backend.updatedThreads) != 1 || backend.updatedThreads[0].ID != "owner" || backend.updatedThreads[0].Todos == nil || (*backend.updatedThreads[0].Todos)[0].Status != "completed" || !tt.HasText("1 / 1") {
		t.Fatal("task update did not reach its thread and progress indicator")
	}
	backend.updateThreadErr = errors.New("offline")
	if err := tt.Click("Toggle Review stream"); err != nil {
		t.Fatalf("%v %q", err, tt.Texts())
	}
	tt.Frame()
	if st.Threads[1].Todos[0].Status != "completed" || len(st.Toasts) == 0 || st.Toasts[0].Kind != state.ToastError {
		t.Fatal("failed save did not restore the previous task and explain the error")
	}
}

// Home leaving takes its inspector's availability with it, so no other
// route's tab strip offers a rail that is gone.
func TestHomeInspectorAvailabilityEndsWithHome(t *testing.T) {
	st, _ := homeTestState()
	st.Projects = []protocol.Project{{ID: "p1", Name: "Sample", RootPath: "/tmp/sample"}}
	st.Threads = []protocol.Thread{{ID: "owner", ProjectID: "p1"}}
	home := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		ui.Show(home.Get, func() { thread.HomeView(st) })
	}, 1280, 900)
	tt.Frame()
	if !st.Sidebar.HomeInspectorAvailable {
		t.Fatal("wide Home with a project offered no inspector")
	}
	home.Set(false)
	tt.Frame()
	if st.Sidebar.HomeInspectorAvailable {
		t.Fatal("inspector stayed available after Home unmounted")
	}
}
