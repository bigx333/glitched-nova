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

	again bool // asked for during a load
}

// LoadArchivedThreads asks the hub for the archived threads.
func (s *AppState) LoadArchivedThreads() {
	if s.Backend == nil {
		return
	}
	if s.Archived.Loading {
		s.Archived.again = true
		return
	}
	s.Archived.Loading = true
	s.Touch(DomainThreads)
	hub, run := s.OnHub(s.RunAsync)
	var res protocol.ThreadListResult
	run(30*time.Second, func(ctx context.Context) error {
		var err error
		res, err = hub.ListThreads(ctx, protocol.ThreadListParams{IncludeArchived: true})
		return err
	}, func(err error) {
		again := s.Archived.again
		s.Archived.again, s.Archived.Loading, s.Archived.Err = false, false, err
		if err == nil {
			s.Archived.Loaded = true
			s.Archived.List = slices.DeleteFunc(res.Threads, func(th protocol.Thread) bool { return !th.Archived })
		}
		s.Touch(DomainThreads)
		if again {
			s.LoadArchivedThreads()
		}
	})
}
