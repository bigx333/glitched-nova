package pages

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/threads"
)

// archiveHub keeps threads as the hub does: it lists the archived ones only
// if asked to.
type archiveHub struct {
	state.BaseBackend
	threads []protocol.Thread
	down    error
	asked   int    // for the archived ones
	during  func() // runs while the hub answers that
}

func (h *archiveHub) ListThreads(_ context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	var out []protocol.Thread
	for _, th := range h.threads {
		if p.IncludeArchived || !th.Archived {
			out = append(out, th)
		}
	}
	if during := h.during; p.IncludeArchived {
		h.asked++
		if h.during = nil; during != nil {
			during()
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

// What another client does with an archived thread shows, though the main list
// never had that thread.
func TestArchivedThreadsFollowOtherClients(t *testing.T) {
	hub := &archiveHub{threads: []protocol.Thread{{ID: "a", Code: "OLD-1", Archived: true}, {ID: "b", Code: "OLD-2", Archived: true}, {ID: "c", Code: "OLD-3"}}}
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Backend = hub
	hint := func() {
		st.ThreadsSeq++
		st.Touch(state.DomainThreads)
		frames(tt)
	}
	want := func(step string, codes ...string) {
		t.Helper()
		for _, code := range []string{"OLD-1", "OLD-2", "OLD-3"} {
			if tt.HasText(code) != slices.Contains(codes, code) {
				t.Errorf("%s: want %q, %s is shown: %v", step, codes, code, tt.HasText(code))
			}
		}
	}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.ViewTab.Set("archived")
	frames(tt)
	want("at first", "OLD-1", "OLD-2")

	hub.threads[0].Archived, hub.threads[2].Archived = false, true
	before := hub.asked
	for range 50 {
		hint()
	}
	tt.Advance(6 * time.Second)
	frames(tt)
	want("after changes elsewhere", "OLD-2", "OLD-3")
	if n := hub.asked - before; n > 2 {
		t.Errorf("50 changes asked for the threads %d times", n)
	}

	// Deleted while the hub answers: that answer still has it.
	hub.during = func() {
		hub.threads = hub.threads[:2]
		st.RemoveThread("c")
		st.ThreadsSeq++
	}
	st.LoadArchivedThreads()
	frames(tt)
	want("deleted meanwhile", "OLD-2")

	pg.Threads.ViewTab.Set("all")
	frames(tt)
	before = hub.asked
	hub.threads[1].Archived = false
	hint()
	tt.Advance(time.Minute)
	if hub.asked != before {
		t.Error("asked for the archived threads without showing them")
	}
	pg.Threads.ViewTab.Set("archived")
	frames(tt)
	tt.Advance(time.Second)
	frames(tt)
	want("shown again")
}

// A reload that failed leaves the rows with a note. Nothing asks again by
// itself, but opening the view or the page does, as does the next change.
func TestArchivedThreadsLoadAgainAfterAFailure(t *testing.T) {
	hub := &archiveHub{threads: []protocol.Thread{{ID: "a", Code: "OLD-1", Archived: true}, {ID: "b", Code: "OLD-2", Archived: true}}}
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Backend = hub
	change := func() {
		st.ThreadsSeq++
		st.Touch(state.DomainThreads)
		frames(tt)
		tt.Advance(6 * time.Second)
		frames(tt)
	}
	view := func(v threads.View) { pg.Threads.ViewTab.Set(v); frames(tt) }
	st.Navigate(state.Route{Kind: state.RouteThreads})
	view(threads.ViewArchived)
	for name, again := range map[string]func(){
		"the view": func() { view(threads.ViewAll); view(threads.ViewArchived) },
		"the page": func() {
			st.Navigate(state.Route{Kind: state.RouteIssues})
			frames(tt)
			st.Navigate(state.Route{Kind: state.RouteThreads})
			frames(tt)
		},
		"a change":   change,
		"the button": func() { _ = tt.Click("Try Again"); frames(tt) },
	} {
		hub.down, hub.threads[0].Archived = nil, true
		change()
		if !tt.HasText("OLD-1") || tt.HasText("Try Again") {
			t.Fatalf("%s: before the failure: %q", name, tt.Texts())
		}
		hub.down, hub.threads[0].Archived = errNo, false
		change()
		if !tt.HasText("OLD-1") || !tt.HasText("This list may be out of date. "+errNo.Error()) {
			t.Errorf("%s: after the failure: %q", name, tt.Texts())
		}
		asked := hub.asked
		tt.Advance(time.Minute)
		if hub.asked != asked {
			t.Errorf("%s: asked %d times by itself", name, hub.asked-asked)
		}
		hub.down = nil
		again()
		if tt.HasText("OLD-1") || !tt.HasText("OLD-2") || tt.HasText("Try Again") {
			t.Errorf("%s: not loaded again: %q", name, tt.Texts())
		}
	}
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
	if tt.HasText("This list may be out of date. " + errNo.Error()) {
		t.Error("the note about the rows shows without any")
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

// Archived crew are in the Done list of their Captain. Opening one from there
// doesn't put it among the user's own archived threads.
func TestArchivedCrewIsNotAmongTheUsersThreads(t *testing.T) {
	joined := protocol.Thread{ID: "joined", Code: "JOINED-1", CaptainID: "cap", Archived: true}
	hub := &archiveHub{threads: []protocol.Thread{joined}}
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Backend = hub
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.ViewTab.Set("archived")
	frames(tt)
	crew := protocol.Thread{ID: "crew", Code: "CREW-1", Kind: protocol.ThreadKindSubagent, CaptainID: "cap", Archived: true}
	st.NoteArchived(crew)
	frames(tt)
	for _, th := range []protocol.Thread{joined, crew} {
		if _, ok := st.FindThread(th.ID); !ok || tt.HasText(th.Code) {
			t.Errorf("%s: known %v, among the user's threads %v", th.Code, ok, tt.HasText(th.Code))
		}
	}
	if n := threads.Count(st).Archived; n != 0 || tt.HasText("No threads match") {
		t.Errorf("%d archived threads; shown: %q", n, tt.Texts())
	}
}
