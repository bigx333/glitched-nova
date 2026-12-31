package pages_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// DIFF-05. Without a thread of its own, the pull request's failed checks go to a new one.
func TestFailedChecksStartAThread(t *testing.T) {
	bk := newRecordingBackend()
	bk.prChecks = []protocol.PullCheck{{Name: "lint", Status: "completed", Conclusion: "failure"}}
	st := seedPagesTestStateWithBackend(bk)
	st.PullByID("org/nova#7").LinkedThreadID = ""
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	tt.Frame()
	if !tt.HasText("1 check failed") || !tt.HasExactText("lint") || !tt.HasExactText("failure") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	if err := tt.Click("Fix Failed Checks"); err != nil {
		t.Fatal(err)
	}
	if n := len(bk.createThreads); n != 1 || !strings.Contains(bk.createThreads[0].InitialPrompt, "gh pr checks 7 ") {
		t.Fatalf("started %+v", bk.createThreads)
	}
}

// The button goes once the app hears of the pull request's thread, if the
// Autopilot of that is at work.
func TestFixChecksFollowsTheThread(t *testing.T) {
	bk := newRecordingBackend()
	bk.prChecks = []protocol.PullCheck{{Name: "lint", Status: "completed", Conclusion: "failure"}}
	st := seedPagesTestStateWithBackend(bk)
	pr := st.PullByID("org/nova#7")
	pr.LinkedThreadID = "late"
	ap := st.PRAutopilot("late")
	ap.Loaded, ap.Value = true, protocol.PRAutopilot{Enabled: true, PRNumber: pr.Number, RepoFullName: pr.RepoFullName}
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Fix Failed Checks") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	st.Subagents = append(st.Subagents, protocol.Thread{ID: "late"})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if tt.HasText("Fix Failed Checks") {
		t.Fatal("the button is still there")
	}
}
