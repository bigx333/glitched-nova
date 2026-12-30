package pages

import (
	"errors"
	"testing"

	"glitched-nova/internal/ui/state"
)

// The page says that there are no issues only once the hub said so.
func TestIssuesPageTellsNoneFromNotRead(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SetViewMode(0)
	for _, step := range []struct {
		do   func()
		want string
	}{
		{func() {}, "Loading issues…"},
		{func() { st.IssuesFailed(errors.New("the database is locked")) }, "the database is locked"},
		{func() { st.SetIssues(nil) }, "No known issues"},
	} {
		step.do()
		st.Touch(state.DomainData)
		frames(tt)
		for _, text := range []string{"Loading issues…", "the database is locked", "No known issues"} {
			if tt.HasText(text) != (text == step.want) {
				t.Errorf("want only %q; texts=%q", step.want, tt.Texts())
			}
		}
	}
}
