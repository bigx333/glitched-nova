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

	// Back leads here again from what is opened from it.
	sh.openPage(artifactsPage, toolsThread)
	advanceFrames(tt, 200*time.Millisecond)
	back(tt)
	advanceFrames(tt, 200*time.Millisecond)
	if sh.ActiveThreadID != toolsThread {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
	wantTexts(t, tt, chat.ArchivedTitle)

	tapByLabel(t, tt, chat.Unarchive)
	advanceFrames(tt, 200*time.Millisecond)
	wantNoTexts(t, tt, chat.ArchivedTitle)
	if !slices.Equal(be.archived, []string{toolsThread}) || !st.ThreadListed(toolsThread) || sh.ActiveThreadID != toolsThread {
		t.Errorf("asked for %q, listed %v, on %q", be.archived, st.ThreadListed(toolsThread), sh.ActiveThreadID)
	}
}
