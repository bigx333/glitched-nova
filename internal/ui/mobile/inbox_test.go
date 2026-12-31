package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func settledShown(tt *ui.Tester) (rows int) {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Settled thread ") && !strings.Contains(s, ",") {
			rows++
		}
	}
	return rows
}

// A long list makes only the rows in view, and they follow their threads.
func TestInboxMakesTheRowsInView(t *testing.T) {
	st, sh, tt := settledPhone(t, 500)
	defer tt.Close()
	wantTexts(t, tt, "Settled thread 0", "Settled, 500, expanded")
	if n := settledShown(tt); n < 5 || n > 40 {
		t.Fatalf("%d rows are made", n)
	}
	sh.InboxScroll.ScrollTo(0, 1e6)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 499")
	wantNoTexts(t, tt, "Settled thread 0")

	st.Threads[499].Title = "Renamed on the desktop"
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Renamed on the desktop")
	wantNoTexts(t, tt, "Settled thread 499")

	// Reopened elsewhere, it leaves this list for the Inbox.
	st.Threads[499].Settled, st.Threads[499].Disposition = false, protocol.DispositionOpen
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	wantNoTexts(t, tt, "Renamed on the desktop")
	wantTexts(t, tt, "Settled thread 498")
	if n := countActivityBuckets(st, "", tt.Now()); n.settled != 499 || n.inbox != 1 {
		t.Errorf("counts: %+v", n)
	}
	press(t, tt, "Filter Inbox")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Renamed on the desktop")
	if y := sh.InboxScroll.Y(); y != 0 {
		t.Errorf("a list of one is scrolled by %v", y)
	}
}

// After an empty list the next one starts at its top, and folding a group far
// down leaves something to see.
func TestInboxScrollAfterEmptyAndFolded(t *testing.T) {
	_, sh, tt := settledPhone(t, 500)
	defer tt.Close()
	sh.InboxScroll.ScrollTo(0, 5000)
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Filter Snoozed")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "No snoozed threads.")
	press(t, tt, "Filter Settled")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 0")
	if y := sh.InboxScroll.Y(); y != 0 {
		t.Errorf("the list starts at %v", y)
	}

	press(t, tt, "Settled, 500, expanded")
	advanceFrames(tt, 300*time.Millisecond)
	if n := settledShown(tt); n != 0 {
		t.Errorf("a folded group shows %d rows", n)
	}
	press(t, tt, "Settled, 500, collapsed")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 0")
}

// The rows of a group are one card: only its ends are round.
func TestInboxItems(t *testing.T) {
	st := groupedPhone(groupedThreads())
	sh := NewShell()
	perHub(sh, newGroupsUI).folded["pinned"] = true
	var got []string
	for _, it := range newInboxView(st, sh, time.Now()).items {
		s := it.key
		for _, f := range []struct {
			on   bool
			name string
		}{{it.first, " first"}, {it.last, " last"}} {
			if f.on {
				s += f.name
			}
		}
		got = append(got, s)
	}
	want := []string{
		"group-needs-you first", "thread-asks first last", "group-pinned",
		"group-bucket-inbox", "thread-new first", "thread-first", "thread-second last",
		"group-automations", "thread-auto first last",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// Far down the list a row still swipes aside.
func TestInboxSwipe(t *testing.T) {
	st, sh, tt := settledPhone(t, 500)
	defer tt.Close()
	drag := func(label string, dx float32) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("no %q; texts=%q", label, tt.Texts())
		}
		at := func(i float32) ui.Point { return ui.Point{X: r.X + 20 + dx*i/10, Y: r.Y + r.H/2} }
		tt.FingerDown(at(0))
		tt.Frame()
		for i := range 10 {
			tt.FingerMove(at(float32(i + 1)))
			tt.Advance(16 * time.Millisecond)
		}
		tt.FingerUp(at(10))
	}
	hub := st.Backend.(*mockMobileBackend)

	sh.InboxScroll.ScrollTo(0, 5000)
	advanceFrames(tt, 300*time.Millisecond)
	var title string
	for _, s := range tt.Texts() {
		if r, ok := tt.Find(s); ok && strings.HasPrefix(s, "Settled thread ") && !strings.Contains(s, ",") && r.Y > 350 && r.Y < 600 {
			title = s
			break
		}
	}
	drag(title, 200)
	advanceFrames(tt, time.Second)
	press(t, tt, "Back to inbox")
	if len(hub.updated) != 1 || *hub.updated[0].Disposition != protocol.DispositionOpen || "s"+strings.TrimPrefix(title, "Settled thread ") != hub.updated[0].ID {
		t.Errorf("%q sent %+v", title, hub.updated)
	}
}

