package state

import (
	"context"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// readThreads has one record for each thread that a page asked the hub for,
// as the lists that the hub keeps sending leave many out. Whatever answer a
// thread comes in, noteRead writes it. Answers only keep the IDs they named, so
// a late one can't bring back what is known to have changed since.
type readThreads struct {
	access  map[string]runAccess
	byID    map[string]*protocol.Thread
	refresh map[string]*chatRefresh
	deleted map[string]time.Time // when deleted, zero once a later list had it again
	crew    map[string]crewIDs   // by the thread that ReadCrew was asked about
}

type chatRefresh struct {
	done    bool // Already read for these lists.
	again   bool // Another list arrived. Use the answer and ask once more.
	changed bool // This chat changed. Discard the answer and ask again.
}

type crewIDs struct{ children, crew []string }

// noteRead records threads and returns their IDs. What is newer of a thread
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
		if _, was := s.read.deleted[t.ID]; was {
			continue
		}
		if s.read.byID[t.ID] == nil { // A list may have got a newer one meanwhile.
			first := protocol.Thread{}
			s.updateThreadCopies(t.ID, func(have *protocol.Thread) {
				if !first.UpdatedAt.After(have.UpdatedAt) {
					first = *have // Of the same time, the rosters come last.
				}
			})
			s.read.byID[t.ID] = &first
		}
		s.latest(t)
	}
	return ids
}

// latest returns the newer of an answer about a thread and its record, and
// writes that to every copy there is. Without a record it's the answer. Of the
// same UpdatedAt, the one applied later counts.
func (s *AppState) latest(t protocol.Thread) protocol.Thread {
	was := s.read.byID[t.ID]
	if was != nil && was.UpdatedAt.After(t.UpdatedAt) {
		t = *was
	}
	s.noteRunAccess(&t)
	if was != nil {
		s.updateThreadCopies(t.ID, func(have *protocol.Thread) { *have = t })
	}
	return t
}

// noteListed is latest for all threads of a list. Every place that applies one
// calls it, as the lists may leave a thread out again.
func (s *AppState) noteListed(threads []protocol.Thread) {
	for i := range threads {
		if s.ThreadDeleted(threads[i].ID) {
			s.read.deleted[threads[i].ID] = time.Time{}
		}
		threads[i] = s.latest(threads[i])
	}
}

// FilterThreadList leaves out deletions the hub couldn't have known about
// when asked. Only a list requested after a deletion may bring a chat back.
func (s *AppState) FilterThreadList(threads []protocol.Thread, asked time.Time) []protocol.Thread {
	return slices.DeleteFunc(threads, func(th protocol.Thread) bool {
		return s.read.deleted[th.ID].After(asked)
	})
}

// ThreadsUnknown is what a list without threads says as long as the hub hasn't
// told which there are, "" after that.
func (s *AppState) ThreadsUnknown() string {
	switch {
	case s.ThreadsListed || len(s.Threads) > 0:
		return ""
	case s.Connection == ConnDisconnected:
		return "Threads show once the hub is back"
	default:
		return "Loading threads…"
	}
}

// ShowThreads replaces the list of threads by a new one of the hub.
func (s *AppState) ShowThreads(threads []protocol.Thread) {
	s.beforeThreadList()
	s.Threads = threads
	s.ThreadsSeq++
	s.ThreadsListed = true
	s.noteListed(threads)
	s.RestorePendingThreads()
	s.threadsAreListed()
}

// ShowSubagents replaces the list of subagents by a new one of the hub.
func (s *AppState) ShowSubagents(subagents []protocol.Thread) {
	s.beforeThreadList()
	s.Subagents = subagents
	s.noteListed(subagents)
}

// ShowCaptains replaces the list of Captains by a new one of the hub.
func (s *AppState) ShowCaptains(captains []protocol.Thread) {
	s.Captains = captains
	s.noteListed(captains)
	for _, pl := range s.PendingLaunches {
		if pl.Kind == protocol.ThreadKindCaptain {
			s.showPendingLaunch(pl)
		}
	}
}

// The phone shows a chat without a window tab, and a desktop tab can be
// open without its chat being on screen.
func (s *AppState) eachOpenThread(f func(string)) {
	for _, tab := range s.Tabs {
		if tab.Route.Kind == RouteThread {
			f(tab.Route.ID)
		}
	}
	for _, chat := range s.chats {
		f(chat.threadID)
	}
}

