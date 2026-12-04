package pages_test

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// Overview panes merge other projects' PRs into st.Pulls and never refetch;
// the Pulls page Refresh must merge, not replace, or those cards go empty.
func TestPullsRefreshKeepsOtherProjectsPulls(t *testing.T) {
	bk := newRecordingBackend()
	bk.pullsResult = []protocol.PullRequest{
		{ID: "org/nova#7", Number: 7, Title: "feat: native full-parity pages (refreshed)", State: protocol.PullStateOpen},
		{ID: "org/nova#100", Number: 100, Title: "fix: brand new", State: protocol.PullStateOpen},
	}
	st := seedPagesTestStateWithBackend(bk)
	other := protocol.PullRequest{ID: "org/docs#3", Number: 3, Title: "docs: overview-loaded", State: protocol.PullStateOpen, ProjectID: "proj-2", LinkedThreadID: "th-docs"}
	st.Pulls = append(st.Pulls, other)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func(c *ui.Context) { shell.RootView(c, st, routes) }, 1440, 1280)

	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID = ""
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
		t.Fatalf("Refresh dropped the other project's PR: %+v ok=%v", got, ok)
	}
	if got, ok := byID("org/nova#7"); !ok || got.Title != "feat: native full-parity pages (refreshed)" {
		t.Fatalf("Refresh did not update existing PR: %+v ok=%v", got, ok)
	}
	if _, ok := byID("org/nova#100"); !ok {
		t.Fatalf("Refresh did not add new PR")
	}
}
