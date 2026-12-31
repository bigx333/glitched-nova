package state_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func ask(st *state.AppState, threadID, id string, at time.Time) {
	st.ActiveRequests[threadID] = append(st.ActiveRequests[threadID], protocol.RuntimeRequest{
		ID: id, ThreadID: threadID, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", CreatedAt: at,
	})
	st.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
		th.NeedsAttention, th.Status, th.AttentionReason = true, protocol.ThreadStatusWaiting, "Allow Bash"
	})
}

func shownIDs(st *state.AppState, threadID string) string {
	var ids []string
	for _, r := range st.RequestsShownIn(threadID) {
		ids = append(ids, r.ThreadID+"/"+r.ID)
	}
	return strings.Join(ids, " ")
}

func attentionIDs(st *state.AppState) string {
	var ids []string
	for _, th := range st.AttentionThreads() {
		ids = append(ids, th.ID)
	}
	return strings.Join(ids, " ")
}

func crewState() *state.AppState {
	st := state.NewAppState(nil)
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Apollo", CaptainMeta: &protocol.CaptainMeta{CrewIDs: []string{"listed"}}}
	st.Captains = []protocol.Thread{captain, {ID: "other-cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk"}}
	st.Threads = []protocol.Thread{
		captain,
		{ID: "crew", CaptainID: "cap", Title: "Painter", HostID: "box"},
		{ID: "listed", Title: "Added by hand"},
		{ID: "alone", Title: "No crew"},
	}
	st.Subagents = []protocol.Thread{{ID: "reviewer", Kind: protocol.ThreadKindSubagent, ParentThreadID: "crew", Title: "Reviewer"}}
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "rostered", Title: "On the roster"}}}
	st.Hosts = []protocol.Host{{ID: "box", Name: "workshop", Status: protocol.HostStatusOnline}}
	return st
}

func TestCaptainShowsTheRequestsOfItsCrew(t *testing.T) {
	st := crewState()
	t0 := time.Now()
	ask(st, "reviewer", "r4", t0.Add(4*time.Second))
	ask(st, "crew", "r1", t0.Add(time.Second))
	ask(st, "listed", "r2", t0.Add(2*time.Second))
	ask(st, "rostered", "r3", t0.Add(3*time.Second))
	ask(st, "alone", "r5", t0)
	ask(st, "cap", "own", t0.Add(9*time.Second))

	if got, want := shownIDs(st, "cap"), "cap/own crew/r1 listed/r2 rostered/r3 reviewer/r4"; got != want {
		t.Errorf("the Captain shows %q, want %q", got, want)
	}
	if got := shownIDs(st, "other-cap"); got != "" {
		t.Errorf("another Captain shows %q", got)
	}
	if got := shownIDs(st, "crew"); got != "crew/r1 reviewer/r4" {
		t.Errorf("the crew thread shows %q", got)
	}
	if got := attentionIDs(st); got != "cap alone" {
		t.Errorf("Needs you lists %q, want each request once", got)
	}
}

func TestParentShowsOnlyRequestsDownSubagentLinks(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{
		{ID: "main"},
		{ID: "side", Kind: protocol.ThreadKindSideThread, ParentThreadID: "main"},
	}
	st.Subagents = []protocol.Thread{
		{ID: "child", Kind: protocol.ThreadKindSubagent, ParentThreadID: "main"},
		{ID: "leaf", Kind: protocol.ThreadKindSubagent, ParentThreadID: "child"},
		{ID: "helper", Kind: protocol.ThreadKindSubagent, ParentThreadID: "side"},
	}
	now := time.Now()
	ask(st, "leaf", "r", now)
	if got := attentionIDs(st); got != "leaf" {
		t.Errorf("Needs you lists %q for one request", got)
	}
	ask(st, "child", "r", now.Add(time.Second))
	ask(st, "main", "r", now.Add(2*time.Second))
	ask(st, "side", "s", now)
	ask(st, "helper", "h", now)

	for id, want := range map[string]string{
		"main":  "main/r leaf/r child/r",
		"child": "child/r leaf/r",
		"leaf":  "leaf/r",
		"side":  "side/s helper/h",
	} {
		if got := shownIDs(st, id); got != want {
			t.Errorf("%s shows %q, want %q", id, got, want)
		}
	}
}