// What starts to need the user shows at once if the list is at its top, and
// moves nothing if it isn't.
func TestInboxShowsWhatComesFirst(t *testing.T) {
	st, sh, tt := settledPhone(t, 500)
	defer tt.Close()
	for i := range st.Threads {
		st.Threads[i].Settled, st.Threads[i].Disposition = false, protocol.DispositionOpen
	}
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 100*time.Millisecond)
	press(t, tt, "Filter Inbox")
	wantTexts(t, tt, "Settled thread 0")

	st.Threads[400].NeedsAttention = true
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled thread 400")
	if y := sh.InboxScroll.Y(); y != 0 {
		t.Errorf("what needs the user is %v above", y)
	}

	sh.InboxScroll.ScrollTo(0, 5000)
	advanceFrames(tt, 300*time.Millisecond)
	var title string
	var was ui.Rect
	for _, s := range tt.Texts() {
		if r, ok := tt.Find(s); ok && strings.HasPrefix(s, "Settled thread ") && !strings.Contains(s, ",") && r.Y > 350 && r.Y < 600 {
			title, was = s, r
			break
		}
	}
	st.Threads[401].NeedsAttention = true
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	if r, ok := tt.Find(title); !ok || r.Y < was.Y-1 || r.Y > was.Y+1 {
		t.Errorf("%q went from %v to %v", title, was, r)
	}
}

// A screen reader stops at a thread once.
func TestInboxRowsReadOnce(t *testing.T) {
	_, _, tt := settledPhone(t, 5)
	defer tt.Close()
	n := 0
	for _, a := range tt.AccessAll() {
		if strings.Contains(a.Name, "Settled thread 3, ") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a thread is read %d times", n)
	}
}

// Another list opens about as many rows down as this one, whatever groups they
// share.
func TestInboxKeepsTheOffsetBetweenLists(t *testing.T) {
	st, sh, tt := settledPhone(t, 200)
	defer tt.Close()
	// Of nova 60 are settled and 15 work, of site 60 are settled and 65 work.
	of := [2]int{}
	for i := range st.Threads {
		th := &st.Threads[i]
		p := i % 2
		of[p]++
		th.ProjectID = []string{"p0", "p1"}[p]
		if of[p] > 60 {
			th.Settled, th.Disposition, th.Status = false, protocol.DispositionOpen, protocol.ThreadStatusWorking
			if p == 0 && of[p] > 75 {
				th.ProjectID = "p1"
			}
		}
	}
	st.Sidebar.ThreadGrouping = state.GroupProjects
	st.Touch(state.DomainThreads, state.DomainSidebar)
	advanceFrames(tt, 300*time.Millisecond)
	// To where the second group starts, its heading the first row in view.
	top, _ := tt.Find("nova, 60, expanded")
	for range 400 {
		if r, ok := tt.Find("site, 60, expanded"); ok && r.Y < top.Y {
			break
		}
		sh.InboxScroll.ScrollTo(0, sh.InboxScroll.Y()+20)
		advanceFrames(tt, 20*time.Millisecond)
	}
	was := sh.InboxScroll.Y()
	if was < 3000 {
		t.Fatalf("the second group is at %v", was)
	}
	press(t, tt, "Filter Working")
	if y := sh.InboxScroll.Y(); y < was*0.8 || y > was*1.2 {
		t.Errorf("the other list is at %v, this one was at %v", y, was)
	}
}

