package mobile

import (
	"context"
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestPhoneMessageSentDuringAnUploadGoesOnceAfterIt(t *testing.T) {
	const text = "Look at this"
	elsewhere := func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
		sh.startNewThread(st)
		tt.Frame()
	}
	for name, tc := range map[string]struct {
		after func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) // Send
		err   error
		sent  bool
		draft string
	}{
		"the chat stays open":  {sent: true},
		"another chat is open": {after: elsewhere, sent: true},
		"it is open again": {after: func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			elsewhere(t, st, sh, tt)
			sh.openThread(st, "th-1")
			tt.Frame()
		}, sent: true},
		"the upload fails": {err: errors.New("no room"), draft: text},
		"it fails unseen":  {after: elsewhere, err: errors.New("no room"), draft: text},
		"it can't be kept unseen": {after: func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			elsewhere(t, st, sh, tt)
			st.LoadUnsent(nil, nil, errors.New("no list"))
			st.Backend.(*uploadBackend).during = func(context.Context) { st.Connection = state.ConnReconnecting }
		}, draft: text},
		"the user takes it back": {after: func(t *testing.T, _ *state.AppState, _ *Shell, tt *ui.Tester) {
			tapByLabel(t, tt, "Don't send yet")
		}, draft: text},
		"the user edits it": {after: func(_ *testing.T, _ *state.AppState, sh *Shell, _ *ui.Tester) {
			sh.setDraftText(text + "!")
		}, draft: text + "!"},
	} {
		t.Run(name, func(t *testing.T) {
			be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
			typeDraft(tt, sh, text)
			st.Connection = state.ConnReconnecting // The upload can't begin yet.
			pickFrom(t, tt, "Files")
			be.err = tc.err
			tapByLabel(t, tt, "Send message")
			tt.Frame()
			if len(be.sent) != 0 || !sh.waits() || !tt.HasText("Sends when the upload is done") {
				t.Fatalf("sent %+v, waits %v; texts %q", be.sent, sh.waits(), tt.Texts())
			}
			if tc.after != nil {
				tc.after(t, st, sh, tt)
			}
			st.Connection = state.ConnConnected
			sh.uploadNext(st)
			tt.Frame()
			if n := len(be.sent); tc.sent != (n == 1) || n == 1 && len(be.sent[0].AttachmentIDs) != 1 {
				t.Errorf("before the chat opens again: sent %+v", be.sent)
			}
			sh.uploadNext(st) // nothing is left to send
			sh.openThread(st, "th-1")
			tt.Frame()

			if !tc.sent {
				if len(be.sent) != 0 || sh.waits() {
					t.Errorf("sent %+v, waits %v", be.sent, sh.waits())
				}
				wantDraft(t, tt, sh, "not sent", tc.draft, "notes.txt")
				return
			}
			if len(be.sent) != 1 {
				t.Fatalf("sent %d times", len(be.sent))
			}
			if m := be.sent[0]; m.ThreadID != "th-1" || m.Text != text || len(m.AttachmentIDs) != 1 {
				t.Errorf("sent %+v", m)
			}
			wantDraft(t, tt, sh, "sent", "")
		})
	}
}

func TestPhoneNewThreadThatWaitsStaysADraftOnceLeft(t *testing.T) {
	for name, leave := range map[string]func(st *state.AppState, sh *Shell){
		"another chat": func(st *state.AppState, sh *Shell) { sh.openThread(st, "th-1") },
		"Back":         func(st *state.AppState, sh *Shell) { sh.goBack(st) },
		"another tab":  func(st *state.AppState, sh *Shell) { sh.ShowTab(TabInbox) },
	} {
		t.Run(name, func(t *testing.T) {
			be, st, sh, tt, _ := pickPhone(t, "", "notes.txt")
			sh.ShowTab(TabInbox)
			tt.Frame()
			sh.startNewThread(st)
			tt.Frame()
			typeDraft(tt, sh, "Start here")
			st.Connection = state.ConnReconnecting
			pickFrom(t, tt, "Files")
			tapByLabel(t, tt, "Send message")
			if !sh.waits() {
				t.Fatal("it doesn't wait")
			}
			leave(st, sh)
			tt.Frame()
			shown := sh.ActiveThreadID
			if shown == "" && (sh.ComposingNew || sh.ActiveTab != TabInbox) {
				t.Fatal("the new chat still shows")
			}
			st.Connection = state.ConnConnected
			sh.uploadNext(st)
			tt.Frame()
			if len(be.uploads) != 1 {
				t.Errorf("uploaded %+v", be.uploads)
			}
			if len(st.PendingLaunches) != 0 || sh.ActiveThreadID != shown {
				t.Errorf("%d launches, thread %q shows", len(st.PendingLaunches), sh.ActiveThreadID)
			}
			sh.startNewThread(st)
			wantDraft(t, tt, sh, "the new chat", "Start here", "notes.txt")
		})
	}
}

