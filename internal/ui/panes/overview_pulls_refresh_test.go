package panes

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// scriptedPullsBackend answers pr.list with the current pulls or error, and
// can hold calls until released.
type scriptedPullsBackend struct {
	state.BaseBackend
	mu    sync.Mutex
	calls int
	pulls []protocol.PullRequest
	err   error
	gate  chan struct{}
}

func (b *scriptedPullsBackend) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	b.mu.Lock()
	b.calls++
	gate, pulls, err := b.gate, slices.Clone(b.pulls), b.err
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if err != nil {
		return protocol.PRListResult{}, err
	}
	return protocol.PRListResult{Pulls: pulls}, nil
}

func (b *scriptedPullsBackend) set(fn func(b *scriptedPullsBackend)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn(b)
}

func (b *scriptedPullsBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func testPull(state protocol.PullState) protocol.PullRequest {
	return protocol.PullRequest{ID: "r#7", RepoFullName: "o/r", Number: 7, Title: "Feature", State: state, LinkedThreadID: "t1"}
}

type overviewRefreshHarness struct {
	t       *testing.T
	st      *state.AppState
	backend *scriptedPullsBackend
	m       *Manager
	tt      *ui.Tester
	ctx     *ui.Context
	// visible lists the threads whose Overview renders, side by side.
	visible *ui.Signal[[]string]
}

// newOverviewRefreshHarness renders t1's Overview (t1 and t2 share project
// "proj") over a backend answering an open PR #7 linked to t1. setup, when
// given, adjusts the backend before the first frame fetches.
func newOverviewRefreshHarness(t *testing.T, setup ...func(b *scriptedPullsBackend)) *overviewRefreshHarness {
	t.Helper()
	return newOverviewRefreshHarnessShowing(t, []string{"t1"}, setup...)
}

// newOverviewRefreshHarnessShowing is newOverviewRefreshHarness with the
// given threads' Overviews visible at the first frame.
func newOverviewRefreshHarnessShowing(t *testing.T, visible []string, setup ...func(b *scriptedPullsBackend)) *overviewRefreshHarness {
	t.Helper()
	h := &overviewRefreshHarness{t: t, visible: ui.NewSignalFunc(visible, nil)}
	h.st = state.NewAppState(nil)
	h.st.Threads = testThreads()
	h.backend = &scriptedPullsBackend{pulls: []protocol.PullRequest{testPull(protocol.PullStateOpen)}}
	for _, fn := range setup {
		fn(h.backend)
	}
	h.st.Backend = h.backend
	h.m = NewManager()
	t.Cleanup(h.m.Close)
	tab := state.PaneTab{ID: "ov", Kind: state.PaneOverview, Title: "Overview"}
	h.tt = ui.NewTester(func() {
		h.ctx = ui.Current()
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Row().Key("panes").Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.For(h.visible.Get, func(id string) string { return id }, func(id string) {
				h.m.RenderPane(h.st, id, tab, "side", true).Key(id)
			})
		})
	}, 1800, 900)
	t.Cleanup(h.tt.Close)
	return h
}

func testThreads() []protocol.Thread {
	return []protocol.Thread{
		{ID: "t1", ProjectID: "proj", Title: "Thread"},
		{ID: "t2", ProjectID: "proj", Title: "Other"},
	}
}

func (h *overviewRefreshHarness) show(ids ...string) {
	h.visible.Set(ids)
	h.tt.Frame()
}

func (h *overviewRefreshHarness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
		h.tt.Frame()
	}
}

// settle lets any fetch started by the last frame land, without advancing the clock.
func (h *overviewRefreshHarness) settle() {
	for range 10 {
		time.Sleep(5 * time.Millisecond)
		h.tt.Frame()
	}
}

func (h *overviewRefreshHarness) wantCalls(n int, what string) {
	h.t.Helper()
	h.settle()
	if got := h.backend.count(); got != n {
		h.t.Fatalf("%s: %d pr.list calls, want %d", what, got, n)
	}
}

// advanceTo moves the clock to off past at; negative off stops short of it.
// Answers are stamped when they land, so tests time from those stamps.
func (h *overviewRefreshHarness) advanceTo(at time.Time, off time.Duration) {
	h.tt.Advance(at.Add(off).Sub(h.ctx.Now()))
}

// sinceFetch moves the clock to d (plus off) after the project's last success.
func (h *overviewRefreshHarness) sinceFetch(d, off time.Duration) {
	h.advanceTo(h.st.ProjectPullsSync("proj").FetchedAt.Add(d), off)
}

