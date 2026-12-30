package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A thread that only a page read can be on a machine that sleeps too.
func TestReadsDeferredForAThreadThatOnlyAPageRead(t *testing.T) {
	st := NewAppState(nil)
	st.Connection = ConnConnected
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "sb", State: "stopped"}}
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "kid", HostID: "sb"}}})
	if !st.ReadsDeferred("kid") || st.ReadsDeferred("parent") {
		t.Error("the page would wake the machine of the child")
	}
}

// An answer from before a thread was deleted or brought back must not list it.
func TestArchivedCrewWithoutThoseThatLeftMeanwhile(t *testing.T) {
	now := time.Now()
	thread := func(archived bool, at time.Duration) protocol.Thread {
		return protocol.Thread{ID: "one", Archived: archived, UpdatedAt: now.Add(at)}
	}
	for name, c := range map[string]struct {
		change func(*AppState)
		listed bool
	}{
		"deleted": {change: func(st *AppState) { st.RemoveThread("one") }},
		"deleted, then a late answer": {change: func(st *AppState) {
			st.RemoveThread("one")
			st.NoteArchived(thread(true, 0))
			st.NoteArchived(thread(false, -time.Minute))
		}},
		"brought back":            {change: func(st *AppState) { st.NoteArchived(thread(false, time.Minute)) }},
		"archived again since":    {change: func(st *AppState) { st.NoteArchived(thread(false, -time.Minute)) }, listed: true},
		"listed by the hub since": {change: func(st *AppState) { st.UpsertThread(thread(false, time.Minute)) }},
		"another is still there":  {change: func(st *AppState) { st.NoteArchived(protocol.Thread{ID: "two", UpdatedAt: now}) }, listed: true},
	} {
		t.Run(name, func(t *testing.T) {
			be := &crewBackend{list: []protocol.Thread{thread(true, 0)}}
			st := NewAppState(be)
			be.during = func() { c.change(st) } // The answer is on its way.
			st.LoadArchivedCrew("cap", "crew:a", true)
			if got := st.ArchivedCrewOf("cap").List; (len(got) == 1) != c.listed {
				t.Errorf("archived crew %v", got)
			}
		})
	}
}

// A late answer about a deleted thread brings it back nowhere, and an older one
// changes nothing.
func TestLateAnswerAboutAnArchivedThread(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	st.NoteArchived(protocol.Thread{ID: "one", Title: "new", Archived: true, UpdatedAt: now})
	st.NoteArchived(protocol.Thread{ID: "one", Title: "old", UpdatedAt: now.Add(-time.Minute)})
	if len(st.Archived.List) != 1 || st.Archived.List[0].Title != "new" {
		t.Errorf("after an older answer: %+v", st.Archived.List)
	}
	st.RemoveThread("one")
	st.NoteArchived(protocol.Thread{ID: "one", Archived: true, UpdatedAt: now})
	if _, ok := st.KnownThread("one"); ok || len(st.Archived.List) != 0 {
		t.Errorf("the deleted thread is back: %+v", st.Archived.List)
	}
}

// Pages, menus and chats show the latest of what a page read and the lists say.
// Whatever answer a thread comes in, its record has it, also when no page looks
// before a list leaves the thread out again.
func TestEveryAppliedAnswerReachesTheRecord(t *testing.T) {
	now := time.Now()
	thread := func(title string, at time.Duration) protocol.Thread {
		return protocol.Thread{ID: "one", Title: title, CaptainID: "cap", UpdatedAt: now.Add(at)}
	}
	list := func(th protocol.Thread) []protocol.Thread { return []protocol.Thread{th, {ID: "other"}} }
	for name, apply := range map[string]func(*AppState, protocol.Thread){
		"threads":   func(st *AppState, th protocol.Thread) { st.ShowThreads(list(th)); st.ShowThreads(nil) },
		"subagents": func(st *AppState, th protocol.Thread) { st.ShowSubagents(list(th)); st.ShowSubagents(nil) },
		"captains":  func(st *AppState, th protocol.Thread) { st.ShowCaptains(list(th)); st.ShowCaptains(nil) },
		"one":       func(st *AppState, th protocol.Thread) { st.UpsertThread(th); st.ShowThreads(nil) },
		"rosters": func(st *AppState, th protocol.Thread) {
			caps := []protocol.Thread{{ID: "cap"}}
			for _, roster := range [][]protocol.Thread{list(th), {}} {
				st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"cap": roster}, st.NextRosterGen(), st.RequestsSeq())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := NewAppState(nil)
			st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{thread("read", 0)}})
			for _, step := range []struct {
				th   protocol.Thread
				want string
			}{
				{thread("behind", -time.Minute), "read"},
				{thread("same time, applied later", 0), "same time, applied later"},
				{thread("newer", time.Minute), "newer"},
			} {
				apply(st, step.th)
				children, _ := st.CrewReadOf("parent")
				th, _ := st.KnownThread("one")
				if len(children) != 1 || children[0].Title != step.want || th == nil || th.Title != step.want {
					t.Errorf("want %q: the page has %+v, the chat %+v", step.want, children, th)
				}
				if st.ThreadListed("one") {
					t.Error("no list has it")
				}
			}
			if st.read.byID["other"] != nil {
				t.Error("a record of a thread that no page read")
			}
			st.ApplyCaptainRosters([]protocol.Thread{{ID: "cap"}}, map[string][]protocol.Thread{"cap": list(thread("newer", time.Minute))}, st.NextRosterGen(), st.RequestsSeq())
			st.ForgetThread("one")
			if _, ok := st.KnownThread("one"); ok || len(st.CaptainRosters["cap"]) != 1 {
				t.Errorf("a roster still has it: %+v", st.CaptainRosters)
			}
			apply(st, thread("late", time.Hour))
			if children, _ := st.CrewReadOf("parent"); len(children) != 0 {
				t.Errorf("a deleted thread is back: %+v", children)
			}
		})
	}
}

