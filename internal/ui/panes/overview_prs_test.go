package panes_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type pullsBackend struct {
	state.BaseBackend
	mu     sync.Mutex
	params []protocol.PRListParams
	pulls  []protocol.PullRequest
}

func (b *pullsBackend) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.params = append(b.params, p)
	return protocol.PRListResult{Pulls: append([]protocol.PullRequest(nil), b.pulls...)}, nil
}

func (b *pullsBackend) calls() []protocol.PRListParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.PRListParams(nil), b.params...)
}

func overviewFixture() *state.AppState {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{
		{ID: "cap", Kind: protocol.ThreadKindCaptain, ProjectID: "proj", Title: "Captain", Branch: "glitched-nova/captain",
			CaptainMeta: &protocol.CaptainMeta{CrewIDs: []string{"crew-listed"}}},
		{ID: "crew-steer", CaptainID: "cap", ProjectID: "proj", Title: "Steer crew", Branch: "glitched-nova/51-steered-reply"},
		{ID: "crew-listed", ProjectID: "proj", Title: "Listed crew", Branch: "glitched-nova/60-listed"},
		{ID: "child", ParentThreadID: "cap", Kind: protocol.ThreadKindSubagent, ProjectID: "proj", Title: "Child task", Branch: "glitched-nova/61-child"},
		{ID: "stranger", ProjectID: "proj", Title: "Unrelated thread", Branch: "glitched-nova/70-stranger"},
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	st.Pulls = []protocol.PullRequest{
		// Hub linked by head SHA; remote branch name differs from the worktree branch.
		{ID: "r#51", Number: 51, Title: "Steer reply lands in new message", State: protocol.PullStateOpen,
			HeadBranch: "fix/steer-reply-new-message", LinkedThreadID: "crew-steer", ProjectID: "proj", UpdatedAt: now.Add(-3 * time.Hour)},
		{ID: "r#60", Number: 60, Title: "Listed crew change", State: protocol.PullStateMerged,
			HeadBranch: "glitched-nova/60-listed", ProjectID: "proj", UpdatedAt: now},
		{ID: "r#61", Number: 61, Title: "Child task change", State: protocol.PullStateDraft,
			HeadBranch: "glitched-nova/61-child", ProjectID: "proj", UpdatedAt: now.Add(-time.Hour)},
		{ID: "r#70", Number: 70, Title: "Stranger change", State: protocol.PullStateOpen,
			HeadBranch: "glitched-nova/70-stranger", LinkedThreadID: "stranger", ProjectID: "proj", UpdatedAt: now},
		// Same branch name as a crew, but from another project's repo.
		{ID: "other#9", Number: 9, Title: "Other repo same branch", State: protocol.PullStateOpen,
			HeadBranch: "glitched-nova/60-listed", ProjectID: "proj-other", UpdatedAt: now},
	}
	return st
}

func renderOverviewFor(t *testing.T, st *state.AppState, threadID string) (*ui.Tester, *panes.Manager) {
	t.Helper()
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tab := state.PaneTab{ID: "tab-ov-" + threadID, Kind: state.PaneOverview, Title: "Overview", Closable: true}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		mgr.RenderPane(c, st, threadID, tab, "side", true)
	}, 1100, 1400)
	tt.Frame()
	return tt, mgr
}

func TestOverviewLinkedPRsCaptainSeesCrewPRs(t *testing.T) {
	st := overviewFixture()
	tt, _ := renderOverviewFor(t, st, "cap")

	for _, want := range []string{
		"#51 Steer reply lands in new message", "Steer crew",
		"#60 Listed crew change", "Listed crew",
		"#61 Child task change", "Child task",
	} {
		if !tt.HasText(want) {
			t.Errorf("Captain overview missing %q; texts=%q", want, tt.Texts())
		}
	}
	for _, unwanted := range []string{"#70 Stranger change", "#9 Other repo same branch"} {
		if tt.HasText(unwanted) {
			t.Errorf("Captain overview shows unrelated PR %q", unwanted)
		}
	}

	// Each crew title shows once in its crew/subagent card and once as the
	// PR row's source label.
	texts := tt.Texts()
	for _, label := range []string{"Steer crew", "Listed crew", "Child task"} {
		n := 0
		for _, x := range texts {
			if x == label {
				n++
			}
		}
		if n != 2 {
			t.Errorf("crew label %q appears %d times, want 2 (card + PR row)", label, n)
		}
	}

	// Open and draft PRs sort ahead of merged ones.
	pos := func(s string) int {
		for i, x := range texts {
			if x == s {
				return i
			}
		}
		return -1
	}
	p51, p61, p60 := pos("#51 Steer reply lands in new message"), pos("#61 Child task change"), pos("#60 Listed crew change")
	if !(p61 >= 0 && p51 > p61 && p60 > p51) {
		t.Errorf("want order #61 (draft, newer), #51 (open), #60 (merged); got positions %d %d %d", p61, p51, p60)
	}
}

func TestOverviewLinkedPRsCrewSeesOnlyOwnPRs(t *testing.T) {
	st := overviewFixture()
	tt, _ := renderOverviewFor(t, st, "crew-steer")
	if !tt.HasText("#51 Steer reply lands in new message") {
		t.Fatalf("crew overview missing its SHA-linked PR; texts=%q", tt.Texts())
	}
	for _, unwanted := range []string{"#60 Listed crew change", "#61 Child task change", "#70 Stranger change", "#9 Other repo same branch"} {
		if tt.HasText(unwanted) {
			t.Errorf("crew overview shows another thread's PR %q", unwanted)
		}
	}

	tt, _ = renderOverviewFor(t, st, "stranger")
	if !tt.HasText("#70 Stranger change") || tt.HasText("#51 Steer reply lands in new message") {
		t.Errorf("stranger overview wrong; texts=%q", tt.Texts())
	}
}

func TestOverviewLoadsProjectPullsOnce(t *testing.T) {
	st := overviewFixture()
	st.Pulls = nil
	backend := &pullsBackend{pulls: []protocol.PullRequest{
		{ID: "r#51", Number: 51, Title: "Steer reply lands in new message", State: protocol.PullStateOpen,
			HeadBranch: "fix/steer-reply-new-message", LinkedThreadID: "crew-steer", ProjectID: "proj"},
	}}
	st.Backend = backend
	tt, _ := renderOverviewFor(t, st, "cap")

	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText("#51 Steer reply lands in new message") {
		if time.Now().After(deadline) {
			t.Fatalf("overview never showed fetched PR; texts=%q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	tt.Frame()
	calls := backend.calls()
	if len(calls) != 1 || calls[0].ProjectID != "proj" {
		t.Fatalf("want one pr.list for proj, got %+v", calls)
	}
}
