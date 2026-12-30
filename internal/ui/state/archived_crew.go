package state

import (
	"context"
	"iter"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// ArchivedCrew is a Captain's archived crew, which no roster carries.
type ArchivedCrew struct {
	List []protocol.Thread
	Err  string // why the last fetch failed

	// members is the current crew and asked the one that List was fetched for:
	// crew only become archived by leaving it, so nothing else needs a fetch.
	members, asked string
	loading        bool
	left           []string // threads deleted or brought back since the fetch began
}

// ArchivedCrewOf returns what is known of the Captain's archived crew.
func (s *AppState) ArchivedCrewOf(captainID string) ArchivedCrew {
	a := s.archivedCrew[captainID]
	if a == nil {
		return ArchivedCrew{}
	}
	out := *a
	out.List = slices.DeleteFunc(slices.Clone(a.List), func(t protocol.Thread) bool { return !t.Archived }) // one was brought back
	return out
}

// ReadsDeferred reports whether the thread's machine can't be asked now, or
// would have to be woken for it.
func (s *AppState) ReadsDeferred(threadID string) bool {
	return s.Connection != ConnConnected || s.MachineAsleep(s.threadHostID(threadID))
}

// NoteCrewRead keeps what ReadCrew got for a thread, as the lists that the hub
// keeps sending may leave some of them out. What failed stays as it was.
func (s *AppState) NoteCrewRead(threadID string, read CrewRead) {
	was := s.crewReads[threadID]
	if read.ChildrenErr != nil {
		read.Children = was.Children
	}
	if read.CrewErr != nil || !read.WithCrew {
		read.Crew = was.Crew
	}
	if s.crewReads == nil {
		s.crewReads = make(map[string]CrewRead)
	}
	s.crewReads[threadID] = read
	s.Touch(DomainThreads)
}

// CrewReadOf returns what NoteCrewRead kept.
func (s *AppState) CrewReadOf(threadID string) CrewRead { return s.crewReads[threadID] }

// readCopies yields the copies of a thread in what pages asked the hub for.
func (s *AppState) readCopies(id string) iter.Seq[*protocol.Thread] {
	return func(yield func(*protocol.Thread) bool) {
		in := func(list []protocol.Thread) bool {
			i := slices.IndexFunc(list, func(t protocol.Thread) bool { return t.ID == id })
			return i < 0 || yield(&list[i])
		}
		for _, crew := range s.archivedCrew {
			if !in(crew.List) {
				return
			}
		}
		for _, read := range s.crewReads {
			if !in(read.Crew) || !in(read.Children) {
				return
			}
		}
	}
}

// leftArchivedCrew keeps the thread out of answers that are on their way, or no
// longer if it is archived again.
func (s *AppState) leftArchivedCrew(id string, left bool) {
	for _, crew := range s.archivedCrew {
		crew.left = slices.DeleteFunc(crew.left, func(l string) bool { return l == id })
		if left && crew.loading {
			crew.left = append(crew.left, id)
		}
	}
}

func (s *AppState) removeReadCopies(id string) {
	without := func(list []protocol.Thread) []protocol.Thread {
		return slices.DeleteFunc(list, func(t protocol.Thread) bool { return t.ID == id })
	}
	for _, crew := range s.archivedCrew {
		crew.List = without(crew.List)
	}
	s.leftArchivedCrew(id, true)
	for of, read := range s.crewReads {
		read.Children, read.Crew = without(read.Children), without(read.Crew)
		s.crewReads[of] = read
	}
}

// LoadArchivedCrew fetches the Captain's archived crew once for each membership
// of its crew: members are their IDs, or "" until they are known. It does
// nothing while ReadsDeferred. With fresh it asks again for the same members, as
// where they are shown again or the machine is back.
func (s *AppState) LoadArchivedCrew(captainID, members string, fresh bool) {
	a := s.archivedCrew[captainID]
	if a == nil {
		a = &ArchivedCrew{}
		if s.archivedCrew == nil {
			s.archivedCrew = make(map[string]*ArchivedCrew)
		}
		s.archivedCrew[captainID] = a
	}
	a.members = members
	if fresh {
		a.asked = ""
	}
	if members == "" || members == a.asked || a.loading || s.Backend == nil || s.ReadsDeferred(captainID) {
		return
	}
	params := protocol.ThreadListParams{HostID: "local", CaptainID: captainID, IncludeArchived: true, IncludeSubagent: true}
	if th, _ := s.FindThread(captainID); th != nil && th.HostID != "" {
		params.HostID = th.HostID
	}
	a.loading, a.left, a.asked = true, nil, members
	hub, run := s.OnHub(s.RunAsync)
	var res protocol.ThreadListResult
	run(15*time.Second, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadList, params, &res)
	}, func(err error) {
		a.loading, a.Err = false, ""
		if err != nil {
			a.Err = err.Error()
		} else {
			a.List = slices.DeleteFunc(res.Threads, func(t protocol.Thread) bool { return !t.Archived || slices.Contains(a.left, t.ID) })
		}
		s.Touch(DomainThreads)
		s.LoadArchivedCrew(captainID, a.members, false) // the crew may have changed meanwhile
	})
}

// ReloadArchivedCrew fetches them anew after the last fetch failed.
func (s *AppState) ReloadArchivedCrew(captainID string) {
	if a := s.archivedCrew[captainID]; a != nil {
		s.LoadArchivedCrew(captainID, a.members, true)
	}
}
