package panes

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// scriptedPullsBackend answers pr.list with the current pull state or error,
// and can hold calls until released.
type scriptedPullsBackend struct {
	state.BaseBackend
	mu    sync.Mutex
	calls int
	pull  protocol.PullRequest
	err   error
	gate  chan struct{}
}

func (b *scriptedPullsBackend) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	b.mu.Lock()
	b.calls++
	gate, pull, err := b.gate, b.pull, b.err
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if err != nil {
		return protocol.PRListResult{}, err
	}
	return protocol.PRListResult{Pulls: []protocol.PullRequest{pull}}, nil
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

type overviewRefreshHarness struct {
	t       *testing.T
	st      *state.AppState
	backend *scriptedPullsBackend
	m       *Manager
	tt      *ui.Tester
	show    bool
}

// newOverviewRefreshHarness renders t1's Overview over a backend whose
// first answers fail with firstErr (nil: an open PR #7).
func newOverviewRefreshHarness(t *testing.T, firstErr ...error) *overviewRefreshHarness {
	t.Helper()
	h := &overviewRefreshHarness{t: t, show: true}
	h.st = state.NewAppState(nil)
	h.st.Threads = []protocol.Thread{{ID: "t1", ProjectID: "proj", Title: "Thread"}}
	h.backend = &scriptedPullsBackend{pull: protocol.PullRequest{ID: "r#7", Number: 7, Title: "Feature", State: protocol.PullStateOpen, LinkedThreadID: "t1"}}
	if len(firstErr) > 0 {
		h.backend.err = firstErr[0]
	}
	h.st.Backend = h.backend
	h.m = NewManager()
	t.Cleanup(h.m.Close)
	tab := state.PaneTab{ID: "ov", Kind: state.PaneOverview, Title: "Overview"}
	h.tt = ui.NewTester(func(c *ui.Context) {
		if h.show {
			h.m.RenderPane(c, h.st, "t1", tab, "side", true)
		}
	}, 900, 900)
	return h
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
	h.settle()
	if n := h.backend.count(); n != 1 {
		h.t.Fatalf("first load: %d calls, want 1", n)
	}
}

func (h *overviewRefreshHarness) merge() {
	h.backend.set(func(b *scriptedPullsBackend) { b.pull.State = protocol.PullStateMerged })
}

func TestOverviewLinkedPRsRefreshMovesMergedPR(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()
	if h.tt.HasText("Show 1 merged/closed") {
		t.Fatal("open PR rendered in the merged/closed group")
	}

	h.merge()
	h.tt.Advance(overviewPullsRefreshInterval - time.Second)
	h.settle()
	if n := h.backend.count(); n != 1 {
		t.Fatalf("refetched before the interval: %d calls", n)
	}
	// The pane asked for its own frame at the interval: no other input comes.
	h.tt.Advance(time.Second)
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
	if n := h.backend.count(); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
}

func TestOverviewLinkedPRsRefreshOnReshow(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.show = false
	h.tt.Frame()
	h.merge()
	h.tt.Advance(10 * time.Minute)
	h.settle()
	if n := h.backend.count(); n != 1 {
		t.Fatalf("fetched while the pane was hidden: %d calls", n)
	}
	h.show = true
	h.tt.Frame()
	h.waitFor("re-show refresh", func() bool { return h.pullState() == protocol.PullStateMerged })
	h.settle()

	// Re-showing well inside the interval still refreshes.
	h.show = false
	h.tt.Frame()
	h.backend.set(func(b *scriptedPullsBackend) { b.pull.State = protocol.PullStateClosed })
	h.tt.Advance(5 * time.Second)
	h.show = true
	h.tt.Frame()
	h.waitFor("re-show refresh inside the interval", func() bool { return h.pullState() == protocol.PullStateClosed })
	h.settle()
	if n := h.backend.count(); n != 3 {
		t.Fatalf("calls = %d, want 3", n)
	}
}

func TestOverviewLinkedPRsNoRefreshWhileWindowInactive(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.tt.SetWindowActive(false)
	h.merge()
	h.tt.Advance(10 * time.Minute)
	h.settle()
	if n := h.backend.count(); n != 1 {
		t.Fatalf("fetched while the window was inactive: %d calls", n)
	}
	if h.tt.FramePending() {
		t.Fatal("inactive window still has a frame scheduled")
	}

	h.tt.SetWindowActive(true)
	h.waitFor("refresh on activation", func() bool { return h.pullState() == protocol.PullStateMerged })
}

func TestOverviewLinkedPRsRefreshBacksOffOnError(t *testing.T) {
	h := newOverviewRefreshHarness(t)
	h.loadOpen()

	h.backend.set(func(b *scriptedPullsBackend) {
		b.err = protocol.NewRPCError(protocol.ErrCodeUnavailable, "gh down", true)
	})
	h.tt.Advance(overviewPullsRefreshInterval)
	h.waitFor("failed refresh", func() bool { return h.backend.count() == 2 })
	h.settle()

	h.tt.Advance(pullsRetryDelay(1) - time.Second)
	h.settle()
	if n := h.backend.count(); n != 2 {
		t.Fatalf("retried during backoff: %d calls", n)
	}

	h.backend.set(func(b *scriptedPullsBackend) { b.err = nil; b.pull.State = protocol.PullStateClosed })
	h.tt.Advance(time.Second)
	h.waitFor("retry after backoff", func() bool { return h.pullState() == protocol.PullStateClosed })
	if n := h.backend.count(); n != 3 {
		t.Fatalf("calls = %d, want 3", n)
	}
}

func TestOverviewLinkedPRsPermanentErrorStopsRetrying(t *testing.T) {
	h := newOverviewRefreshHarness(t, protocol.NewRPCError(protocol.ErrCodeUnauthorized, "no", false))
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()

	h.tt.Advance(time.Hour)
	h.show = false
	h.tt.Frame()
	h.show = true
	h.tt.Frame()
	h.settle()
	if n := h.backend.count(); n != 1 {
		t.Fatalf("retried a permanent error: %d calls", n)
	}
}

func TestOverviewLinkedPRsResetOnHubSwitch(t *testing.T) {
	h := newOverviewRefreshHarness(t, protocol.NewRPCError(protocol.ErrCodeForbidden, "no", false))
	h.waitFor("failed load", func() bool { return h.backend.count() == 1 })
	h.settle()

	// A new hub may answer: the stopped state does not carry over.
	h.st.ResetForHubSwitch()
	h.st.Threads = []protocol.Thread{{ID: "t1", ProjectID: "proj", Title: "Thread"}}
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
