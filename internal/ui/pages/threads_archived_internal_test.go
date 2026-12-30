package pages

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// archiveHub keeps threads as the hub does: it lists the archived ones only
// if asked to.
type archiveHub struct {
	state.BaseBackend
	threads []protocol.Thread
	down    error
}

func (h *archiveHub) ListThreads(_ context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	var out []protocol.Thread
	for _, th := range h.threads {
		if p.IncludeArchived || !th.Archived {
			out = append(out, th)
		}
	}
	return protocol.ThreadListResult{Threads: out}, h.down
}

func (h *archiveHub) ArchiveThread(_ context.Context, id string, archived bool) error {
	for i := range h.threads {
		if h.threads[i].ID == id {
			h.threads[i].Archived = archived
		}
	}
	return h.down
}

// Archived threads are found after a restart, though the hub leaves them out
// of the main list, and can be brought back.
func TestArchivedThreadsAreFoundAndComeBack(t *testing.T) {
	hub := &archiveHub{threads: []protocol.Thread{{ID: "old", Code: "OLD-1", Title: "Put away last week", Archived: true}, {ID: "new", Code: "NEW-1", Title: "Being worked on"}}}
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Backend = hub
	refresh := func() { // What each change on the hub does.
		res, _ := hub.ListThreads(t.Context(), protocol.ThreadListParams{Limit: 500})
		st.Threads = res.Threads
		st.ThreadsSeq++
		st.Touch(state.DomainThreads)
		frames(tt)
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		frames(tt)
	}
	want := func(step string, old, cur bool) {
		t.Helper()
		if tt.HasText("OLD-1") != old || tt.HasText("NEW-1") != cur { // The sidebar has titles only.
			t.Fatalf("%s: want old %v, new %v; shown: %q", step, old, cur, tt.Texts())
		}
	}
	refresh()
	st.Navigate(state.Route{Kind: state.RouteThreads})
	frames(tt)
	pg.Threads.ViewTab.Set("archived")
	frames(tt)
	want("after a restart", true, false)

	pg.Threads.ViewTab.Set("all")
	pg.Threads.Selected.Add("new")
	frames(tt)
	click("Archive")
	pg.Threads.ViewTab.Set("archived")
	refresh()
	want("archived just now", true, true)

	pg.Threads.Selected.Add("old")
	frames(tt)
	click("Unarchive")
	want("brought back", false, true)
	refresh()
	pg.Threads.ViewTab.Set("all")
	frames(tt)
	want("in the main list", true, false)

	hub.down = errNo
	pg.Threads.Selected.Add("old")
	frames(tt)
	click("Archive")
	if got := lastToast(st).Title; got != "Not archived: 1 of 1 threads" {
		t.Fatalf("toast %q", got)
	}
	want("refused", true, false)
}

func TestArchivedThreadsThatCannotLoadSaySo(t *testing.T) {
	hub := &archiveHub{down: errNo, threads: []protocol.Thread{{ID: "old", Title: "Put away", Archived: true}}}
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Backend = hub
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.ViewTab.Set("archived")
	frames(tt)
	if !tt.HasText("Couldn't load the archived threads") || !tt.HasText(errNo.Error()) {
		t.Fatalf("texts %q", tt.Texts())
	}
	hub.down = nil
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if !tt.HasText("Put away") {
		t.Fatalf("texts %q", tt.Texts())
	}
}
