package state

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

// What a chat says at its end whose agent works, or waits for the user.
const (
	WorkingTitle    = "Thinking…"
	CompactingTitle = "Compacting…"
	WaitingForTitle = "Waiting for you"
)

// WaitsForUser reports whether the agent of th goes on only once the user has
// answered. The cards of clarify_questions and request_credentials can stay
// open while it works on: they stop its run only as long as such a call runs.
// The hub doesn't say which call made a card, so another one counts for the
// moment that it takes.
func (s *AppState) WaitsForUser(th *protocol.Thread) bool {
	pending := s.PendingRequestsFor(th.ID)
	if th.ActiveRunID == "" || len(pending) == 0 {
		return th.Status == protocol.ThreadStatusWaiting || len(pending) > 0
	}
	return slices.ContainsFunc(pending, func(r protocol.RuntimeRequest) bool {
		if r.ToolName != "clarify_questions" && r.ToolName != "request_credentials" {
			return true
		}
		return slices.ContainsFunc(s.ActiveTurnItems[th.ID], func(it protocol.TurnItem) bool {
			if it.Phase != protocol.TurnPhaseForming && it.Phase != protocol.TurnPhaseRunning {
				return false
			}
			// tool_call calls another tool, which its input names. Codex says
			// only the name of tool_call itself.
			return hasSuffixASCIIFold(it.ToolName, r.ToolName) ||
				hasSuffixASCIIFold(it.ToolName, "tool_call") && (strings.Contains(it.InputSummary, r.ToolName) || it.InputSummary == it.ToolName)
		})
	})
}

// What a thread says whose agent waits for its own work in the background.
const (
	BackgroundLabel = "In background"
	BackgroundTitle = "Waiting for background work"
)

// StatusLabel is the word for a thread's status in a chip.
func StatusLabel(s protocol.ThreadStatus) string {
	if s == protocol.ThreadStatusBackground {
		return "in background"
	}
	return string(s)
}

// CrewWorking reports whether t itself is at work. Whom the apps count as
// working is up to CrewGrouper.
func CrewWorking(t protocol.Thread) bool {
	return t.Status == protocol.ThreadStatusWorking || t.Status == protocol.ThreadStatusBackground ||
		t.Status == protocol.ThreadStatusIdle && t.ActiveRunID != "" // between two turns
}

// CrewGroup sorts crew for all that count or list them. Each member is in
// exactly one of CrewBusy, CrewIdle and CrewDone.
type CrewGroup int

const (
	CrewBusy CrewGroup = iota // at work, or about to be
	CrewIdle                  // not done, but nothing goes on: failed, stopped, waits for an answer, never ran
	CrewDone                  // the last run completed and left nothing open, or settled or archived by hand
)

func (g CrewGroup) String() string {
	return [...]string{"Working", "Idle", "Done"}[g]
}

// CrewGrouper tells the group of crew as things are now.
type CrewGrouper struct {
	st   *AppState
	busy map[string]bool // threads with a subagent at work, at any depth
}

// CrewGrouper is for one pass over the crew: it doesn't follow later changes.
func (s *AppState) CrewGrouper() CrewGrouper {
	g := CrewGrouper{st: s, busy: map[string]bool{}}
	known := s.knownThreads()
	for _, t := range known {
		if t.Kind != protocol.ThreadKindSubagent || t.Archived || !s.crewAtWork(*t) && t.WaitingMessage != protocol.MessageComing {
			continue
		}
		for id := t.ParentThreadID; id != "" && !g.busy[id]; {
			g.busy[id] = true
			up := known[id]
			if up == nil {
				break
			}
			id = up.ParentThreadID
		}
	}
	return g
}