type listBackend struct {
	Backend
	threads []protocol.Thread
}

func (b listBackend) ListThreads(context.Context, protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	return protocol.ThreadListResult{Threads: b.threads}, nil
}

func TestLoadOfArchivedThreadsReachesTheRecord(t *testing.T) {
	now := time.Now()
	st := NewAppState(listBackend{threads: []protocol.Thread{{ID: "one", Title: "loaded", UpdatedAt: now}}})
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "one", Archived: true, UpdatedAt: now.Add(-time.Hour)}}})
	st.LoadArchivedThreads()
	if th, _ := st.KnownThread("one"); th.Title != "loaded" || th.Archived {
		t.Errorf("the record has %+v", th)
	}
}

// One list may have an older copy than another when a page reads the thread first.
func TestFirstReadStartsFromTheNewestCopy(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	at := func(title string, d time.Duration) []protocol.Thread {
		return []protocol.Thread{{ID: "one", Title: title, UpdatedAt: now.Add(d)}}
	}
	st.ShowThreads(at("oldest", 0))
	st.ShowCaptains(at("newest", 2*time.Minute))
	st.NoteCrewRead("parent", CrewRead{Children: at("read", time.Minute)})
	st.ShowThreads(nil)
	st.ShowCaptains(nil)
	if th, _ := st.KnownThread("one"); th.Title != "newest" {
		t.Errorf("the record has %+v", th)
	}
}

// No list keeps, or brings, an older copy than the record.
func TestListsAreAsNewAsTheRecord(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	list := func(title string, at time.Duration) []protocol.Thread {
		return []protocol.Thread{{ID: "one", Title: title, UpdatedAt: now.Add(at)}}
	}
	show := func(title string, at time.Duration) {
		st.ShowThreads(list(title, at))
		st.ShowSubagents(list(title, at))
		st.ShowCaptains(append(list(title, at), protocol.Thread{ID: "cap"}))
		st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{"cap": list(title, at)}, st.NextRosterGen(), st.RequestsSeq())
	}
	want := func(title string) {
		t.Helper()
		known, _ := st.KnownThread("one")
		for i, th := range []protocol.Thread{*known, st.Threads[0], st.Subagents[0], st.Captains[0], st.CaptainRosters["cap"][0]} {
			if th.Title != title {
				t.Errorf("copy %d is %q, want %q", i, th.Title, title)
			}
		}
	}
	show("listed", 0)
	st.NoteCrewRead("parent", CrewRead{Children: list("read", time.Minute)})
	want("read")
	show("late", 0)
	want("read")
	st.UpsertThread(list("late", 0)[0])
	want("read")
	show("newer", time.Hour)
	want("newer")
	// One answer is enough for all of them.
	at := 2 * time.Hour
	for name, apply := range map[string]func([]protocol.Thread){
		"threads":   st.ShowThreads,
		"subagents": st.ShowSubagents,
		"captains":  func(l []protocol.Thread) { st.ShowCaptains(append(l, protocol.Thread{ID: "cap"})) },
		"one":       func(l []protocol.Thread) { st.UpsertThread(l[0]) },
		"roster": func(l []protocol.Thread) {
			st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{"cap": l}, st.NextRosterGen(), st.RequestsSeq())
		},
	} {
		at += time.Hour
		apply(list(name, at))
		want(name)
	}
}