func (h *overviewRefreshHarness) pullState() protocol.PullState {
	for _, pr := range h.st.Pulls {
		if pr.ID == "r#7" {
			return pr.State
		}
	}
	return ""
}

func (h *overviewRefreshHarness) loadOpen() {
	h.t.Helper()
	h.waitFor("first load", func() bool { return h.tt.HasText("#7 Feature") })
	h.wantCalls(1, "first load")
}

func (h *overviewRefreshHarness) setPull(state protocol.PullState) {
	h.backend.set(func(b *scriptedPullsBackend) { b.pulls = []protocol.PullRequest{testPull(state)} })
}

func TestOverviewLinkedPRsRefreshMovesMergedPR(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()
	if h.tt.HasText("Show 1 merged/closed") {
		t.Fatal("open PR rendered in the merged/closed group")
	}

	h.setPull(protocol.PullStateMerged)
	h.sinceFetch(overviewPullsRefreshInterval, -time.Second)
	h.wantCalls(1, "before the interval")
	// The pane asked for its own frame at the interval: no other input comes.
	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for h.backend.count() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("no refresh at the interval without outside frames")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.waitFor("merged PR to leave the open list", func() bool { return h.tt.HasText("Show 1 merged/closed") })
	if got := h.pullState(); got != protocol.PullStateMerged {
		t.Fatalf("pull state = %q, want merged", got)
	}
	h.wantCalls(2, "after the interval")
}

func TestOverviewLinkedPRsRefreshOnReshow(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.show()
	h.setPull(protocol.PullStateMerged)
	h.tt.Advance(10 * time.Minute)
	h.wantCalls(1, "pane hidden")
	h.show("t1")
	h.waitFor("re-show refresh", func() bool { return h.pullState() == protocol.PullStateMerged })
	h.wantCalls(2, "after re-show")

	// Re-showing inside the refresh interval, once the last fetch is not fresh, still refreshes.
	h.show()
	h.setPull(protocol.PullStateClosed)
	h.sinceFetch(overviewPullsReshowMinAge, time.Second)
	h.show("t1")
	h.waitFor("re-show refresh inside the interval", func() bool { return h.pullState() == protocol.PullStateClosed })
	h.wantCalls(3, "second re-show")
}

func TestOverviewLinkedPRsRapidSwitchFetchesOnce(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.show("t2")
	h.tt.Advance(2 * time.Second)
	h.show("t1")
	h.tt.Advance(2 * time.Second)
	h.show("t2")
	h.show("t1")
	h.wantCalls(1, "switching threads of one project inside the re-show window")
}

func TestOverviewLinkedPRsTwoPanesShareOneFetch(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.show("t1", "t2")
	h.waitFor("first load", func() bool { return h.tt.HasText("#7 Feature") })
	h.wantCalls(1, "two panes, first load")

	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	h.wantCalls(2, "two panes, one interval")
}

func TestOverviewLinkedPRsReshowJoinsInFlightFetch(t *testing.T) {
	gate := make(chan struct{})
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) { b.gate = gate })
	h.waitFor("first fetch to start", func() bool { return h.backend.count() == 1 })

	h.show()
	h.show("t1")
	h.show("t2")
	h.wantCalls(1, "re-show during the fetch")
	close(gate)
	h.show("t1")
	h.waitFor("first load", func() bool { return h.tt.HasText("#7 Feature") })
	h.wantCalls(1, "after the fetch")
}

func TestOverviewLinkedPRsDropsPRMissingFromList(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.backend.set(func(b *scriptedPullsBackend) { b.pulls = nil })
	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	h.waitFor("PR missing from the list to leave the card", func() bool { return !h.tt.HasText("#7 Feature") })
	if h.pullState() != "" {
		t.Fatalf("PR missing from pr.list kept in state: %+v", h.st.Pulls)
	}
}

func TestOverviewLinkedPRsDroppedLinkLeavesCard(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.backend.set(func(b *scriptedPullsBackend) {
		pr := testPull(protocol.PullStateOpen)
		pr.LinkedThreadID = ""
		b.pulls = []protocol.PullRequest{pr}
	})
	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	h.waitFor("unlinked PR to leave t1's card", func() bool { return !h.tt.HasText("#7 Feature") })
}

