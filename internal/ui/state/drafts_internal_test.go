package state

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// What is typed while a thread is being set up goes on in the thread.
func TestADraftFollowsItsLaunch(t *testing.T) {
	s := NewAppState(nil)
	s.ActiveHub.ID = "hub-1"
	pending := "pending-1"
	s.PendingLaunches[pending] = &PendingLaunch{}
	s.SetDraft("hub-1", pending, ComposerDraft{Text: "and then"})
	if d := s.Draft(pending); d.Text != "and then" {
		t.Fatalf("while it starts: %+v", d)
	}
	saved := false
	s.LoadDrafts(s.Drafts(), func() { saved = true })
	s.ApplyLaunch(protocol.Launch{ID: pending, Rev: 1, Status: protocol.LaunchDone, Thread: &protocol.Thread{ID: "th-1"}})
	if d := s.Drafts()["hub-1 th-1"]; d.Text != "and then" || !saved {
		t.Fatalf("the thread has %+v, saved %v", d, saved)
	}
	// The composer of the launch goes after that.
	s.SetDraft("hub-1", pending, ComposerDraft{Text: "and then this"})
	if d := s.Drafts(); len(d) != 1 || d["hub-1 th-1"].Text != "and then this" {
		t.Errorf("drafts %+v", d)
	}
}

func TestADraftWrittenBeforeTheHubIsKnownIsOfThatHub(t *testing.T) {
	s := NewAppState(nil)
	s.ActiveHub.ID = ""
	s.SetDraft("", "th-1", ComposerDraft{Text: "early"})
	s.ActiveHub.ID = "hub-1"
	if d := s.Draft("th-1"); d.Text != "early" {
		t.Errorf("it has %+v", d)
	}
}

// The hub forgets a launch a day after it is done.
func TestADraftOfAForgottenLaunchGoesToNewThread(t *testing.T) {
	s := NewAppState(nil)
	s.ActiveHub.ID = "hub-1"
	s.LoadDrafts(map[string]ComposerDraft{"hub-1 pending-1": {Text: "and then"}}, nil)
	s.ApplyLaunches(nil, time.Now())
	if project, ok := s.LeftNewThread(); !ok || project != "" || s.Draft(NewThreadChat("")).Text != "and then" {
		t.Errorf("drafts %+v", s.Drafts())
	}
}
