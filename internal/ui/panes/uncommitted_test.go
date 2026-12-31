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
}

func (b *countBackend) Call(_ context.Context, method string, _, result any) error {
	if out, ok := result.(*protocol.GitDiffResult); ok && method == protocol.MethodGitDiff {
		b.diffs++
		out.DiffStat = b.stat
	}
	return nil
}

// The thread and its open Diffs show the same number, whichever hears first of
// a change. Diffs asks once for it, and not at all for a number of its own.
func TestDiffsAndItsThreadAgree(t *testing.T) {
	b := &countBackend{stat: protocol.DiffStat{FilesChanged: 1, Additions: 3}}
	st := state.NewAppState(b)
	st.Threads = []protocol.Thread{{ID: "a", WorktreePath: "/repo"}}
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(context.Background())) }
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
	ch.Load(st, run, "a")
	want("Diffs opened", 1)
	b.stat.Additions = 5
	st.NoteUncommitted("", "/repo", b.stat) // as from the hub's event
	want("the thread heard of a change", 2)

	ch.Show(protocol.DiffScopePRPreview, -1)
	ch.Load(st, run, "a")
	b.stat.Additions = 6
	st.NoteUncommitted("", "/repo", b.stat)
	tt.Frame()
	if b.diffs != 3 {
		t.Errorf("the changes of a pull request were loaded again: asked %d times", b.diffs)
	}
}
