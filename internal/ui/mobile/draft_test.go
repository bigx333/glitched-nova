package mobile

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// wantDraft checks what the composer that shows has in it.
func wantDraft(t *testing.T, tt *ui.Tester, sh *Shell, where, text string, files ...string) {
	t.Helper()
	tt.Frame()
	tt.Frame()
	if sh.DraftText != text || sh.draftTextSig.Peek() != text {
		t.Errorf("%s: the box has %q", where, sh.draftTextSig.Peek())
	}
	for _, name := range []string{"beach.png", "notes.txt"} {
		_, shown := tt.Find("Remove " + name)
		want := false
		for _, f := range files {
			want = want || f == name
		}
		if shown != want {
			t.Errorf("%s: %s shows: %v", where, name, shown)
		}
	}
}

func typeDraft(tt *ui.Tester, sh *Shell, text string) {
	sh.ComposerEl.Focus()
	tt.Frame()
	tt.Type(text)
	tt.Frame()
}

func TestPhoneKeepsADraftPerChat(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	st.Threads = append(st.Threads, protocol.Thread{ID: "th-other", Title: "Other", Status: protocol.ThreadStatusIdle, ProviderID: st.Threads[0].ProviderID, ModelID: st.Threads[0].ModelID})
	sh.MessagesLoaded["th-other"] = true
	st.Touch(state.DomainThreads, state.DomainData)
	typeDraft(tt, sh, "For the first")
	pickFrom(t, tt, "Photos")
	wantDraft(t, tt, sh, "the first chat", "For the first", "beach.png")

	sh.openThread(st, "th-other")
	wantDraft(t, tt, sh, "the other chat", "")
	typeDraft(tt, sh, "For the other")
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "a new chat", "")
	typeDraft(tt, sh, "For a new one")

	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back in the first chat", "For the first", "beach.png")
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || be.sent[0].ThreadID != "th-1" || be.sent[0].Text != "For the first" || len(be.sent[0].AttachmentIDs) != 1 {
		t.Fatalf("sent %+v", be.sent)
	}
	wantDraft(t, tt, sh, "after sending", "")
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "back in the new chat", "For a new one")
	sh.openThread(st, "th-other")
	wantDraft(t, tt, sh, "back in the other chat", "For the other")
}