// The subagents of a thread are folded away under it, and a tap shows them.
func TestInboxNestsSubagents(t *testing.T) {
	st, sh, tt := settledPhone(t, 3)
	sub := func(id, parent string, status protocol.SubagentStatus, th protocol.ThreadStatus) {
		st.UpsertThread(protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, ParentThreadID: parent, Title: "Helper " + id, Status: th,
			Subagent: &protocol.SubagentSummary{Path: id, Status: status, Placement: protocol.SubagentPlacementShared}})
	}
	sub("1", "s0", protocol.SubagentStatusWorking, protocol.ThreadStatusWorking)
	sub("1.1", "1", protocol.SubagentStatusDone, protocol.ThreadStatusIdle)
	sub("2", "s0", protocol.SubagentStatusIdle, protocol.ThreadStatusIdle)
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Settled, 3, expanded")
	wantNoTexts(t, tt, "Helper")
	press(t, tt, "Settled thread 0, 3 subagents · 1 working, collapsed")
	wantTexts(t, tt, "Helper 1", "1 · working · shared", "Helper 1.1", "1.1 · done · shared", "Helper 2")
	one, nested, next := findRect(t, tt, "Helper 1"), findRect(t, tt, "Helper 1.1"), findRect(t, tt, "Settled thread 1")
	if nested.X <= one.X || nested.Y <= one.Y || next.Y <= nested.Y {
		t.Errorf("one %+v, nested %+v, next thread %+v", one, nested, next)
	}

	// What they do shows at once, also folded.
	sub("1", "s0", protocol.SubagentStatusWaiting, protocol.ThreadStatusWaiting)
	sub("2", "s0", protocol.SubagentStatusDone, protocol.ThreadStatusIdle)
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "2 · done · shared")
	press(t, tt, "Settled thread 0, 3 subagents · 1 Needs you, expanded")
	wantNoTexts(t, tt, "Helper")
	press(t, tt, "Settled thread 0, 3 subagents · 1 Needs you, collapsed")
	press(t, tt, "Helper 2, 2 · done · shared, Remote hub · Prod VPS")
	if got := sh.ActiveThreadID; got != "2" {
		t.Errorf("open: %q", got)
	}
}

// The card of a group is round at its last row, also below subagents.
func TestInboxCardEndsAfterSubagents(t *testing.T) {
	st, sh, tt := settledPhone(t, 2)
	st.UpsertThread(protocol.Thread{ID: "x", Kind: protocol.ThreadKindSubagent, ParentThreadID: "s1", Title: "Helper"})
	last := func() (out []string) {
		for _, it := range newInboxView(st, sh, tt.Now()).items {
			if it.last {
				out = append(out, it.key)
			}
		}
		return out
	}
	if got := last(); !slices.Equal(got, []string{"subagents-s1"}) {
		t.Errorf("folded: %q", got)
	}
	perHub(sh, newGroupsUI).subagents["s1"] = true
	if got := last(); !slices.Equal(got, []string{"subagent-s1-x"}) {
		t.Errorf("open: %q", got)
	}
}

// Subagents that come and go above the rows in view don't move those.
func TestInboxStaysWhereSubagentsComeAbove(t *testing.T) {
	st, sh, tt := settledPhone(t, 100)
	perHub(sh, newGroupsUI).subagents["s20"] = true
	sh.InboxScroll.ScrollTo(0, 3000)
	advanceFrames(tt, 300*time.Millisecond)
	var seen string
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Settled thread ") && !strings.Contains(s, ",") {
			if y := findRect(t, tt, s).Y; y > 300 && y < 600 {
				seen = s
				break
			}
		}
	}
	if seen == "" || seen <= "Settled thread 20" {
		t.Fatalf("in view: %q of %q", seen, tt.Texts())
	}
	was := findRect(t, tt, seen)
	st.UpsertThread(protocol.Thread{ID: "x", Kind: protocol.ThreadKindSubagent, ParentThreadID: "s20", Title: "Helper"})
	st.UpsertThread(protocol.Thread{ID: "y", Kind: protocol.ThreadKindSubagent, ParentThreadID: "s2", Title: "Helper"})
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	if now := findRect(t, tt, seen); now != was {
		t.Errorf("%s was at %+v, is at %+v", seen, was, now)
	}
	st.Subagents = nil
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	if now := findRect(t, tt, seen); now != was {
		t.Errorf("without them %s was at %+v, is at %+v", seen, was, now)
	}
}

// A subagent that needs the user has a row of its own beside its parent's. What
// is under it shows below both, each time as another row of the list.
func TestInboxShowsASubagentUnderTwoRows(t *testing.T) {
	st, sh, tt := settledPhone(t, 1)
	st.Threads[0].Settled, st.Threads[0].Disposition = false, protocol.DispositionOpen
	st.Threads[0].NeedsAttention = true
	st.UpsertThread(protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "s0", Title: "Helper"})
	st.UpsertThread(protocol.Thread{ID: "deep", Kind: protocol.ThreadKindSubagent, ParentThreadID: "sub", Title: "Deep helper"})
	st.ActiveRequests["sub"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "sub", Status: protocol.RequestStatusPending}}
	perHub(sh, newGroupsUI).subagents["s0"] = true
	perHub(sh, newGroupsUI).subagents["sub"] = true
	sh.ActivityBucket = bucketInbox
	seen, deep := map[string]bool{}, 0
	for _, it := range newInboxView(st, sh, tt.Now()).items {
		if seen[it.key] {
			t.Errorf("two rows with the key %q", it.key)
		}
		seen[it.key] = true
		if it.id == "deep" {
			deep++
		}
	}
	if deep != 2 {
		t.Errorf("the subagent of the subagent shows %d times: %v", deep, seen)
	}
}

