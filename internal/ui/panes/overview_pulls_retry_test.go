package panes

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type flakyPullsBackend struct {
	state.BaseBackend
	mu    sync.Mutex
	calls int
}

func (b *flakyPullsBackend) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	if b.calls == 1 {
		return protocol.PRListResult{}, errors.New("gh: transient failure")
	}
	return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "r#1", Number: 1, Title: "Recovered", State: protocol.PullStateOpen, LinkedThreadID: "t1"}}}, nil
}

func (b *flakyPullsBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func TestOverviewPullsFetchRetriesAfterError(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "t1", ProjectID: "proj", Title: "Thread"}}
	backend := &flakyPullsBackend{}
	st.Backend = backend
	m := NewManager()
	defer m.Close()
	tab := state.PaneTab{ID: "ov", Kind: state.PaneOverview, Title: "Overview"}
	var ctx *ui.Context
	tt := ui.NewTester(func() {
		ctx = ui.Current()
		theme.ApplySystemTheme(theme.Overrides{})
		m.RenderPane(st, "t1", tab, "side", true)
	}, 900, 900)
	t.Cleanup(tt.Close)
	ps := st.ProjectPullsSync("proj")

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
			tt.Frame()
		}
	}

	waitFor("failed fetch to be recorded", func() bool { return ps.Failures == 1 && !ps.Loading })
	if !ps.RetryAt.After(ctx.Now()) {
		t.Fatalf("retry should be backed off, retryAt=%v", ps.RetryAt)
	}
	tt.Frame()
	if n := backend.count(); n != 1 {
		t.Fatalf("refetched during backoff: %d calls", n)
	}

	ps.RetryAt = ctx.Now().Add(-time.Second)
	st.Touch(state.DomainData)
	waitFor("retried fetch to land", func() bool { return tt.HasText("#1 Recovered") })
	if n := backend.count(); n != 2 || ps.Failures != 0 {
		t.Fatalf("want 2 calls and reset failures, got calls=%d failures=%d", n, ps.Failures)
	}
}

func TestPullsRetryDelayBacksOffAndCaps(t *testing.T) {
	for failures, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 10: 2 * time.Minute} {
		if got := state.PullsRetryDelay(failures); got != want {
			t.Errorf("state.PullsRetryDelay(%d) = %v, want %v", failures, got, want)
		}
	}
}
