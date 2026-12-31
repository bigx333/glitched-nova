package state

import (
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

// What a chat says at its end whose agent works, or waits for the user.
const (
	WorkingTitle    = "Thinking…"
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

// CrewWorking reports whether a crew member counts as "working" in crew
// summaries (sidebar Captain row, Overview "Captain crew" card).
func CrewWorking(t protocol.Thread) bool {
	return t.Status == protocol.ThreadStatusWorking || t.Status == protocol.ThreadStatusBackground
}

// CrewGroup sorts a Captain's crew for its filter. Each member is in exactly
// one of CrewBusy, CrewIdle and CrewDone.
type CrewGroup int

const (
	CrewBusy CrewGroup = iota // CrewWorking
	CrewIdle                  // neither working nor done, as failed
	CrewDone                  // settled or archived
)

func (g CrewGroup) String() string {
	return [...]string{"Working", "Idle", "Done"}[g]
}

// CrewGroupOf returns the group that t is in by its state. A CrewList has those
// that need the user in CrewBusy as well. New work on a settled thread reopens
// it; a flag left behind on one that is working does not make it done.
func CrewGroupOf(t protocol.Thread) CrewGroup {
	switch {
	case t.Archived:
		return CrewDone
	case CrewWorking(t):
		return CrewBusy
	case t.Disposition == protocol.DispositionSettled, t.Disposition == "" && t.Settled:
		return CrewDone
	}
	return CrewIdle
}

// ResolveCaptainCrew returns every crew member of captain. Membership is the
// union of CaptainMeta.CrewIDs, cached threads whose CaptainID is the
// Captain, and the fetched roster (captain.crewList, which also carries
// kind=subagent crew that never reach the thread cache). Each member's data
// is taken from the cache by ID when present, whatever its CaptainID says,
// since the cache refreshes on every thread hint; otherwise from the roster.
// Archived members are dropped. Order follows the roster, then cache-only
// crew. unresolved counts CrewIDs with no data in either source yet.
func ResolveCaptainCrew(captain protocol.Thread, roster, cached []protocol.Thread) (crew []protocol.Thread, unresolved int) {
	var crewIDs []string
	if captain.CaptainMeta != nil {
		crewIDs = captain.CaptainMeta.CrewIDs
	}
	member := make(map[string]bool, len(crewIDs)+len(roster))
	for _, id := range crewIDs {
		member[id] = true
	}
	for _, t := range roster {
		member[t.ID] = true
	}
	cacheByID := make(map[string]protocol.Thread)
	var cacheOrder []string
	archived := make(map[string]bool)
	for _, t := range cached {
		if t.Archived {
			archived[t.ID] = true
			continue
		}
		if !member[t.ID] && t.CaptainID != captain.ID {
			continue
		}
		if _, dup := cacheByID[t.ID]; !dup {
			cacheOrder = append(cacheOrder, t.ID)
		}
		cacheByID[t.ID] = t
	}
	seen := map[string]bool{"": true, captain.ID: true}
	for _, t := range roster {
		if seen[t.ID] || t.Archived || archived[t.ID] {
			continue
		}
		seen[t.ID] = true
		if ct, ok := cacheByID[t.ID]; ok {
			t = ct
		}
		crew = append(crew, t)
	}
	for _, id := range cacheOrder {
		if !seen[id] {
			seen[id] = true
			crew = append(crew, cacheByID[id])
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

// CaptainCrew resolves a Captain's crew from the synced cache and the shared
// roster (see ResolveCaptainCrew).
func (s *AppState) CaptainCrew(captain protocol.Thread) (crew []protocol.Thread, unresolved int) {
	return ResolveCaptainCrew(captain, s.CaptainRosters[captain.ID], s.Threads)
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
// a thread of another one has the same name. It is "" if the app doesn't know it.
func (s *AppState) NoticeTitle(threadID string) string {
	th, ok := s.FindThread(threadID)
	if !ok || strings.TrimSpace(th.Title) == "" {
		return ""
	}
	title := strings.TrimSpace(th.Title)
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
// which of them need the user, using the same resolution as the Overview
// "Captain crew" card.
func (s *AppState) CaptainCrewStats(captain protocol.Thread) (crewCount, workingCrew int, needYou []protocol.Thread) {
	crew, unresolved := s.CaptainCrew(captain)
	for _, th := range crew {
		if CrewWorking(th) {
			workingCrew++
		}
		if s.NeedsYou(th) {
			needYou = append(needYou, th)
		}
	}
	return len(crew) + unresolved, workingCrew, needYou
}

// CrewSummary is the crew line of a Captain's row: "3 crew", or
// "3 crew · 1 working" while any crew member is working.
func CrewSummary(crewCount, workingCrew int) string {
	if workingCrew > 0 {
		return fmt.Sprintf("%d crew · %d working", crewCount, workingCrew)
	}
	return fmt.Sprintf("%d crew", crewCount)
}