// What the user changes meanwhile counts, except how it was sent. The settings
// of the chat that shows are not those of the message.
func TestPhoneMessageThatWaitsGoesWithTheSettingsOfThen(t *testing.T) {
	for _, where := range []string{"the chat", "another chat", "Inbox"} {
		be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
		changeChat(st, tt, func() {
			st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
			for i := range st.Providers {
				st.Providers[i].Capabilities.SteerInFlight = true
				for j := range st.Providers[i].Models {
					st.Providers[i].Models[j].Speeds = []protocol.ModelSpeed{protocol.ModelSpeedFast}
				}
			}
		})
		typeDraft(tt, sh, "Look")
		st.Connection = state.ConnReconnecting
		pickFrom(t, tt, "Files")
		sendMobileMessage(st, sh, "th-1", "claude", "before", "", "", "", "", "", "queue")
		sendMobileMessage(st, sh, "th-1", "claude", "before", "", "", "", "", "", "steer")
		th, _ := st.FindThread("th-1")
		now := *th
		now.ModelID, now.Speed = "claude-sonnet-4-5", protocol.ModelSpeedStandard
		st.UpsertThread(now)
		switch where {
		case "another chat":
			sh.startNewThread(st)
			tt.Frame()
			if sh.sendWaits[sh.DraftChat] != nil {
				t.Fatal("the chat still shows")
			}
		case "Inbox": // whose composer stays that of the chat
			sh.ShowTab(TabInbox)
			tt.Frame()
		}
		sh.DraftSpeed = protocol.ModelSpeedFast
		st.Connection = state.ConnConnected
		sh.uploadNext(st)
		if len(be.sent) != 1 || be.sent[0].ModelID != "claude-sonnet-4-5" || be.sent[0].Delivery != "queue" || be.sent[0].Speed != protocol.ModelSpeedStandard {
			t.Errorf("in %s: sent %+v", where, be.sent)
		}
	}
}

func TestPhoneCompositionTakesAWaitingMessageBack(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
	typeDraft(tt, sh, "Look")
	st.Connection = state.ConnReconnecting
	pickFrom(t, tt, "Files")
	tapByLabel(t, tt, "Send message")
	if !sh.waits() {
		t.Fatal("send did not wait for the upload")
	}
	sh.ComposerEl.Focus()
	tt.Frame()
	tt.Compose(" here", 5)
	if !sh.composerText.Composing() || sh.draftTextSig.Peek() != "Look" {
		t.Fatal("expected an uncommitted edit")
	}
	st.Connection = state.ConnConnected
	sh.uploadNext(st)
	tt.Frame()
	if len(be.sent) != 0 || sh.waits() {
		t.Fatalf("sent %+v, waits %v", be.sent, sh.waits())
	}
	tt.TextInputState().Client.UnmarkText()
	wantDraft(t, tt, sh, "after upload", "Look here", "notes.txt")
}

func TestPhoneNewLineTakesAWaitingMessageBack(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
	typeDraft(tt, sh, "Look")
	st.Connection = state.ConnReconnecting
	pickFrom(t, tt, "Files")
	tapByLabel(t, tt, "Send message")
	sh.setDraftText("Look\n")
	tt.Frame()
	st.Connection = state.ConnConnected
	sh.uploadNext(st)
	if len(be.sent) != 0 || sh.waits() {
		t.Errorf("sent %+v, waits %v", be.sent, sh.waits())
	}
}

// chatHub answers for a chat that its lists leave out.
type chatHub struct {
	*uploadBackend
	chat protocol.Thread
	err  error
	asks int
}

func (h *chatHub) GetThread(context.Context, string) (protocol.Thread, error) {
	h.asks++
	return h.chat, h.err
}

func TestPhoneMessageThatWaitsAsksForItsChat(t *testing.T) {
	for name, listed := range map[string]bool{"the hub has it": true, "it hasn't": false} {
		be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
		hub := &chatHub{uploadBackend: be}
		chat := st.Threads[0]
		st.Backend = hub
		typeDraft(tt, sh, "Look")
		st.Connection = state.ConnReconnecting
		pickFrom(t, tt, "Files")
		tapByLabel(t, tt, "Send message")
		sh.startNewThread(st)
		tt.Frame()
		st.Threads = nil
		st.Connection, hub.err = state.ConnConnected, errors.New("connection lost")
		sh.uploadNext(st)
		tt.Frame()
		asked := hub.asks
		for range 3 { // As the end of a call does, too.
			st.Touch(state.DomainData)
			tt.Frame()
		}
		if asked != 1 || hub.asks != 1 {
			t.Errorf("%s: it asked %d times, and then %d", name, asked, hub.asks)
		}
		if len(be.uploads) != 1 || len(be.sent) != 0 || len(sh.sendWaits) != 1 {
			t.Fatalf("%s: once the connection was lost: uploaded %d, sent %+v, waits %v", name, len(be.uploads), be.sent, sh.sendWaits)
		}
		if hub.err = (&protocol.RPCError{Code: protocol.ErrCodeNotFound}); listed {
			hub.chat, hub.err = chat, nil
		}
		st.ShowThreads(nil) // The connection is back.
		st.Touch(state.DomainThreads)
		tt.Frame()
		if sent := len(be.sent) == 1 && len(be.sent[0].AttachmentIDs) == 1; sent != listed || len(sh.sendWaits) != 0 {
			t.Errorf("%s: sent %+v, waits %v", name, be.sent, sh.sendWaits)
		}
		if files := sh.files().Peek(); listed != (len(files) == 0) {
			t.Errorf("%s: %d files are left", name, len(files))
		}
	}
}

func TestPhoneMessageThatWaitsGoesWithItsChat(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
	typeDraft(tt, sh, "Look")
	st.Connection = state.ConnReconnecting
	pickFrom(t, tt, "Files")
	tapByLabel(t, tt, "Send message")
	sh.ShowTab(TabInbox)
	tt.Frame()
	st.ForgetThread("th-1")
	st.Connection = state.ConnConnected
	sh.uploadNext(st)
	tt.Frame()
	if len(be.sent) != 0 || len(sh.sendWaits) != 0 {
		t.Errorf("sent %+v, waits %v", be.sent, sh.sendWaits)
	}
}
