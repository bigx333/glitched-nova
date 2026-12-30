package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type movingHub struct{ BaseBackend }

func (movingHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{ID: p.ID, Title: "moved", ProjectID: *p.ProjectID, UpdatedAt: time.Now()}, nil
}

// The reply to a move can come after the thread was deleted, and after the lists
// that the hub sent for that.
func TestLateReplyDoesNotBringADeletedThreadBack(t *testing.T) {
	s := NewAppState(movingHub{})
	s.ShowThreads([]protocol.Thread{{ID: "one"}, {ID: "other"}})
	var answer func()
	moved := false
	s.MoveThreadToProject(func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(t.Context())
		answer = func() { done(err) }
	}, "one", "p", "checkout", "", "", func() { moved = true })
	s.ApplyHint(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: "one"})
	s.ShowThreads([]protocol.Thread{{ID: "other"}})
	answer()
	if _, ok := s.KnownThread("one"); ok || len(s.Threads) != 1 || moved || len(s.Toasts) != 0 {
		t.Errorf("it is back: %+v, moved %v, toasts %+v", s.Threads, moved, s.Toasts)
	}
}

// A whole list is what the hub has. If that has the thread again, answers about
// it count again.
func TestListedThreadIsNotDeleted(t *testing.T) {
	s := NewAppState(nil)
	for kind, show := range map[protocol.ThreadKind]func([]protocol.Thread){
		protocol.ThreadKindThread: s.ShowThreads, protocol.ThreadKindCaptain: s.ShowCaptains, protocol.ThreadKindSubagent: s.ShowSubagents,
	} {
		th := protocol.Thread{ID: string(kind), Kind: kind}
		s.UpsertThread(th)
		s.RemoveThread(th.ID)
		s.UpsertThread(th)
		if _, ok := s.KnownThread(th.ID); ok {
			t.Errorf("a deleted %s is back", kind)
		}
		show([]protocol.Thread{th})
		th.Title = "new"
		s.UpsertThread(th)
		if got, ok := s.KnownThread(th.ID); !ok || got.Title != "new" {
			t.Errorf("a listed %s doesn't change: %+v", kind, got)
		}
		show(nil) // It is one of too many, or its machine doesn't answer.
		s.UpsertThread(th)
		if _, ok := s.KnownThread(th.ID); !ok {
			t.Errorf("a %s that came back counts as deleted again", kind)
		}
	}
}

// A list from before the deletion doesn't open the way for a read from then.
func TestLateListAndReadBringNothingBack(t *testing.T) {
	s := NewAppState(nil)
	kid := func() []protocol.Thread { return []protocol.Thread{{ID: "kid", Kind: protocol.ThreadKindSubagent}} }
	s.ShowSubagents(kid())
	s.RemoveThread("kid")
	s.ShowSubagents(kid())
	s.ShowSubagents(nil)
	s.NoteCrewRead("parent", CrewRead{Children: kid()})
	if children, _ := s.CrewReadOf("parent"); len(children) != 0 {
		t.Errorf("the deleted child is back: %+v", children)
	}
}

// A launch that the hub lists again shows its placeholder again.
func TestLaunchThatIsListedAgainShows(t *testing.T) {
	s := NewAppState(nil)
	l := protocol.NewLaunch(protocol.LaunchStartParams{ID: "pending-1", Title: "Go", Thread: &protocol.ThreadCreateParams{}}, time.Now())
	l.Rev = 1
	s.ApplyLaunch(l)
	s.ApplyLaunches(nil, time.Now().Add(time.Minute))
	if _, ok := s.FindThread(l.ID); ok {
		t.Fatal("the placeholder of a launch that is gone stays")
	}
	l.Rev = 2
	s.ApplyLaunch(l)
	if _, ok := s.FindThread(l.ID); !ok {
		t.Error("the placeholder doesn't come back")
	}
}

// Another client deleted the thread before this one heard that its launch ended.
func TestLaunchOfADeletedThreadLeavesNothing(t *testing.T) {
	s := NewAppState(nil)
	l := protocol.NewLaunch(protocol.LaunchStartParams{ID: "pending-1", Title: "Go", Thread: &protocol.ThreadCreateParams{}}, time.Now())
	l.Rev = 1
	s.ApplyLaunch(l)
	s.OpenOrFocusThread(l.ID)
	s.RemoveThread("real")
	l.Rev, l.Status, l.Thread = 2, protocol.LaunchDone, &protocol.Thread{ID: "real"}
	s.ApplyLaunch(l)
	if len(s.Threads) != 0 || s.PendingLaunch(l.ID) != nil {
		t.Errorf("left: %+v, launch %+v", s.Threads, s.PendingLaunch(l.ID))
	}
	for _, tab := range s.Tabs {
		if tab.Route.ID == l.ID || tab.Route.ID == "real" {
			t.Errorf("a tab still shows %q", tab.Route.ID)
		}
	}
}
