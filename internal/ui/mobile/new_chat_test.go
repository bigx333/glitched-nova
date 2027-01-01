package mobile

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A new chat is in the project of the last chat, not in the first of the list.
func TestPhoneStartsWhereTheUserWas(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.Projects = append(st.Projects, protocol.Project{ID: "p-last", Name: "last", RootPath: "/last"})
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "th-last", ProjectID: "p-last", Status: protocol.ThreadStatusIdle, CreatedAt: now})
	st.UpsertThread(protocol.Thread{ID: "th-crew", ProjectID: "proj-1", CaptainID: "cap", Status: protocol.ThreadStatusIdle, CreatedAt: now.Add(time.Hour)})
	sh.LastThreadID, sh.DraftProjectID = "", ""
	sh.startNewThread(st)
	tt.Frame()
	if sh.DraftProjectID != "p-last" {
		t.Errorf("after a start of the app: in %q", sh.DraftProjectID)
	}
	sh.openThread(st, "th-crew")
	sh.startNewThread(st)
	if sh.DraftProjectID != "proj-1" {
		t.Errorf("from a chat of proj-1: in %q", sh.DraftProjectID)
	}
}

func TestPhoneDismissedSetupGivesTheMessageBack(t *testing.T) {
	for _, shown := range []bool{true, false} {
		_, st, sh, tt, _ := pickPhone(t, "", "notes.txt")
		typeDraft(tt, sh, "Already here")
		st.StartPendingLaunch(&state.PendingLaunch{
			ID: "launch-1", Kind: protocol.ThreadKindThread, Title: "Ship it", ProjectID: "proj-1", StartedAt: time.Now(),
			InitialPrompt: "Ship the login", Attachments: []protocol.Attachment{{ID: "a-1", Filename: "beach.png", MimeType: "image/png"}},
		})
		st.FailPendingLaunch("launch-1", "no space left")
		sh.openThread(st, "launch-1")
		tt.Frame()
		tt.Frame()
		sh.DraftText = "and the logout"
		sh.Sync()
		tt.Frame()
		if shown {
			tapByLabel(t, tt, "Dismiss")
		} else {
			sh.openThread(st, "th-1")
			tt.Frame()
			tt.Frame()
			sh.dismissLaunch(st, "launch-1", false)
			wantDraft(t, tt, sh, "the chat that shows", "")
			sh.startNewThread(st)
		}
		wantDraft(t, tt, sh, "a new chat", "Ship the login\n\nand the logout\n\nAlready here", "beach.png")
		if !sh.ComposingNew || sh.DraftProjectID != "proj-1" {
			t.Errorf("shown %v: composing %v, in %q", shown, sh.ComposingNew, sh.DraftProjectID)
		}
		if tt.Focused("Message") {
			t.Error("the phone's keyboard opened by itself")
		}
	}
}

// What was left unsent in a new chat comes back with its project.
func TestPhoneNewChatKeepsItsProject(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.Projects = append(st.Projects, protocol.Project{ID: "p-b", Name: "b", RootPath: "/b"})
	st.UpsertThread(protocol.Thread{ID: "th-b", ProjectID: "p-b", Status: protocol.ThreadStatusIdle})
	st.UpsertThread(protocol.Thread{ID: "th-a", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle})
	messagesLoaded(st, sh, "th-a", "th-b")
	sh.startNewThread(st)
	sh.DraftProjectID = "p-b"
	tt.Frame()
	typeDraft(tt, sh, "For b")
	sh.openThread(st, "th-a")
	tt.Frame()
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "the new chat", "For b")
	if sh.DraftProjectID != "p-b" {
		t.Errorf("the text for p-b is in %q", sh.DraftProjectID)
	}
	sh.clearDraft()
	sh.openThread(st, "th-a")
	tt.Frame()
	sh.startNewThread(st)
	if sh.DraftProjectID != "proj-1" {
		t.Errorf("with nothing written: in %q", sh.DraftProjectID)
	}
}

// A phone that was started again knows a failed launch from the hub alone.
func TestPhoneDismissedSetupGivesItsFilesBackAfterARestart(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.ApplyLaunches([]protocol.Launch{{
		ID: "pending-1", Rev: 3, Status: protocol.LaunchFailed, Kind: protocol.ThreadKindThread, Title: "Ship it", ProjectID: "proj-1",
		Prompt: "Ship the login", Error: "no space left", Attachments: []protocol.Attachment{{ID: "f", Filename: "notes.txt", MimeType: "text/plain"}},
	}}, time.Now())
	sh.openThread(st, "pending-1")
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Dismiss")
	wantDraft(t, tt, sh, "a new chat", "Ship the login", "notes.txt")
}

// The hub's text has the time in UTC.
func TestPhoneFailedSetupSaysTheLocalTime(t *testing.T) {
	st, sh, tt := navPhone(t)
	at := time.Now().Add(2 * time.Hour)
	st.ApplyLaunches([]protocol.Launch{{ID: "pending-1", Rev: 3, Status: protocol.LaunchFailed, Kind: protocol.ThreadKindThread, Title: "Ship it", ProjectID: "proj-1",
		Prompt: "Ship the login", Error: "No more starts until " + protocol.UTCMinute(at) + "."}}, time.Now())
	sh.openThread(st, "pending-1")
	tt.Frame()
	tt.Frame()
	if want := "No more starts until " + state.LocalTimes(protocol.UTCMinute(at)) + "."; !tt.HasExactText(want) {
		t.Errorf("no %q in %q", want, tt.Texts())
	}
}
