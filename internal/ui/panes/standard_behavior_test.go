package panes_test

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// DIFF-04. The chip in the open overview changes along with the linked PR.
func TestOverviewNamesEachPullState(t *testing.T) {
	st := overviewFixture()
	tt, _ := renderOverviewFor(t, st, "crew-steer")
	pr := st.Pulls[0]
	for _, status := range []protocol.PullState{protocol.PullStateDraft, protocol.PullStateOpen, protocol.PullStateClosed, protocol.PullStateMerged} {
		pr.State = status
		st.MergePulls([]protocol.PullRequest{pr})
		tt.Frame()
		if status == protocol.PullStateClosed {
			if err := tt.Click("Show 1 merged/closed"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
		}
		if !tt.HasText(pr.Title) || !tt.HasExactText(string(status)) {
			t.Fatalf("want %q with %s, got %q", pr.Title, status, tt.Texts())
		}
	}
}