// Of returns the group of t.
func (g CrewGrouper) Of(t protocol.Thread) CrewGroup {
	switch {
	case t.Archived:
		return CrewDone
	case g.st.crewAtWork(t):
		return CrewBusy
	case g.st.NeedsYou(t), g.st.PendingLaunch(t.ID) != nil:
		return CrewIdle
	case g.busy[t.ID], t.WaitingMessage == protocol.MessageComing:
		return CrewBusy
	case crewSettled(t):
		return CrewDone
	case t.Status == protocol.ThreadStatusIdle && t.LastRunStatus == protocol.RunStatusCompleted && t.WaitingMessage == "" && !t.AsksCaptain:
		return CrewDone
	}
	return CrewIdle
}

// crewAtWork reports whether t works or is being set up.
func (s *AppState) crewAtWork(t protocol.Thread) bool {
	launch := s.PendingLaunch(t.ID)
	return CrewWorking(t) || launch != nil && !launch.Failed
}

// crewSettled reports whether the user or the Captain put t away by hand.
func crewSettled(t protocol.Thread) bool {
	return t.Disposition == protocol.DispositionSettled || t.Disposition == "" && t.Settled
}

// knownThreads returns the threads of the lists, the rosters and more by ID, each
// as the first of them has it.
func (s *AppState) knownThreads(more ...protocol.Thread) map[string]*protocol.Thread {
	out := make(map[string]*protocol.Thread, len(s.Threads)+len(s.Subagents))
	add := func(threads []protocol.Thread) {
		for i := range threads {
			if id := threads[i].ID; out[id] == nil && id != "" {
				out[id] = &threads[i]
			}
		}
	}
	add(s.Threads)
	add(s.Subagents)
	for i := range s.Captains {
		add(s.CaptainRosters[s.Captains[i].ID])
	}
	add(more)
	return out
}

// ResolveCaptainCrew returns every crew member of captain. Membership is the
// union of CaptainMeta.CrewIDs, cached threads whose CaptainID is the
// Captain, and the fetched roster (captain.crewList, which also carries
// kind=subagent crew that never reach the thread cache). Each member's data
// is taken from the cache by ID when present, whatever its CaptainID says,
// since the cache refreshes on every thread hint; otherwise from the roster.
// Archived members are dropped, and so are the subagents that crew started: the
// hub gives them the Captain of the crew, but they aren't its crew. Order
// follows the roster, then cache-only crew. unresolved counts CrewIDs with no
// data in either source yet.
func ResolveCaptainCrew(captain protocol.Thread, roster, cached []protocol.Thread) (crew []protocol.Thread, unresolved int) {
	found, unresolved := resolveCrew(&captain, roster, cached)
	return copyThreads(found), unresolved
}

func copyThreads(threads []*protocol.Thread) []protocol.Thread {
	var out []protocol.Thread
	for _, t := range threads {
		out = append(out, *t)
	}
	return out
}

// resolveCrew is ResolveCaptainCrew without copies of the threads, as it runs on
// every update of one.
func resolveCrew(captain *protocol.Thread, roster []protocol.Thread, cached ...[]protocol.Thread) (crew []*protocol.Thread, unresolved int) {
	var crewIDs []string
	if captain.CaptainMeta != nil {
		crewIDs = captain.CaptainMeta.CrewIDs
	}
	member := make(map[string]bool, len(crewIDs)+len(roster))
	starts := make(map[string]bool, len(crewIDs)+len(roster)) // threads whose subagents are theirs
	for _, id := range crewIDs {
		member[id], starts[id] = true, true
	}
	note := func(t *protocol.Thread) { starts[t.ID] = t.ID != captain.ID && t.Kind != protocol.ThreadKindCaptain }
	for i := range roster {
		member[roster[i].ID] = true
		note(&roster[i])
	}
	cacheByID := make(map[string]*protocol.Thread)
	var cacheOrder []string
	archived := make(map[string]bool)
	for _, list := range cached {
		for i := range list {
			t := &list[i]
			note(t)
			if t.Archived {
				archived[t.ID] = true
				continue
			}
			if !member[t.ID] && t.CaptainID != captain.ID || cacheByID[t.ID] != nil {
				continue
			}
			cacheOrder = append(cacheOrder, t.ID)
			cacheByID[t.ID] = t
		}
	}
	join := func(t *protocol.Thread) {
		if t.Kind != protocol.ThreadKindSubagent || !starts[t.ParentThreadID] {
			crew = append(crew, t)
		}
	}
	seen := map[string]bool{"": true, captain.ID: true}
	for i := range roster {
		t := &roster[i]
		if seen[t.ID] || t.Archived || archived[t.ID] {
			continue
		}
		seen[t.ID] = true
		if ct := cacheByID[t.ID]; ct != nil {
			t = ct
		}
		join(t)
	}
	for _, id := range cacheOrder {
		if !seen[id] {
			seen[id] = true
			join(cacheByID[id])
		}
	}
	for _, id := range crewIDs {
		if !seen[id] && !archived[id] {
			seen[id] = true
			unresolved++
		}
	}
	return crew, unresolved
}

