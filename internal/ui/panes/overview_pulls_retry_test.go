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
	tt := ui.NewTester(func(c *ui.Context) { m.RenderPane(c, st, "t1", tab, "side", true) }, 900, 900)
	os := m.overviewStateFor(paneKey("t1", tab.ID))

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

	waitFor("failed fetch to be recorded", func() bool { return os.pullsFailures == 1 && !os.pullsRequested })
	if !os.pullsRetryAt.After(time.Now()) {
		t.Fatalf("retry should be backed off, retryAt=%v", os.pullsRetryAt)
	}
	tt.Frame()
	if n := backend.count(); n != 1 {
		t.Fatalf("refetched during backoff: %d calls", n)
	}

	os.pullsRetryAt = time.Now().Add(-time.Second)
	waitFor("retried fetch to land", func() bool { return tt.HasText("#1 Recovered") })
	if n := backend.count(); n != 2 || os.pullsFailures != 0 {
		t.Fatalf("want 2 calls and reset failures, got calls=%d failures=%d", n, os.pullsFailures)
	}
}

func TestPullsRetryDelayBacksOffAndCaps(t *testing.T) {
	for failures, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 10: 2 * time.Minute} {
		if got := pullsRetryDelay(failures); got != want {
			t.Errorf("pullsRetryDelay(%d) = %v, want %v", failures, got, want)
		}
	}
}
