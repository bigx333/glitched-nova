package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// archiveHub keeps what a thread was last told.
type archiveHub struct {
	BaseBackend
	archived bool
	calls    int
}

func (h *archiveHub) ArchiveThread(_ context.Context, _ string, archive bool) error {
	h.archived = archive
	h.calls++
	return nil
}

func (h *archiveHub) GetThread(_ context.Context, id string) (protocol.Thread, error) {
	return protocol.Thread{ID: id, Title: "T", Archived: h.archived, UpdatedAt: time.Now()}, nil
}

func TestArchiveCanBeUndone(t *testing.T) {
	hub := &archiveHub{}
	s := NewAppState(hub)
	s.UpsertThread(protocol.Thread{ID: "t", Title: "T"})
	s.ArchiveThread(func(_ time.Duration, work func(context.Context) error, done func(error)) {
		done(work(context.Background()))
	}, "t")
	if !hub.archived || len(s.Toasts) != 1 || s.Toasts[0].ActionLabel != "Undo" || s.Toasts[0].Body != "T" {
		t.Fatalf("archived %v, toasts %+v", hub.archived, s.Toasts)
	}
	s.Toasts[0].OnAction()
	for end := time.Now().Add(5 * time.Second); hub.calls < 2 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if th, _ := s.KnownThread("t"); hub.archived || th == nil || th.Archived {
		t.Errorf("after Undo: on the hub %v, here %+v", hub.archived, th)
	}
}

// The toast outlives a switch to another hub, which has no such thread.
func TestArchiveUndoStaysOnItsHub(t *testing.T) {
	hub := &archiveHub{}
	s := NewAppState(hub)
	s.OfferUnarchive("Archived", "T", []string{"t"})
	undo := s.Toasts[0].OnAction
	s.ResetForHubSwitch()
	undo()
	time.Sleep(20 * time.Millisecond)
	if hub.calls != 0 || len(s.Toasts) == 0 || s.Toasts[len(s.Toasts)-1].Title != "Not unarchived" {
		t.Errorf("%d calls, toasts %+v", hub.calls, s.Toasts)
	}
}