func TestOverviewLinkedPRsKeepsPRCreatedDuringFetch(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	gate := make(chan struct{})
	h.backend.set(func(b *scriptedPullsBackend) { b.gate = gate })
	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	h.waitFor("refresh to start", func() bool { return h.backend.count() == 2 })

	// Created while that list was in flight; the list predates it. The
	// lists after it include the new PR.
	created := protocol.PullRequest{ID: "r#8", RepoFullName: "o/r", Number: 8, Title: "Fresh", State: protocol.PullStateOpen, LinkedThreadID: "t1"}
	h.st.AddCreatedPull(created)
	h.backend.set(func(b *scriptedPullsBackend) { b.gate = nil; b.pulls = []protocol.PullRequest{created} })
	close(gate)
	// The stale answer keeps #8, and a fresh list follows at once and replaces.
	h.waitFor("fresh list to replace", func() bool { return !h.tt.HasText("#7 Feature") })
	if !h.tt.HasText("#8 Fresh") {
		t.Fatal("PR created during a pr.list fetch was dropped")
	}
	h.wantCalls(3, "stale list, then one fresh list")
}

func TestOverviewLinkedPRsNoRefreshWhileWindowInactive(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.tt.SetWindowActive(false)
	h.setPull(protocol.PullStateMerged)
	h.tt.Advance(10 * time.Minute)
	h.wantCalls(1, "window inactive")
	if h.tt.FrameRequested() {
		t.Fatal("inactive window still has a frame scheduled")
	}

	h.tt.SetWindowActive(true)
	h.waitFor("refresh on activation", func() bool { return h.pullState() == protocol.PullStateMerged })
}

// A pane shown while the window is inactive still counts as shown anew once
// the window is activated.
func TestOverviewLinkedPRsReshowWhileInactiveRefreshesOnActivation(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.show()
	h.setPull(protocol.PullStateMerged)
	h.sinceFetch(overviewPullsReshowMinAge, 5*time.Second)
	h.tt.SetWindowActive(false)
	h.show("t1")
	h.wantCalls(1, "shown while inactive")
	h.tt.SetWindowActive(true)
	h.waitFor("re-show refresh on activation", func() bool { return h.pullState() == protocol.PullStateMerged })
	h.wantCalls(2, "after activation")
}

// An Overview opened while the window is inactive (launched in the
// background, a second window) still loads once, says it is loading rather
// than empty meanwhile, and schedules nothing more until activation.
func TestOverviewLinkedPRsInitialLoadWhileInactive(t *testing.T) {
	gate := make(chan struct{})
	h := newOverviewRefreshHarnessShowing(t, nil, func(b *scriptedPullsBackend) { b.gate = gate })
	h.tt.SetWindowActive(false)
	h.show("t1")
	h.waitFor("initial fetch while inactive", func() bool { return h.backend.count() == 1 })
	if h.tt.HasText("No pull requests linked to this branch.") {
		t.Fatal("card claims no linked PRs while the first fetch is in flight")
	}
	if !h.tt.HasText(overviewPullsLoadingText) {
		t.Fatalf("card does not say it is loading; texts=%q", h.tt.Texts())
	}

	close(gate)
	h.waitFor("linked PR without activation", func() bool { return h.tt.HasText("#7 Feature") })
	if h.tt.FrameRequested() {
		t.Fatal("inactive window scheduled a refresh after the initial load")
	}
	h.tt.Advance(10 * time.Minute)
	h.wantCalls(1, "inactive after the initial load")
}

// A first load that fails while the window is inactive says so, and is not
// retried until activation: only the first attempt skips the window check.
func TestOverviewLinkedPRsFailedInitialLoadWhileInactive(t *testing.T) {
	h := newOverviewRefreshHarnessShowing(t, nil, func(b *scriptedPullsBackend) {
		b.err = protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh down", true)
	})
	h.tt.SetWindowActive(false)
	h.show("t1")
	h.waitFor("failed first load", func() bool { return h.st.ProjectPullsSync("proj").Failures == 1 })
	h.settle()
	if h.tt.HasText("No pull requests linked to this branch.") || !h.tt.HasText(overviewPullsFailedText) {
		t.Fatalf("failed first load not reported; texts=%q", h.tt.Texts())
	}

	h.advanceTo(h.st.ProjectPullsSync("proj").RetryAt, 10*time.Second)
	h.wantCalls(1, "retry while inactive")
	if h.tt.FrameRequested() {
		t.Fatal("inactive window scheduled a retry")
	}

	h.backend.set(func(b *scriptedPullsBackend) { b.err = nil })
	h.tt.SetWindowActive(true)
	h.waitFor("retry on activation", func() bool { return h.tt.HasText("#7 Feature") })
}

