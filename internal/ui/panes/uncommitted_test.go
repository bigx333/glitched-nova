package panes

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type countBackend struct {
	state.BaseBackend
	stat  protocol.DiffStat
	diffs int
	// during runs while the hub answers, after once it has.
	during, after func()
}

func (b *countBackend) Call(_ context.Context, method string, _, result any) error {
	if out, ok := result.(*protocol.GitDiffResult); ok && method == protocol.MethodGitDiff {
		b.diffs++
		if b.during != nil {
			b.during()
		}
		out.DiffStat = b.stat
		if b.after != nil {
			b.after()
		}
	}
	return nil
}

// The thread and its open Diffs show the same number, whichever hears first of
// a change. Diffs asks once for it, and not at all for a number of its own.
func TestDiffsAndItsThreadAgree(t *testing.T) {
	b := &countBackend{stat: protocol.DiffStat{FilesChanged: 1, Additions: 3}}
	st := state.NewAppState(b)
	st.Threads = []protocol.Thread{{ID: "a", WorktreePath: "/repo"}}
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		done(work(context.Background()))
	}
	ch := NewChanges()
	tt := ui.NewTester(func() { ch.FollowUncommitted(st, run, "a") }, 80, 60)
	defer tt.Close()
	tt.Frame()
	if b.diffs != 0 {
		t.Fatalf("asked %d times before Diffs was open", b.diffs)
	}
	want := func(when string, asked int) {
		t.Helper()
		for range 3 {
			tt.Frame()
		}
		if ds := st.Threads[0].DiffStat; ds == nil || *ds != b.stat || ch.counted != b.stat || b.diffs != asked {
			t.Fatalf("%s: the thread has %+v, Diffs %+v, asked %d times; want %+v, asked %d times", when, ds, ch.counted, b.diffs, b.stat, asked)
		}
	}
	told := func() { // the hub's event
		ds := b.stat
		st.Threads[0].DiffStat = &ds
		st.Touch(state.DomainThreads, state.DomainData)
	}
	ch.Load(st, run, "a")
	told()
	want("Diffs opened", 1)
	b.stat.Additions = 5
	told()
	want("the thread heard of a change", 2)
	b.during = func() {
		b.during = nil
		told()
		tt.Frame()
		b.stat.Additions = 7
		told()
		tt.Frame()
		b.stat.Additions = 5 // what this answer still has
		b.after = func() { b.after = nil; b.stat.Additions = 7 }
	}
	ch.Load(st, run, "a")
	want("the thread heard of a change while Diffs loaded", 4)

	ch.Show(protocol.DiffScopePRPreview, -1)
	ch.Load(st, run, "a")
	b.stat.Additions = 6
	told()
	tt.Frame()
	if b.diffs != 5 {
		t.Errorf("the changes of a pull request were loaded again: asked %d times", b.diffs)
	}
}
