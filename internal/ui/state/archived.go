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
