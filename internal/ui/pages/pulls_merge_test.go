package pages_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// Refresh replaces only the refreshed repo's PRs: other projects' PRs (loaded
// by Overview panes) survive, a PR that dropped out of the refreshed repo's
// list is removed, and the hub's LinkedThreadID is taken as-is.
func TestPullsRefreshReplacesOnlyRefreshedRepo(t *testing.T) {
	bk := newRecordingBackend()
	bk.pullsResult = []protocol.PullRequest{
		{ID: "org/nova#7", RepoFullName: "org/nova", Number: 7, Title: "feat: native full-parity pages (refreshed)", State: protocol.PullStateOpen},
		{ID: "org/nova#100", RepoFullName: "org/nova", Number: 100, Title: "fix: brand new", State: protocol.PullStateOpen, LinkedThreadID: "th-new"},
	}
	st := seedPagesTestStateWithBackend(bk)
	bk.pullsOf = map[string][]protocol.PullRequest{"proj-1": bk.pullsResult}
	bk.pullsErrOf = map[string]error{"proj-2": errors.New("gh: timeout")}
	if i := slices.IndexFunc(st.Pulls, func(p protocol.PullRequest) bool { return p.ID == "org/nova#7" }); i >= 0 {
		st.Pulls[i].LinkedThreadID = "th-stale" // the hub no longer reports this link
	} else {
		t.Fatal("seed state is missing org/nova#7")
	}
	st.Pulls = append(st.Pulls,
		protocol.PullRequest{ID: "org/nova#5", RepoFullName: "org/nova", Number: 5, Title: "gone: dropped from gh", State: protocol.PullStateOpen},
		protocol.PullRequest{ID: "org/docs#3", RepoFullName: "org/docs", Number: 3, Title: "docs: overview-loaded", State: protocol.PullStateOpen, ProjectID: "proj-2", LinkedThreadID: "th-docs"},
	)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)

	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID.Set("")
	tt.Frame()
	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh: %v", err)
	}
	tt.Frame()
	if len(bk.listPulls) == 0 {
		t.Fatalf("expected ListPulls on Refresh")
	}
	byID := func(id string) (protocol.PullRequest, bool) {
		i := slices.IndexFunc(st.Pulls, func(p protocol.PullRequest) bool { return p.ID == id })
		if i < 0 {
			return protocol.PullRequest{}, false
		}
		return st.Pulls[i], true
	}
	if got, ok := byID("org/docs#3"); !ok || got.LinkedThreadID != "th-docs" {
		t.Errorf("Refresh dropped the other project's PR: %+v ok=%v", got, ok)
	}
	if _, ok := byID("org/nova#5"); ok {
		t.Errorf("PR dropped from the refreshed repo's list is still present")
	}
	got, ok := byID("org/nova#7")
	if !ok || got.Title != "feat: native full-parity pages (refreshed)" {
		t.Errorf("Refresh did not update existing PR: %+v ok=%v", got, ok)
	}
	if got.LinkedThreadID != "" {
		t.Errorf("stale link survived refresh: LinkedThreadID=%q", got.LinkedThreadID)
	}
	if got, ok := byID("org/nova#100"); !ok || got.LinkedThreadID != "th-new" || got.ProjectID != "proj-1" {
		t.Errorf("new PR not added with hub link and project tag: %+v ok=%v", got, ok)
	}
}

// A project whose folder is gone is named beside the others' pull requests.
func TestPullsNameAMissingFolder(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	st.StartPullsSync(st.Projects[0].ID)(time.Now(), protocol.PRListResult{MissingFolder: true}, nil)
	st.Pulls = []protocol.PullRequest{{ID: "o/b#1", RepoFullName: "o/b", Number: 1, Title: "Still here", State: protocol.PullStateOpen}}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID.Set("")
	tt.Frame()
	if want := "Not listed, as the project's folder is missing: " + st.Projects[0].Name; !tt.HasText(want) || !tt.HasText("Still here") {
		t.Fatalf("texts=%q", tt.Texts())
	}
}

func TestPullDetailAutopilotUsesLinkedThread(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	for i := range st.Pulls {
		if st.Pulls[i].ID == "org/nova#7" {
			st.Pulls[i].LinkedThreadID = "linked"
		}
	}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	if err := tt.Click("Autopilot"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	calls := bk.callsFor(protocol.MethodPRAutopilotSet)
	if len(calls) != 1 {
		t.Fatal(calls)
	}
	p := calls[0].Params.(protocol.PRAutopilotSetParams)
	if p.ThreadID != "linked" || p.PRNumber != 7 || p.RepoFullName != "org/nova" || p.Enabled == nil || !*p.Enabled {
		t.Fatal(p)
	}
}