// beforeThreadList keeps the last known state of an open chat even if the
// next list drops it and the individual read fails or returns an older copy.
func (s *AppState) beforeThreadList() {
	for id, read := range s.read.refresh {
		if read.done {
			delete(s.read.refresh, id)
		} else {
			read.again = true
			if s.ThreadListed(id) {
				// A newer list had this chat, even if the next one drops it.
				read.changed = true
			}
		}
	}
	s.eachOpenThread(func(id string) {
		if s.read.byID[id] == nil && !IsPendingLaunchID(id) {
			if th, ok := s.FindThread(id); ok {
				s.noteRead(*th)
			}
		}
	})
}

// A live event or a local edit can change a thread without changing UpdatedAt.
func (s *AppState) chatChanged(id string) {
	if read := s.read.refresh[id]; read != nil && !read.done {
		read.changed = true
	}
}

// RefreshOpenThreads asks about chats missing from the hub's lists.
func (s *AppState) RefreshOpenThreads() {
	s.eachOpenThread(s.RefreshChat)
}

// RefreshChat reads an unlisted chat once per list, even when several tabs
// show it. A roster or an earlier individual read may still have an old copy.
func (s *AppState) RefreshChat(id string) {
	if id == "" || IsPendingLaunchID(id) || s.ThreadDeleted(id) || s.ThreadListed(id) ||
		s.read.refresh[id] != nil || s.BringingBack(id) || s.Backend == nil {
		return
	}
	if s.read.refresh == nil {
		s.read.refresh = make(map[string]*chatRefresh)
	}
	read := &chatRefresh{}
	s.read.refresh[id] = read
	var th protocol.Thread
	hub, run := s.OnHub(s.RunAsync)
	run(0, func(ctx context.Context) (err error) {
		th, err = hub.GetThread(ctx, id)
		return err
	}, func(err error) {
		if s.read.refresh[id] != read {
			return // The thread was deleted.
		}
		read.done = true
		if s.ThreadListed(id) || s.BringingBack(id) {
			return
		}
		// On a busy hub another list may arrive during every read.
		// Show the answer before asking again unless this chat changed.
		if !read.changed && err == nil && th.ID == id {
			s.NoteArchived(th)
			if latest, ok := s.KnownThread(id); ok {
				s.syncTabTitle(*latest)
				if len(s.PendingRequestsFor(id)) > 0 {
					s.syncThreadAttention(id)
				}
			}
			if !read.again {
				return
			}
		}
		delete(s.read.refresh, id)
		if read.again || read.changed {
			s.eachOpenThread(func(open string) {
				if open == id {
					s.RefreshChat(id)
				}
			})
		}
	})
}

// ForgetThread takes a deleted thread out of the lists and the records. No late
// answer to a page brings it back.
func (s *AppState) ForgetThread(id string) {
	isIt := func(th protocol.Thread) bool { return th.ID == id }
	s.Threads = slices.DeleteFunc(s.Threads, isIt)
	s.Captains = slices.DeleteFunc(s.Captains, isIt)
	s.Subagents = slices.DeleteFunc(s.Subagents, isIt)
	s.Archived.List = slices.DeleteFunc(s.Archived.List, isIt)
	for captain, roster := range s.CaptainRosters {
		s.CaptainRosters[captain] = slices.DeleteFunc(roster, isIt)
	}
	s.Archived.removed++
	s.forgetRead(id)
}

// ThreadDeleted reports whether the thread was deleted and no list had it since,
// so that a late answer about it alone doesn't count.
func (s *AppState) ThreadDeleted(id string) bool { return !s.read.deleted[id].IsZero() }

// readOf returns the records of ids.
func (s *AppState) readOf(ids []string) []protocol.Thread {
	var out []protocol.Thread
	for _, id := range ids {
		if t := s.read.byID[id]; t != nil {
			out = append(out, *t)
		}
	}
	return out
}

// AsRead returns threads that a page read by their records, as they are by now.
func (s *AppState) AsRead(threads []protocol.Thread) []protocol.Thread {
	ids := make([]string, len(threads))
	for i := range threads {
		ids[i] = threads[i].ID
	}
	return s.readOf(ids)
}

func (s *AppState) forgetRead(id string) {
	if s.read.deleted == nil {
		s.read.deleted = make(map[string]time.Time)
	}
	delete(s.read.refresh, id)
	delete(s.read.byID, id)
	delete(s.read.access, id)
	s.read.deleted[id] = time.Now()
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
