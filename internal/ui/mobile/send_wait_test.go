package mobile

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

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
	be, st, sh, tt, _ := pickPhone(t, "", "notes.txt")
	typeDraft(tt, sh, "Start here")
	st.Connection = state.ConnReconnecting
	pickFrom(t, tt, "Files")
	sendMobileMessage(st, sh, "", "claude", "", "", "", "", "", "", "")
	if !sh.waits() {
		t.Fatal("it doesn't wait")
	}
	sh.openThread(st, "th-1")
	tt.Frame()
	st.Connection = state.ConnConnected
	sh.uploadNext(st)
	tt.Frame()
	if len(be.uploads) != 1 {
		t.Errorf("uploaded %+v", be.uploads)
	}
	if len(st.PendingLaunches) != 0 || sh.ActiveThreadID != "th-1" {
		t.Errorf("%d launches, thread %q shows", len(st.PendingLaunches), sh.ActiveThreadID)
	}
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "the new chat", "Start here", "notes.txt")
}