// Of copies with the same time, a roster's was applied last.
func TestFirstReadTakesTheRostersCopyOnATie(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	st.ShowThreads([]protocol.Thread{{ID: "one", Title: "list", UpdatedAt: now}})
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "cap"}}, map[string][]protocol.Thread{"cap": {{ID: "one", Title: "roster", UpdatedAt: now}}}, st.NextRosterGen(), st.RequestsSeq())
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "one", Title: "old", UpdatedAt: now.Add(-time.Minute)}}})
	if th, _ := st.KnownThread("one"); th.Title != "roster" {
		t.Errorf("the record has %q", th.Title)
	}
}

// An older answer to a page leaves the record as it is, whatever the lists have.
func TestOlderReadDoesNotChangeTheRecord(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "one", Title: "first"}}})
	st.ShowThreads([]protocol.Thread{{ID: "one", Title: "a", UpdatedAt: now}})
	st.ShowSubagents([]protocol.Thread{{ID: "one", Title: "b", UpdatedAt: now}})
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "one", Title: "old", UpdatedAt: now.Add(-time.Minute)}}})
	if th, _ := st.KnownThread("one"); th.Title != "b" {
		t.Errorf("the record has %q", th.Title)
	}
}

// Turns and runs show in the record. The app's clock, which may be ahead, dates
// none of it, so what the hub says next counts.
func TestTurnsReachTheRecordAndDateNothing(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	st := NewAppState(nil)
	st.ShowThreads([]protocol.Thread{{ID: "one", UpdatedAt: at}})
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "one", UpdatedAt: at}}})
	for _, step := range []struct {
		d    protocol.DeltaEvent
		want protocol.ThreadStatus
	}{
		{protocol.DeltaEvent{Kind: protocol.DeltaTurnStart}, protocol.ThreadStatusWorking},
		{protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd}, protocol.ThreadStatusIdle},
		{protocol.DeltaEvent{Kind: protocol.DeltaRunStart}, protocol.ThreadStatusWorking},
		{protocol.DeltaEvent{Kind: protocol.DeltaRunEnd}, protocol.ThreadStatusIdle},
	} {
		step.d.ThreadID = "one"
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &step.d})
		known, _ := st.KnownThread("one")
		listed, _ := st.FindThread("one")
		for _, th := range []*protocol.Thread{known, listed} {
			if th.Status != step.want || !th.UpdatedAt.Equal(at) {
				t.Errorf("after %s: %s at %v", step.d.Kind, th.Status, th.UpdatedAt)
			}
		}
	}
}

func TestShowThreadsCountsTheLists(t *testing.T) {
	st := NewAppState(nil)
	st.ShowThreads([]protocol.Thread{{ID: "one"}})
	st.ShowSubagents(nil)
	st.ShowCaptains(nil)
	if st.ThreadsSeq != 1 || !st.ThreadListed("one") {
		t.Errorf("ThreadsSeq = %d, listed = %v", st.ThreadsSeq, st.ThreadListed("one"))
	}
}

// The status and the branch that the hub sends between two lists show in the
// record too, which still takes the next answer.
func TestLiveChangesReachTheRecord(t *testing.T) {
	st, at := NewAppState(nil), time.Now().Add(-time.Hour)
	th := protocol.Thread{ID: "one", WorktreePath: "/w", LastError: "broke", Status: protocol.ThreadStatusError, UpdatedAt: at}
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{th}})
	st.SetThreadStatus("one", protocol.ThreadStatusWorking)
	if got, _ := st.KnownThread("one"); got.Status != protocol.ThreadStatusWorking || got.LastError != "" {
		t.Errorf("the record has %+v", got)
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaGitChange, GitChange: &protocol.GitChangeDelta{WorktreePath: "/w", Branch: "moved"}}})
	if got, _ := st.KnownThread("one"); got.Branch != "moved" {
		t.Errorf("the record has branch %q", got.Branch)
	}
	st.ShowThreads([]protocol.Thread{{ID: "one", Title: "next", UpdatedAt: at.Add(time.Second)}})
	if got, _ := st.KnownThread("one"); got.Title != "next" {
		t.Errorf("the next answer didn't count: %+v", got)
	}
}

type crewBackend struct {
	Backend
	list   []protocol.Thread
	during func()
}

func (b *crewBackend) Call(_ context.Context, _ string, _, result any) error {
	result.(*protocol.ThreadListResult).Threads = append([]protocol.Thread(nil), b.list...)
	b.during()
	return nil
}
