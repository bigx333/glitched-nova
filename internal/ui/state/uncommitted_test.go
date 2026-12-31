package state

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

type recountBackend struct {
	BaseBackend
	asked []protocol.GitDiffParams
}

func (b *recountBackend) Call(_ context.Context, method string, params, _ any) error {
	if p, ok := params.(protocol.GitDiffParams); ok && method == protocol.MethodGitDiff {
		b.asked = append(b.asked, p)
	}
	return nil
}

// The hub counts again for the thread on screen: as it opens, and as the user
// comes back to the window. Nothing else asks it to.
func TestUncommittedCountedForTheThreadOnScreen(t *testing.T) {
	b := &recountBackend{}
	st := NewAppState(b)
	st.Threads = []protocol.Thread{
		{ID: "a", WorktreePath: "/repo"},
		{ID: "b", WorktreePath: "/other"},
		{ID: "captain", Kind: protocol.ThreadKindCaptain, WorktreePath: "/repo"},
		{ID: "nowhere"},
	}
	onScreen := ui.NewSignal("a")
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(context.Background())) }
	tt := ui.NewTester(func() { st.WatchUncommitted(run, onScreen.Get) }, 80, 60)
	defer tt.Close()
	want := func(when string, folders ...string) {
		t.Helper()
		tt.Frame()
		if len(b.asked) != len(folders) {
			t.Fatalf("%s: asked for %+v, want %v", when, b.asked, folders)
		}
		for i, p := range b.asked {
			if p.WorktreePath != folders[i] || !p.Recount {
				t.Errorf("%s: asked for %+v, want a recount of %s", when, p, folders[i])
			}
		}
		b.asked = nil
	}
	want("opened", "/repo")
	st.Touch(DomainThreads, DomainData)
	want("something else changed")
	st.WindowFocused()
	want("back at the window", "/repo")
	onScreen.Set("b")
	want("another thread", "/other")
	for _, id := range []string{"captain", "nowhere", "unknown", ""} {
		onScreen.Set(id)
		want("thread " + id)
	}
}

func TestNoteUncommitted(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "a", WorktreePath: "/repo"}, {ID: "far", WorktreePath: "/repo", HostID: "sandbox"}}
	st.CaptainRosters = map[string][]protocol.Thread{"c": {{ID: "a", WorktreePath: "/repo"}}}
	st.NoteUncommitted("", "/repo", protocol.DiffStat{Additions: 2})
	for _, th := range []protocol.Thread{st.Threads[0], st.CaptainRosters["c"][0]} {
		if th.DiffStat == nil || th.DiffStat.Additions != 2 {
			t.Errorf("a copy has %+v", th.DiffStat)
		}
	}
	if st.Threads[1].DiffStat != nil {
		t.Errorf("the same folder on another machine has %+v", st.Threads[1].DiffStat)
	}
}
