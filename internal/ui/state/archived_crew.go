package state

import (
	"context"
	"time"

	"glitched-nova/internal/protocol"
)

// ArchivedCrew is a Captain's archived crew, which no roster carries.
type ArchivedCrew struct {
	List []protocol.Thread // set by ArchivedCrewOf
	Err  string            // why the last fetch failed

	// members is the current crew and asked the one that List was fetched for:
	// crew only become archived by leaving it, so nothing else needs a fetch.
	members, asked string
	loading        bool
	ids            []string // that the last answer named
}

// ArchivedCrewOf returns what is known of the Captain's archived crew.
func (s *AppState) ArchivedCrewOf(captainID string) ArchivedCrew {
	a := s.archivedCrew[captainID]
	if a == nil {
		return ArchivedCrew{}
	}
	out := *a
	out.List = s.archivedOf(a.ids)
	return out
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
	a.loading, a.asked = true, members
	hub, run := s.OnHub(s.RunAsync)
	var res protocol.ThreadListResult
	run(15*time.Second, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadList, params, &res)
	}, func(err error) {
		a.loading, a.Err = false, ""
		if err != nil {
			a.Err = err.Error()
		} else {
			a.ids = s.noteRead(res.Threads...)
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
