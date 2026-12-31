package mobile

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

type archiveBackend struct {
	*mockMobileBackend
	th protocol.Thread
}

func (b *archiveBackend) GetThread(context.Context, string) (protocol.Thread, error) {
	return b.th, nil
}

func (b *archiveBackend) ArchiveThread(_ context.Context, _ string, archived bool) error {
	b.th.Archived = archived
	return nil
}

// An open chat says that its thread is archived, and brings it back.
func TestPhoneSaysThatAThreadIsArchived(t *testing.T) {
	st, sh, tt := toolsChat(t, 320, 1, false)
	th, _ := st.FindThread(toolsThread)
	be := &archiveBackend{&mockMobileBackend{}, *th}
	be.th.Archived = true
	st.Backend, st.Connection = be, state.ConnConnected
	wantNoTexts(t, tt, chat.ArchivedTitle)
	drop := func(id string) { // as the hub's lists do
		changeChat(st, tt, func() {
			st.Threads = slices.DeleteFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == id })
			st.ThreadsSeq++
		})
	}
	drop(toolsThread)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, chat.ArchivedTitle, "Tools")
	r, text := findRect(t, tt, chat.Unarchive), findRect(t, tt, chat.ArchivedTitle)
	if r.H < HitMin || r.X+r.W > 320 || text.X+text.W > r.X {
		t.Errorf("the button is at %+v, the text at %+v", r, text)
	}

	if d := findRect(t, tt, chat.Delete); d.H < HitMin || d.W < HitMin || d.X < r.X+r.W || d.X+d.W > 320 {
		t.Errorf("Delete is at %+v, Unarchive at %+v", d, r)
	}

	// Back leads here again from what is opened from it.
	sh.openPage(artifactsPage, toolsThread)
	advanceFrames(tt, 200*time.Millisecond)
	back(tt)
	advanceFrames(tt, 200*time.Millisecond)
	if sh.ActiveThreadID != toolsThread {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
	wantTexts(t, tt, chat.ArchivedTitle)

	// A message goes to it as before, and leaves it archived.
	sh.DraftText = "one more thing"
	sh.draftTextSig.Set(sh.DraftText)
	advanceFrames(tt, 100*time.Millisecond)
	tapByLabel(t, tt, "Send message")
	advanceFrames(tt, 200*time.Millisecond)
	if len(be.sent) != 1 || !be.th.Archived {
		t.Errorf("sent %+v, archived %v", be.sent, be.th.Archived)
	}
	wantTexts(t, tt, chat.ArchivedTitle)

	tapByLabel(t, tt, chat.Unarchive)
	advanceFrames(tt, 200*time.Millisecond)
	wantNoTexts(t, tt, chat.ArchivedTitle)
	if be.th.Archived || !st.ThreadListed(toolsThread) || sh.ActiveThreadID != toolsThread {
		t.Errorf("archived %v, listed %v, on %q", be.th.Archived, st.ThreadListed(toolsThread), sh.ActiveThreadID)
	}
}

// The Chat tab keeps its chat as another app archives the thread, but not as it
// deletes it.
func TestPhoneChatTabOfAnArchivedThread(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 1, false)
	th, _ := st.FindThread(toolsThread)
	be := &archiveBackend{&mockMobileBackend{}, *th}
	st.Backend, st.Connection = be, state.ConnConnected
	sh.ActiveThreadID = ""
	sh.openTab(TabChat)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Answer 0")

	st.Connection = state.ConnReconnecting // so that the answer takes a while
	be.th.Archived = true
	changeChat(st, tt, func() {
		st.Threads = slices.DeleteFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == toolsThread })
		st.ThreadsSeq++
	})
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Answer 0")
	changeChat(st, tt, func() {
		st.Connection = state.ConnConnected
		st.Touch(state.DomainConnection)
	})
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Tools", chat.ArchivedTitle)

	changeChat(st, tt, func() { st.RemoveThread(toolsThread) })
	advanceFrames(tt, 200*time.Millisecond)
	if id := sh.currentChatThreadID(st); id != "" {
		t.Errorf("the Chat tab still shows %q", id)
	}
	wantNoTexts(t, tt, chat.ArchivedTitle)
}

// Nor does back lead to it there, from a page of the deleted thread.
func TestPhoneChatTabForgetsADeletedThread(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 1, false)
	sh.ActiveThreadID = ""
	sh.openTab(TabChat)
	advanceFrames(tt, 200*time.Millisecond)
	sh.openPage(artifactsPage, toolsThread)
	advanceFrames(tt, 200*time.Millisecond)
	changeChat(st, tt, func() { st.RemoveThread(toolsThread) })
	advanceFrames(tt, 200*time.Millisecond)
	if id := sh.currentChatThreadID(st); id != "" || sh.LastThreadID != "" || sh.Page.Key == artifactsPage {
		t.Errorf("on chat %q, page %+v", id, sh.Page)
	}
}

// Deleting it asks, also about the VM that would go, and then leaves the chat.
func TestPhoneDeletesAnArchivedThread(t *testing.T) {
	tt, st, sh, be := deletingPhone(t, 390, 844, askCurrent)
	changeChat(st, tt, func() {
		st.NoteArchived(protocol.Thread{ID: "thr-last", Title: "Last one", Archived: true})
		st.ShowThreads(nil)
	})
	advanceFrames(tt, 200*time.Millisecond)
	tapByLabel(t, tt, chat.Delete)
	advanceFrames(tt, time.Second)
	if len(be.deletes) != 0 || !tt.HasText(`Delete "Last one"?`) {
		t.Fatalf("deletes = %+v; %q", be.deletes, tt.Texts())
	}
	st.Modal.OnConfirm()
	advanceFrames(tt, time.Second)
	if len(be.deletes) != 1 || be.deletes[0].DeleteSandbox || !tt.HasText(deleteQuestion) {
		t.Fatalf("deletes = %+v; %q", be.deletes, tt.Texts())
	}
	st.Modal.OnConfirm()
	advanceFrames(tt, time.Second)
	if len(be.deletes) != 2 || !slices.Equal(be.deletes[1].Agreed, []string{askCurrent.AgreeID()}) || sh.ActiveThreadID != "" {
		t.Errorf("deletes = %+v; on chat %q", be.deletes, sh.ActiveThreadID)
	}
}
