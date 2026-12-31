package thread_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func homeTester(t *testing.T, st *state.AppState) *ui.Tester {
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}, 1280, 900)
	t.Cleanup(tt.Close)
	return tt
}

func homeTestState() (*state.AppState, *mockBackend) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-6",
		Models: []protocol.ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true}},
	}})
	return st, mb
}

// Starters come from real state: one without data is hidden, and a click
// fills the composer without sending anything.
func TestHomeStartersFollowStateAndOnlyFillComposer(t *testing.T) {
	st, mb := homeTestState()
	st.Projects = []protocol.Project{{ID: "p1", Name: "glitched-nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	tt := homeTester(t, st)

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
	st.Touch(state.DomainThreads, state.DomainData)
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
	tt := homeTester(t, st)
	if tt.HasText("Get started") {
		t.Fatal("the checklist shows before the hub said which projects there are")
	}
	threads := st.Threads
	st.Threads, st.ThreadsListed = nil, false
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{})
	st.Touch(state.DomainData, state.DomainThreads)
	tt.Frame()
	if tt.HasText("Get started") {
		t.Fatal("the checklist shows before the hub said which threads there are")
	}
	st.ShowThreads(threads)
	st.Touch(state.DomainThreads)
	tt.Frame()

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

// Nobody knows what a machine lacks that didn't answer the hub.
func TestHomeOfAMachineThatDidNotAnswer(t *testing.T) {
	st, _ := homeTestState()
	st.Hosts = append(st.Hosts, protocol.Host{ID: "attic", Name: "Attic", Enabled: true, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		protocol.Host{ID: "studio", Name: "Studio", Enabled: true, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline})
	st.ShowThreads(nil)
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Answered: []string{"studio"}})
	tt := homeTester(t, st)
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		tt.Frame()
	}
	click("Host: " + st.HostDisplayName(""))
	click("Attic")
	if tt.HasText("Get started") || !tt.HasText("No answer") || !tt.HasText("Projects on Attic don't show. Try again") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Answered: []string{"studio", "attic"}})
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("Get started") || tt.HasText("No answer") {
		t.Fatalf("after it answered: %q", tt.Texts())
	}
}

// A new chat leaves a machine that gets disabled, and says so.
func TestHomeLeavesADisabledMachine(t *testing.T) {
	st, _ := homeTestState()
	st.Hosts = append(st.Hosts, protocol.Host{ID: "attic", Name: "Attic", Enabled: true, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		protocol.Host{ID: "studio", Name: "Studio", Enabled: true, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline})
	tt := homeTester(t, st)
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		tt.Frame()
	}
	hub := st.HostDisplayName("")
	click("Host: " + hub)
	click("Attic")
	if _, ok := tt.Find("Host: Attic"); !ok || len(st.Toasts) != 0 {
		t.Fatalf("toasts %+v; texts=%q", st.Toasts, tt.Texts())
	}
	h, _ := st.HostByID("attic")
	h.Enabled = false
	st.Touch(state.DomainData)
	tt.Frame()
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "Attic is disabled" || st.Toasts[0].Body != "This now runs on "+hub+"." {
		t.Fatalf("toasts %+v", st.Toasts)
	}
	click("Host: " + hub)
	if !tt.HasText("Studio") || tt.HasText("Attic") {
		t.Fatalf("offers %q", tt.Texts())
	}
}