// The subagents that show stay so while the phone is on another hub, which has
// its own.
func TestInboxKeepsOpenSubagentsPerHub(t *testing.T) {
	st, _, tt := settledPhone(t, 1)
	list, first := st.Threads, st.ActiveHub
	visit := func(hub state.HubProfileView) {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Threads = hub, list
		st.UpsertThread(protocol.Thread{ID: "x", Kind: protocol.ThreadKindSubagent, ParentThreadID: "s0", Title: "Helper"})
		st.Touch(state.DomainThreads, state.DomainData, state.DomainConnection)
		advanceFrames(tt, 300*time.Millisecond)
	}
	visit(first)
	press(t, tt, "Settled thread 0, 1 subagent, collapsed")
	wantTexts(t, tt, "Helper")
	other := first
	other.ID, other.Name = "hub-2", "Laptop"
	visit(other)
	wantTexts(t, tt, "1 subagent, collapsed")
	visit(first)
	wantTexts(t, tt, "1 subagent, expanded", "Helper")
}

// A subagent from before they had a state of their own says what its glyph shows.
func TestOldSubagentSaysItsStatus(t *testing.T) {
	st, sh, tt := settledPhone(t, 1)
	for id, status := range map[string]protocol.ThreadStatus{"a": protocol.ThreadStatusWorking, "b": protocol.ThreadStatusError, "c": protocol.ThreadStatusIdle} {
		st.UpsertThread(protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, ParentThreadID: "s0", Title: "Helper " + id, Status: status})
	}
	perHub(sh, newGroupsUI).subagents["s0"] = true
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Helper a, Running, ", "Helper b, Error, ", "Helper c, Done, ")
}

// The search finds subagents too. Their thread shows with them unfolded, and
// what the user had folded stays folded after it.
func TestInboxSearchFindsSubagents(t *testing.T) {
	st, sh, tt := settledPhone(t, 3)
	for _, id := range []string{"s0", "s1"} {
		st.UpsertThread(protocol.Thread{ID: "sub-" + id, Kind: protocol.ThreadKindSubagent, ParentThreadID: id, Title: "Parser of " + id})
	}
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Settled, 3, expanded")
	wantTexts(t, tt, "Settled, 3, collapsed")
	search := func(q string) {
		t.Helper()
		sh.searchQuerySig.Set(q)
		advanceFrames(tt, 300*time.Millisecond)
	}
	const line = "Settled thread 0, 1 subagent, "
	search("s0 parser")
	wantTexts(t, tt, "Settled, 1, expanded", line+"expanded", "Parser of s0")
	wantNoTexts(t, tt, "Settled thread 1", "Parser of s1")
	if n := countActivityBuckets(st, sh.SearchQuery, tt.Now()); n.settled != 1 || n.inbox != 0 {
		t.Errorf("counts %+v", n)
	}

	// Folding works in the results, and only there.
	press(t, tt, line+"expanded")
	wantTexts(t, tt, line+"collapsed")
	wantNoTexts(t, tt, "Parser of s0")
	press(t, tt, line+"collapsed")
	wantTexts(t, tt, "Parser of s0")
	press(t, tt, "Settled, 1, expanded")
	wantTexts(t, tt, "Settled, 1, collapsed")
	wantNoTexts(t, tt, "Settled thread 0")
	search("parser")
	wantTexts(t, tt, "Settled, 2, expanded", "Parser of s0", "Parser of s1")

	// Another query, also one that finds nothing, starts anew.
	press(t, tt, "Settled, 2, expanded")
	search("nothing has this")
	search("parser")
	wantTexts(t, tt, "Settled, 2, expanded", "Parser of s0")

	// Neither does it change the Inbox if only the thread is found.
	search("thread 0")
	wantTexts(t, tt, line+"collapsed")
	press(t, tt, line+"collapsed")
	wantTexts(t, tt, line+"expanded", "Parser of s0")

	search("")
	wantTexts(t, tt, "Settled, 3, collapsed")
	press(t, tt, "Settled, 3, collapsed")
	wantTexts(t, tt, line+"collapsed")
	wantNoTexts(t, tt, "Parser of")
}

