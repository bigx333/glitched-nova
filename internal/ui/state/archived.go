package state

import (
	"context"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// ArchivedThreads is what is known of the archived threads. The hub leaves
// them out of Threads, which it sends again on every change.
type ArchivedThreads struct {
	List    []protocol.Thread
	Loaded  bool
	Loading bool
	Err     error // why the last load failed

	seq uint64 // ThreadsSeq as the load that List is from began
	// failedAt is ThreadsSeq as the load that failed last began.
	failedAt uint64

	back    InFlight // threads that are brought back
	removed int      // counts threads that were deleted
}

// ArchivedStale reports whether threads have changed since the hub was asked
// for the archived ones that are listed.
func (s *AppState) ArchivedStale() bool {
	return !s.Archived.Loaded || s.Archived.seq != s.ThreadsSeq
}

// ArchivedDue is ArchivedStale, but false after a load that failed until
// threads change again, so that nothing asks over and over.
func (s *AppState) ArchivedDue() bool {
	a := s.Archived
	return !a.Loading && s.ArchivedStale() && (a.Err == nil || a.failedAt != s.ThreadsSeq)
}

// LoadArchivedThreads asks the hub for the archived threads.
func (s *AppState) LoadArchivedThreads() { s.loadArchivedThreads(true) }

// loadArchivedThreads drops an answer that threads changed under, as it may
// have one that is gone, and asks once more. That answer counts in any case,
// or a busy hub would never show any; it is stale, if they changed again.
func (s *AppState) loadArchivedThreads(askAgain bool) {
	if s.Backend == nil || s.Archived.Loading {
		return
	}
	seq := s.ThreadsSeq
	s.Archived.Loading = true
	s.Touch(DomainThreads)
	hub, run := s.OnHub(s.RunAsync)
	var res protocol.ThreadListResult
	run(30*time.Second, func(ctx context.Context) error {
		var err error
		res, err = hub.ListThreads(ctx, protocol.ThreadListParams{IncludeArchived: true})
		return err
	}, func(err error) {
		s.Archived.Loading = false
		if err == nil && askAgain && s.ThreadsSeq != seq {
			s.loadArchivedThreads(false)
			return
		}
		if s.Archived.Err = err; err != nil {
			s.Archived.failedAt = seq
		} else {
			s.Archived.Loaded, s.Archived.seq = true, seq
			s.Archived.List = slices.DeleteFunc(res.Threads, func(th protocol.Thread) bool { return !th.Archived })
		}
		s.Touch(DomainThreads)
	})
}

// ThreadListed reports whether the lists that the hub keeps sending have the
// thread. They leave out archived ones.
func (s *AppState) ThreadListed(id string) bool {
	th, ok := s.KnownThread(id)
	if !ok {
		return false
	}
	for i := range s.Archived.List {
		if &s.Archived.List[i] == th {
			return false
		}
	}
	for read := range s.readCopies(id) {
		if read == th {
			return false
		}
	}
	return true
}

// NoteArchived keeps what the hub said of a thread that its lists leave out, or
// forgets the thread if it isn't archived any more.
func (s *AppState) NoteArchived(th protocol.Thread) {
	for read := range s.readCopies(th.ID) {
		*read = th
		s.Touch(DomainThreads)
	}
	if !th.Archived {
		for _, crew := range s.archivedCrew {
			crew.outdated = true
		}
	}
	at := slices.IndexFunc(s.Archived.List, func(a protocol.Thread) bool { return a.ID == th.ID })
	switch {
	case at >= 0 && th.Archived:
		s.Archived.List[at] = th
	case at >= 0:
		s.Archived.List = slices.Delete(slices.Clone(s.Archived.List), at, at+1)
	case th.Archived:
		s.Archived.List = append(slices.Clone(s.Archived.List), th)
	default:
		return
	}
	s.Touch(DomainThreads)
}

// ThreadsRemoved counts the threads that were deleted, for who has to tell
// whether an answer can still have one of them.
func (s *AppState) ThreadsRemoved() int { return s.Archived.removed }

// BringingBack reports whether the thread is on its way out of the archive.
func (s *AppState) BringingBack(id string) bool { return s.Archived.back.Has(id)() }

// BringBack takes a thread out of the archive. It is there again once the hub has
// done it.
func (s *AppState) BringBack(id string) {
	var th protocol.Thread
	var known error
	seq, removed := s.ThreadsSeq, s.Archived.removed
	s.Archived.back.RunOnHub(s, id, func(ctx context.Context, hub Backend) error {
		if err := hub.ArchiveThread(ctx, id, false); err != nil {
			return err
		}
		th, known = hub.GetThread(ctx, id)
		return nil
	}, func(err error) {
		switch {
		case err != nil:
			s.PushToast(ToastError, "Not unarchived", err.Error())
		case known != nil || th.ID != id || seq != s.ThreadsSeq || removed != s.Archived.removed:
			// The hub has sent its lists since, or is about to. They are newer.
			s.Touch(DomainThreads)
		case th.Archived:
			s.NoteArchived(th) // again, by someone else
		default:
			s.NoteArchived(th)
			s.UpsertThread(th)
		}
	})
}