// CaptainCrew resolves a Captain's crew from the synced lists and the shared
// roster (see ResolveCaptainCrew).
func (s *AppState) CaptainCrew(captain protocol.Thread) (crew []protocol.Thread, unresolved int) {
	return s.CaptainCrewIn(captain, s.CaptainRosters[captain.ID])
}

// CaptainCrewIn is CaptainCrew with a roster that isn't shared yet.
func (s *AppState) CaptainCrewIn(captain protocol.Thread, roster []protocol.Thread) (crew []protocol.Thread, unresolved int) {
	found, unresolved := resolveCrew(&captain, roster, s.Threads, s.Subagents)
	return copyThreads(found), unresolved
}

// CaptainsCrew returns the crew of all Captains, each once: those that the rows
// of the Captains count.
func (s *AppState) CaptainsCrew() []protocol.Thread { return copyThreads(s.captainsCrew()) }

func (s *AppState) captainsCrew() []*protocol.Thread {
	var out []*protocol.Thread
	seen := map[string]bool{}
	for i := range s.Captains {
		c := &s.Captains[i]
		if c.Archived || c.ArchivedAt != nil {
			continue
		}
		crew, _ := resolveCrew(c, s.CaptainRosters[c.ID], s.Threads, s.Subagents)
		for _, t := range crew {
			if !seen[t.ID] {
				seen[t.ID] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// AgentsAtWork counts the crew at work and the active runs, for a badge.
func (s *AppState) AgentsAtWork() int {
	n, groups := 0, s.CrewGrouper()
	crew := make(map[string]bool)
	for _, t := range s.captainsCrew() {
		crew[t.ID] = true
		if groups.Of(*t) == CrewBusy {
			n++
		}
	}
	for i := range s.Threads {
		if t := &s.Threads[i]; !crew[t.ID] && s.ActiveRun(t) {
			n++
		}
	}
	return n
}

// ActiveRun reports whether th, which is no crew, is one of the active runs: a
// thread of the user's own that works or waits for the user.
func (s *AppState) ActiveRun(th *protocol.Thread) bool {
	return !th.Archived && th.ArchivedAt == nil && th.Kind != protocol.ThreadKindSubagent && !s.IsCaptain(*th) &&
		(th.AtWork() || th.Status == protocol.ThreadStatusWaiting || len(s.PendingRequestsFor(th.ID)) > 0)
}

// OtherSubagents returns the subagents that aren't in crew, or with under only
// those that crew started, at any depth. roster is one that isn't shared yet.
func (s *AppState) OtherSubagents(crew []protocol.Thread, under bool, roster ...protocol.Thread) []protocol.Thread {
	member := make(map[string]bool, len(crew))
	for i := range crew {
		member[crew[i].ID] = true
	}
	known := s.knownThreads(roster...)
	belongs := func(t *protocol.Thread) bool {
		seen := map[string]bool{}
		for t = known[t.ParentThreadID]; t != nil && !seen[t.ID]; t = known[t.ParentThreadID] {
			if member[t.ID] {
				return true
			}
			seen[t.ID] = true
		}
		return false
	}
	var out []protocol.Thread
	for id, t := range known {
		if t.Kind == protocol.ThreadKindSubagent && !t.Archived && t.ArchivedAt == nil && !member[id] && !s.IsCaptain(*t) && (!under || belongs(t)) {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b protocol.Thread) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// SubagentRows are the subagents to list beside crew: those at work and those
// that need the user. The page of the thread that started them has the rest.
func (s *AppState) SubagentRows(subagents []protocol.Thread) (rows []CrewRow, working int) {
	groups := s.CrewGrouper()
	for _, t := range subagents {
		r := CrewRow{Thread: t, NeedsYou: s.NeedsYou(t), Group: groups.Of(t)}
		if r.Group == CrewBusy {
			working++
		}
		if r.NeedsYou || r.Group == CrewBusy {
			rows = append(rows, r)
		}
	}
	slices.SortStableFunc(rows, func(a, b CrewRow) int {
		if a.NeedsYou == b.NeedsYou {
			return 0
		} else if a.NeedsYou {
			return -1
		}
		return 1
	})
	return rows, working
}

// CrewNeedsYouLabel is the Captain row subtitle while crew, not the Captain
// itself, wait on the user.
func CrewNeedsYouLabel(n int) string {
	if n == 1 {
		return "Crew needs you"
	}
	return fmt.Sprintf("%d crew need you", n)
}

// AllCrew returns the crew of every Captain and all other threads that work
// for one, as subagents, each once. Archived ones are left out. A thread's
// data is taken from the cache before the rosters, as in ResolveCaptainCrew.
func (s *AppState) AllCrew() []protocol.Thread {
	member := make(map[string]bool) // by a Captain's list, not the thread's own data
	seen := map[string]bool{"": true}
	for i := range s.Captains {
		seen[s.Captains[i].ID] = true
		if meta := s.Captains[i].CaptainMeta; meta != nil {
			for _, id := range meta.CrewIDs {
				member[id] = true
			}
		}
	}
	for _, roster := range s.CaptainRosters {
		for i := range roster {
			member[roster[i].ID] = true
		}
	}
	var crew []protocol.Thread
	add := func(threads []protocol.Thread) {
		for i := range threads {
			t := &threads[i]
			if seen[t.ID] {
				continue
			}
			seen[t.ID] = true // an archived one too: no older copy brings it back
			if !t.Archived && t.ArchivedAt == nil && notice.IsCrew(*t, member[t.ID]) {
				crew = append(crew, *t)
			}
		}
	}
	add(s.Threads)
	add(s.Subagents)
	for i := range s.Captains {
		add(s.CaptainRosters[s.Captains[i].ID])
	}
	return crew
}

// TellsRunEnd returns what to say of the end of a run. ok is false if the
// user gets neither a notification nor a sound.
func (s *AppState) TellsRunEnd(threadID string, end protocol.RunEndDelta) (what string, ok bool) {
	// Only for a completed run that may be anyone's does it matter whether it is crew.
	crew := end.Status == protocol.RunStatusCompleted && end.StartedBy == "" &&
		slices.ContainsFunc(s.AllCrew(), func(th protocol.Thread) bool { return th.ID == threadID })
	return notice.RunEnd(end.Status, end.StartedBy, crew)
}

// QuietRunEnd reports whether a run that completed is no news for the user.
func (s *AppState) QuietRunEnd(threadID string, end protocol.RunEndDelta) bool {
	_, tells := s.TellsRunEnd(threadID, end)
	return end.Status == protocol.RunStatusCompleted && !tells
}

// NoticeTitle returns a thread's name for its notifications, with its project if
// a thread of another one has the same name.
func (s *AppState) NoticeTitle(th protocol.Thread) string {
	title := strings.TrimSpace(th.Title)
	if title == "" {
		return ""
	}
	twin := func(o protocol.Thread) bool {
		return o.ID != th.ID && !o.Archived && o.ProjectID != th.ProjectID && strings.EqualFold(strings.TrimSpace(o.Title), title)
	}
	if slices.ContainsFunc(slices.Concat(s.Threads, s.Captains, s.AllCrew()), twin) {
		if i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID }); i >= 0 {
			return title + " · " + s.Projects[i].Name
		}
	}
	return title
}

// ApplyCaptainRosters stores crew rosters fetched at generation gen
// (NextRosterGen, taken before fetching). A Captain whose fetch failed
// (absent from fetched) keeps its previous roster so crew status never blinks
// out. A roster older than the one applied is ignored, and only the newest
// fetch prunes Captains no longer listed. Fetches from before a hub switch
// are dropped. reqsToken is RequestsSeq taken with gen: a crew member whose
// requests changed since (e.g. answered) keeps its local attention state
// rather than the fetched one.
func (s *AppState) ApplyCaptainRosters(captains []protocol.Thread, fetched map[string][]protocol.Thread, gen, reqsToken uint64) {
	if gen <= s.rosterFloor {
		return
	}
	if s.rosterApplied == nil {
		s.rosterApplied = make(map[string]uint64)
	}
	latest := gen >= s.rosterMaxGen
	if latest {
		s.rosterMaxGen = gen
		s.rosterListed = make(map[string]bool, len(captains))
		for _, c := range captains {
			s.rosterListed[c.ID] = true
		}
	}
	next := make(map[string][]protocol.Thread, len(s.CaptainRosters)+len(fetched))
	for id, r := range s.CaptainRosters {
		next[id] = r
	}
	var changed []string
	for id, r := range fetched {
		// An older fetch only updates Captains the newest one still lists.
		if gen >= s.rosterApplied[id] && s.rosterListed[id] {
			next[id] = r
			s.noteListed(r)
			s.rosterApplied[id] = gen
			for _, t := range r {
				if s.requestsChangedAt[t.ID] > reqsToken {
					changed = append(changed, t.ID)
				}
			}
		}
	}
	if latest {
		for id := range next {
			if !s.rosterListed[id] {
				delete(next, id)
				delete(s.rosterApplied, id)
			}
		}
	}
	s.CaptainRosters = next
	for _, id := range changed {
		s.syncThreadAttention(id)
	}
	s.Touch(DomainThreads)
}

// NextRosterGen returns a new roster fetch generation. Safe from any goroutine.
func (s *AppState) NextRosterGen() uint64 { return s.rosterGen.Add(1) }

// CaptainCrewStats counts a Captain's crew, how many of them are working and
// which of them need the user, as all lists of them do.
func (s *AppState) CaptainCrewStats(captain protocol.Thread) (crewCount, workingCrew int, needYou []protocol.Thread) {
	return s.CrewGrouper().CaptainStats(captain)
}

// CaptainStats is CaptainCrewStats for a list of several Captains.
func (g CrewGrouper) CaptainStats(captain protocol.Thread) (crewCount, workingCrew int, needYou []protocol.Thread) {
	crew, _ := resolveCrew(&captain, g.st.CaptainRosters[captain.ID], g.st.Threads, g.st.Subagents)
	for _, th := range crew {
		if g.Of(*th) == CrewBusy {
			workingCrew++
		}
		if g.st.NeedsYou(*th) {
			needYou = append(needYou, *th)
		}
	}
	return len(crew), workingCrew, needYou
}

// CrewSummary is the crew line of a Captain's row: "3 crew", or
// "3 crew · 1 working" while any crew member is working.
func CrewSummary(crewCount, workingCrew int) string {
	if workingCrew > 0 {
		return fmt.Sprintf("%d crew · %d working", crewCount, workingCrew)
	}
	return fmt.Sprintf("%d crew", crewCount)
}