// The search finds threads on every tab, whichever is open.
func TestInboxSearchFindsThreadsOfAllTabs(t *testing.T) {
	st, sh, tt := settledPhone(t, 1)
	st.UpsertThread(protocol.Thread{ID: "w", Title: "Busy thread", Status: protocol.ThreadStatusWorking})
	st.UpsertThread(protocol.Thread{ID: "i", Title: "Idle thread", Status: protocol.ThreadStatusIdle})
	st.Touch(state.DomainThreads)
	for _, bucket := range []string{bucketInbox, bucketWorking, bucketSettled} {
		sh.ActivityBucket = bucket
		sh.searchQuerySig.Set("thread")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Inbox, 1, expanded", "Idle thread", "Working, 1, expanded", "Busy thread", "Settled, 1, expanded", "Settled thread 0")
		wantNoTexts(t, tt, "Filter Working")
		sh.searchQuerySig.Set("")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Filter Working")
	}
}

func TestInboxSaysThatThreadsLoad(t *testing.T) {
	st, sh, tt := settledPhone(t, 0)
	st.Threads, st.ThreadsListed = nil, false
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Loading threads…")
	wantNoTexts(t, tt, "zero", "No settled")
	sh.searchQuerySig.Set("parser")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Loading threads…")
	wantNoTexts(t, tt, "No matching")
	sh.searchQuerySig.Set("")
	st.ShowThreads(nil)
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	// LIST-09. The empty state is safe to show once the hub answered.
	wantNoTexts(t, tt, "Loading threads…")
	wantTexts(t, tt, "No settled threads.")
}

// A query that finds nothing also ends the folds of the one before it.
func TestInboxFoldsEndWithTheirQuery(t *testing.T) {
	st, sh, tt := settledPhone(t, 2)
	rows := func(query string) int {
		sh.SearchQuery = query
		return len(newInboxView(st, sh, tt.Now()).items)
	}
	all := rows("thread")
	perHub(sh, newGroupsUI).foldsFor("thread")[newInboxView(st, sh, tt.Now()).items[0].group] = true
	if folded := rows("thread"); folded != 1 || all != 3 {
		t.Fatalf("%d rows, folded %d", all, folded)
	}
	rows("nothing has this")
	if again := rows("thread"); again != all {
		t.Errorf("%d rows after another query, want %d", again, all)
	}
}

// Rows stay under a finger, also one whose thread changes its tab, and move again
// once it is up, wherever that is.
func TestInboxRowsStayUnderAFinger(t *testing.T) {
	work := func(st *state.AppState, tt *ui.Tester, status protocol.ThreadStatus) {
		st.UpdateThreadCopies("a", func(th *protocol.Thread) { th.Status = status })
		st.Touch(state.DomainThreads)
		advanceFrames(tt, 200*time.Millisecond)
	}
	far := ui.Point{X: 200, Y: 820} // on the tab bar
	for name, end := range map[string]func(*state.AppState, *Shell, *ui.Tester, ui.Point){
		"up on the row": func(_ *state.AppState, _ *Shell, tt *ui.Tester, at ui.Point) {
			tt.FingerMove(ui.Point{X: at.X, Y: at.Y + 60})
			tt.FingerUp(ui.Point{X: at.X, Y: at.Y + 60})
		},
		"up elsewhere": func(_ *state.AppState, _ *Shell, tt *ui.Tester, _ ui.Point) { tt.FingerMove(far); tt.FingerUp(far) },
		"the view closes": func(_ *state.AppState, sh *Shell, tt *ui.Tester, _ ui.Point) {
			sh.openTab(TabAgents)
			advanceFrames(tt, time.Second)
			sh.openTab(TabInbox)
		},
		"taken by the system": func(_ *state.AppState, _ *Shell, tt *ui.Tester, _ ui.Point) {
			tt.FingerCancel()
			advanceFrames(tt, touchRest+time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, sh, tt := settledPhone(t, 0)
			sh.ActivityBucket = bucketInbox
			st.UpsertThread(protocol.Thread{ID: "a", Title: "First thread", Status: protocol.ThreadStatusIdle})
			st.UpsertThread(protocol.Thread{ID: "b", Title: "Second thread", Status: protocol.ThreadStatusIdle})
			st.Touch(state.DomainThreads)
			sh.touch()
			advanceFrames(tt, 300*time.Millisecond)
			r, ok := tt.Find("Second thread")
			if !ok {
				t.Fatalf("texts=%q", tt.Texts())
			}
			at := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
			tt.FingerDown(at)
			work(st, tt, protocol.ThreadStatusWorking)
			wantTexts(t, tt, "First thread", "Second thread")
			end(st, sh, tt, at)
			advanceFrames(tt, time.Second)
			wantTexts(t, tt, "Second thread")
			wantNoTexts(t, tt, "First thread")
		})
	}
}