func TestCaptainNeedsYouWhileItsCrewAsk(t *testing.T) {
	st := crewState()
	ask(st, "crew", "r1", time.Now())
	captain := st.Captains[0]
	if !st.NeedsYou(captain) || st.NeedsYouItself(captain) || attentionIDs(st) != "cap" {
		t.Fatalf("NeedsYou = %v, itself = %v, list = %q", st.NeedsYou(captain), st.NeedsYouItself(captain), attentionIDs(st))
	}
	if got := st.AttentionLabel(captain); got != "Crew: Painter · Allow Bash" {
		t.Errorf("reason = %q", got)
	}
	title, place, elsewhere := st.RequestOrigin("cap", st.RequestsShownIn("cap")[0])
	if title != "Painter" || place.Name != "workshop" || !elsewhere {
		t.Errorf("origin = %q on %+v, %v", title, place, elsewhere)
	}

	st.AnswerRequest("crew", "r1", protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{Decision: "allow"})
	if st.NeedsYou(captain) || attentionIDs(st) != "" || shownIDs(st, "cap") != "" {
		t.Errorf("after the answer the list is %q and the Captain shows %q", attentionIDs(st), shownIDs(st, "cap"))
	}
}

// A request must stay in the list when its Captain can't stand for it.
func TestCrewRequestStaysListedWithoutItsCaptain(t *testing.T) {
	for name, change := range map[string]func(*state.AppState){
		"archived": func(st *state.AppState) { st.Captains[0].Archived, st.Threads[0].Archived = true, true },
		"missing": func(st *state.AppState) {
			st.Captains, st.Threads = st.Captains[1:], st.Threads[1:]
		},
		"on a machine that is away": func(st *state.AppState) {
			st.Hosts = append(st.Hosts, protocol.Host{ID: "gone", Status: protocol.HostStatusOffline})
			st.Captains[0].HostID, st.Threads[0].HostID = "gone", "gone"
		},
		"on an unknown machine": func(st *state.AppState) { st.Captains[0].HostID, st.Threads[0].HostID = "nowhere", "nowhere" },
	} {
		t.Run(name, func(t *testing.T) {
			st := crewState()
			change(st)
			ask(st, "crew", "r1", time.Now())
			ask(st, "reviewer", "r2", time.Now()) // only in Subagents
			if got := attentionIDs(st); got != "crew reviewer" {
				t.Errorf("Needs you lists %q, want the threads that ask", got)
			}
			if got := shownIDs(st, "cap"); got != "" {
				t.Errorf("the Captain shows %q", got)
			}
		})
	}
}

// Threads that name each other as parents must not hang the app.
func TestCrewRequestWithParentsInALoop(t *testing.T) {
	st := crewState()
	st.Threads = append(st.Threads, protocol.Thread{ID: "a", ParentThreadID: "b"}, protocol.Thread{ID: "b", ParentThreadID: "a"})
	ask(st, "a", "r1", time.Now())
	if got := attentionIDs(st); got != "a" {
		t.Errorf("Needs you lists %q", got)
	}
}

func TestLateAnswerIsToldAndKeepsTheCardClosed(t *testing.T) {
	st := crewState()
	ask(st, "crew", "r1", time.Now())
	takeBack := st.AnswerRequest("crew", "r1", protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{Decision: "allow"})
	st.AnswerDone(state.ErrAlreadyAnswered, takeBack)
	if shownIDs(st, "cap") != "" {
		t.Error("the card came back")
	}
	if !slices.ContainsFunc(st.Toasts, func(x state.Toast) bool { return strings.Contains(x.Title, "already closed") }) {
		t.Errorf("toasts = %+v", st.Toasts)
	}
}
