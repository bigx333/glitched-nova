package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// readThreads has one record for each thread that a page asked the hub for,
// as the lists that the hub keeps sending leave many out. Whatever answer a
// thread comes in, noteRead writes it. Answers only keep the IDs they named, so
// a late one can't bring back what is known to have changed since.
type readThreads struct {
	byID    map[string]*protocol.Thread
	deleted map[string]bool
	crew    map[string]crewIDs // by the thread that ReadCrew was asked about
}

type crewIDs struct{ children, crew []string }

// noteRead records threads and returns their IDs. The newer record of a thread
// stays, and a deleted thread stays deleted.
func (s *AppState) noteRead(threads ...protocol.Thread) []string {
	if s.read.byID == nil {
		s.read.byID = make(map[string]*protocol.Thread)
	}
	ids := make([]string, 0, len(threads))
	for _, t := range threads {
		if !slices.Contains(ids, t.ID) {
			ids = append(ids, t.ID)
		}
		if was := s.read.byID[t.ID]; !s.read.deleted[t.ID] && (was == nil || !was.UpdatedAt.After(t.UpdatedAt)) {
			s.read.byID[t.ID] = &t
		}
	}
	return ids
}

// readOne returns the record of a thread, or nil. It takes over what the lists
// say that isn't older, as they may leave the thread out again.
func (s *AppState) readOne(id string) *protocol.Thread {
	th := s.read.byID[id]
	if listed, ok := s.listedThread(id); ok && th != nil && !th.UpdatedAt.After(listed.UpdatedAt) {
		*th = *listed
	}
	return th
}

// readOf returns the records of ids.
func (s *AppState) readOf(ids []string) []protocol.Thread {
	var out []protocol.Thread
	for _, id := range ids {
		if t := s.readOne(id); t != nil {
			out = append(out, *t)
		}
	}
	return out
}

func (s *AppState) forgetRead(id string) {
	if s.read.deleted == nil {
		s.read.deleted = make(map[string]bool)
	}
	delete(s.read.byID, id)
	s.read.deleted[id] = true
}

// NoteCrewRead keeps what ReadCrew got for a thread. What failed, or wasn't
// asked for, stays as it was.
func (s *AppState) NoteCrewRead(threadID string, read CrewRead) {
	ids := s.read.crew[threadID]
	if read.ChildrenErr == nil {
		ids.children = s.noteRead(read.Children...)
	}
	if read.CrewErr == nil && read.WithCrew {
		ids.crew = s.noteRead(read.Crew...)
	}
	if s.read.crew == nil {
		s.read.crew = make(map[string]crewIDs)
	}
	s.read.crew[threadID] = ids
	s.Touch(DomainThreads)
}

// CrewReadOf returns the children and the crew that NoteCrewRead kept.
func (s *AppState) CrewReadOf(threadID string) (children, crew []protocol.Thread) {
	ids := s.read.crew[threadID]
	return s.readOf(ids.children), s.readOf(ids.crew)
}

// ReadsDeferred reports whether the thread's machine can't be asked now, or
// would have to be woken for it.
func (s *AppState) ReadsDeferred(threadID string) bool {
	return s.Connection != ConnConnected || s.MachineAsleep(s.threadHostID(threadID))
}

// archivedOf returns the threads of ids that are still archived.
func (s *AppState) archivedOf(ids []string) []protocol.Thread {
	return slices.DeleteFunc(s.readOf(ids), func(t protocol.Thread) bool { return !t.Archived })
}