func TestOverviewLinkedPRsRefreshBacksOffOnError(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.backend.set(func(b *scriptedPullsBackend) {
		b.err = protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh down", true)
	})
	h.sinceFetch(overviewPullsRefreshInterval, time.Second)
	h.waitFor("failed refresh", func() bool { return h.backend.count() == 2 })
	h.settle()

	h.advanceTo(h.st.ProjectPullsSync("proj").RetryAt, -time.Second)
	h.wantCalls(2, "during backoff")

	h.backend.set(func(b *scriptedPullsBackend) {
		b.err = nil
		b.pulls = []protocol.PullRequest{testPull(protocol.PullStateClosed)}
	})
	h.advanceTo(h.st.ProjectPullsSync("proj").RetryAt, time.Second)
	h.waitFor("retry after backoff", func() bool { return h.pullState() == protocol.PullStateClosed })
	h.wantCalls(3, "after backoff")
}

func TestOverviewLinkedPRsHiddenFailureDoesNotDelayReshow(t *testing.T) {
	gate := make(chan struct{})
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) {
		b.gate = gate
		b.err = protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh down", true)
	})
	h.waitFor("first fetch to start", func() bool { return h.backend.count() == 1 })

	// The fetch fails while the pane is hidden; its backoff runs from then.
	h.show()
	close(gate)
	h.settle()
	h.backend.set(func(b *scriptedPullsBackend) { b.gate = nil; b.err = nil })
	h.tt.Advance(state.PullsRetryDelay(1) + 25*time.Second)
	h.show("t1")
	h.waitFor("re-show fetch", func() bool { return h.tt.HasText("#7 Feature") })
	h.wantCalls(2, "re-show after a hidden failure")
}

// askedAgainWhenShown: the user may have signed in to gh meanwhile, so looking
// at an Overview again asks again, but not each time.
func (h *overviewRefreshHarness) askedAgainWhenShown() {
	h.t.Helper()
	for range 2 {
		h.show()
		h.show("t1")
		h.waitFor("asking again", func() bool { return h.backend.count() == 2 })
		h.settle()
	}
	h.wantCalls(2, "shown twice in a minute")
}

func TestOverviewLinkedPRsPermanentErrorStopsRetrying(t *testing.T) {
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) { b.err = protocol.NewRPCError(protocol.ErrCodeUnauthorized, "no", false) })
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()

	h.tt.Advance(time.Hour)
	h.wantCalls(1, "permanent error")
	h.askedAgainWhenShown()
}

// gh missing, signed out or without a GitHub remote reaches the client as
// non-retryable unavailable: the poll stops rather than retrying every
// 2m, until an Overview is looked at again.
func TestOverviewLinkedPRsGHSetupErrorStopsRetrying(t *testing.T) {
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) {
		b.err = protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh: GitHub CLI (gh) is not installed", false)
	})
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()

	h.tt.Advance(time.Hour)
	h.wantCalls(1, "gh setup error")
	h.askedAgainWhenShown()
}

// Other gh failures (network, a killed timeout) arrive as non-retryable
// git_error and must still be retried.
func TestOverviewLinkedPRsGitErrorKeepsRetrying(t *testing.T) {
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) {
		b.err = protocol.NewRPCError(protocol.ErrCodeGitError, "gh: error connecting to api.github.com", false)
	})
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()
	h.backend.set(func(b *scriptedPullsBackend) { b.err = nil })
	h.advanceTo(h.st.ProjectPullsSync("proj").RetryAt, time.Second)
	h.waitFor("retry after a gh failure", func() bool { return h.tt.HasText("#7 Feature") })
	h.wantCalls(2, "git_error retry")
}

func TestOverviewLinkedPRsResetOnHubSwitch(t *testing.T) {
	h := newOverviewRefreshHarness(t, func(b *scriptedPullsBackend) { b.err = protocol.NewRPCError(protocol.ErrCodeForbidden, "no", false) })
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()

	// A new hub may answer: the stopped state does not carry over.
	h.st.ResetForHubSwitch()
	h.st.Threads = testThreads()
	h.st.Touch(state.DomainData, state.DomainThreads)
	gate := make(chan struct{})
	h.backend.set(func(b *scriptedPullsBackend) { b.err = nil; b.gate = gate })
	h.tt.Frame()
	h.waitFor("fetch from the new hub", func() bool { return h.backend.count() == 2 })

	// That call's answer lands after yet another switch: it belongs to the old hub.
	h.st.ResetForHubSwitch()
	close(gate)
	h.settle()
	if len(h.st.Pulls) != 0 {
		t.Fatalf("stale hub's pulls merged after switch: %+v", h.st.Pulls)
	}
}
