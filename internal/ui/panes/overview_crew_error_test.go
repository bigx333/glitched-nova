package panes_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

func TestOverviewCrewRowTellsWhyItFailed(t *testing.T) {
	const why = "codex initialize: the agent quit with exit status 1: database is locked"
	be := &crewBackend{crew: []protocol.Thread{{
		ID: "thr_7d8674b9", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap", ParentThreadID: "thr_cap",
		Title: "Review the change", Status: protocol.ThreadStatusError, LastError: why,
	}}}
	st, tid := crewCaptainState(be)
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	pump(tt, func() bool { return tt.HasText("Review the change") })
	if tt.HasText(why) {
		t.Fatal("the reason shows before the pointer is over the row")
	}
	// Over the state, as over the title.
	for _, over := range []string{string(protocol.ThreadStatusError), "Review the change"} {
		if err := tt.Hover(over); err != nil {
			t.Fatal(err)
		}
		tt.Advance(2 * time.Second)
		if !tt.HasText(why) {
			t.Errorf("hovering %q does not tell why; texts=%q", over, tt.Texts())
		}
	}
	saveProof(t, "crew-error-hover.png", tt.Image())

	// Another failure, another reason.
	be.mu.Lock()
	be.crew[0].LastError = "Not logged in"
	be.mu.Unlock()
	st.ThreadsSeq++
	st.Touch(state.DomainThreads)
	pump(tt, func() bool { return tt.HasText("Not logged in") })
	if !tt.HasText("Not logged in") {
		t.Errorf("the reason is out of date; texts=%q", tt.Texts())
	}
}
