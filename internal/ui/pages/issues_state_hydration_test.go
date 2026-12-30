package pages_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

const issueStatesLoadingText = "Loading workflow states…"

func daemonIssueStates() []protocol.IssueState {
	return []protocol.IssueState{
		{ID: "state_backlog", Name: "Backlog", Category: protocol.IssueCategoryBacklog, Color: "#6B7280", Position: 0},
		{ID: "state_todo", Name: "Todo", Category: protocol.IssueCategoryUnstarted, Color: "#3B82F6", Position: 1, IsDefault: true},
		{ID: "state_done", Name: "Done", Category: protocol.IssueCategoryCompleted, Color: "#10B981", Position: 2},
	}
}

func newIssuesStateTester(t *testing.T, st *state.AppState) (*pages.Pages, *ui.Tester) {
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	return pg, tt
}

func submitNewIssue(t *testing.T, bk *recordingBackend, pg *pages.Pages, tt *ui.Tester, title string) protocol.IssueCreateParams {
	t.Helper()
	before := len(bk.callsFor(protocol.MethodIssueCreate))
	pg.Issues.NewModalOpen.Set(true)
	pg.Issues.NewTitle.Set(title)
	tt.Frame()
	if err := tt.Click("Create Issue"); err != nil {
		t.Fatalf("click Create Issue: %v", err)
	}
	calls := bk.callsFor(protocol.MethodIssueCreate)
	if len(calls) != before+1 {
		t.Fatalf("expected one new issue.create call, got %d total (was %d)", len(calls), before)
	}
	params, ok := calls[len(calls)-1].Params.(protocol.IssueCreateParams)
	if !ok {
		t.Fatalf("issue.create params have type %T", calls[len(calls)-1].Params)
	}
	return params
}

func TestIssuesCreateBeforeHydrationSendsEmptyStateID(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.IssueStates = nil
	pg, tt := newIssuesStateTester(t, st)

	st.Navigate(state.Route{Kind: state.RouteIssues})
	tt.Frame()

	params := submitNewIssue(t, bk, pg, tt, "Pre-hydration issue")
	if params.StateID != "" {
		t.Fatalf("issue.create before hydration sent StateID %q, want \"\" (daemon default)", params.StateID)
	}

	if err := tt.Click("Board"); err != nil {
		t.Fatalf("click Board view mode: %v", err)
	}
	tt.Frame()
	if !tt.HasText(issueStatesLoadingText) {
		t.Fatalf("Board view before hydration should show %q; texts=%q", issueStatesLoadingText, tt.Texts())
	}
}

func TestIssuesCreateAfterHydrationSendsDaemonDefaultStateID(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.IssueStates = nil
	pg, tt := newIssuesStateTester(t, st)

	st.Navigate(state.Route{Kind: state.RouteIssues})
	tt.Frame()

	st.IssueStates = daemonIssueStates()
	st.Touch(state.DomainData)
	tt.Frame()

	params := submitNewIssue(t, bk, pg, tt, "Hydrated issue")
	if params.StateID != "state_todo" {
		t.Fatalf("issue.create after hydration sent StateID %q, want %q", params.StateID, "state_todo")
	}
}

func TestIssuesRemovedStateResetsModalAndFilter(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.IssueStates = daemonIssueStates()
	pg, tt := newIssuesStateTester(t, st)

	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.NewStateID.Set("state_done")
	pg.Issues.StateFilter.Set("state_done")
	tt.Frame()
	if !tt.HasText("State: Done") {
		t.Fatalf("expected State filter to show Done; texts=%q", tt.Texts())
	}

	// State deletion: state_done disappears from the hydrated list.
	st.IssueStates = daemonIssueStates()[:2]
	st.Touch(state.DomainData)
	tt.Frame()
	if pg.Issues.StateFilter.Peek() != "" {
		t.Fatalf("State filter kept deleted state %q, want \"\" (All states)", pg.Issues.StateFilter.Peek())
	}
	if tt.HasText("State: state_done") {
		t.Fatalf("State filter still renders deleted state ID; texts=%q", tt.Texts())
	}
	params := submitNewIssue(t, bk, pg, tt, "After delete")
	if params.StateID != "state_todo" {
		t.Fatalf("issue.create after deletion sent StateID %q, want %q", params.StateID, "state_todo")
	}

	// Hub switch: the new hub has not hydrated its states yet.
	pg.Issues.NewStateID.Set("state_backlog")
	pg.Issues.StateFilter.Set("state_backlog")
	st.IssueStates = nil
	st.Touch(state.DomainData)
	tt.Frame()
	if pg.Issues.StateFilter.Peek() != "" {
		t.Fatalf("State filter kept old hub state %q, want \"\"", pg.Issues.StateFilter.Peek())
	}
	params = submitNewIssue(t, bk, pg, tt, "After hub switch")
	if params.StateID != "" {
		t.Fatalf("issue.create after hub switch sent StateID %q, want \"\"", params.StateID)
	}
	assertReactiveHygiene(t, tt)
}

func TestIssuesSettingsStatesBeforeHydrationShowsLoading(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.IssueStates = nil
	_, tt := newIssuesStateTester(t, st)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "issue-states"})
	tt.Frame()

	if st.IssueStates != nil {
		t.Fatalf("Settings -> Issue states mutated st.IssueStates before hydration: %+v", st.IssueStates)
	}
	if !tt.HasText(issueStatesLoadingText) {
		t.Fatalf("expected %q in Settings -> Issue states; texts=%q", issueStatesLoadingText, tt.Texts())
	}
	if tt.HasText("In Progress") || tt.HasText("Canceled") {
		t.Fatalf("Settings -> Issue states rendered fake fallback states; texts=%q", tt.Texts())
	}
}
