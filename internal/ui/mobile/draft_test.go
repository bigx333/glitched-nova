package mobile

import (
	"context"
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
	messagesLoaded(st, sh, "th-other")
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

// Two hubs can have a chat with the same ID. A file that waits for its upload
// as the user leaves the hub goes there once it is back.
func TestPhoneKeepsDraftsPerHub(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png", "notes.txt")
	threads, vps := st.Threads, st.ActiveHub
	other := vps
	other.ID, other.Name = "hub-2", "Laptop"
	visit := func(hub state.HubProfileView) {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Threads = hub, threads
		sh.ActiveThreadID, sh.LastThreadID, sh.ComposingNew, sh.ActiveTab = "", "", false, TabMore
		st.Touch(state.DomainThreads, state.DomainData, state.DomainConnection)
	}
	typeDraft(tt, sh, "For the VPS")
	be.during = func(context.Context) {
		be.during = nil
		visit(other)
	}
	pickFrom(t, tt, "Photos")
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "the same chat on another hub", "")
	if len(be.uploads) != 1 {
		t.Errorf("on the other hub: uploaded %+v", be.uploads)
	}
	typeDraft(tt, sh, "For the laptop")

	st.HubSwitching = true
	visit(vps)
	tt.Frame()
	if len(be.uploads) != 1 {
		t.Errorf("before the switch is done: uploaded %+v", be.uploads)
	}
	st.HubSwitching, st.Connection = false, state.ConnReconnecting
	sh.uploadNext(st) // As at the end of an earlier upload.
	if len(be.uploads) != 1 {
		t.Errorf("before the hub can be reached: uploaded %+v", be.uploads)
	}
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	tt.Frame()
	if len(be.uploads) != 2 {
		t.Errorf("back on the first hub: uploaded %+v", be.uploads)
	}
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back on the first hub", "For the VPS", "beach.png", "notes.txt")
	visit(other)
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back on the other hub", "For the laptop")
}

// The hub's name can come after the user has begun to write, and a chat gets
// its thread's ID once that has started.
func TestPhoneDraftFollowsItsChat(t *testing.T) {
	_, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	hub := st.ActiveHub
	st.ActiveHub, sh.DraftChat = state.HubProfileView{}, ""
	pending := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{ID: pending, Title: "Paint"})
	sh.openThread(st, pending)
	tt.Frame()
	typeDraft(tt, sh, "Then paint it")
	pickFrom(t, tt, "Photos")
	st.ActiveHub = hub
	st.Touch(state.DomainConnection)
	wantDraft(t, tt, sh, "once the hub is known", "Then paint it", "beach.png")

	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "another chat meanwhile", "")
	launched := protocol.Thread{ID: "th-paint", Title: "Paint", Status: protocol.ThreadStatusIdle}
	messagesLoaded(st, sh, launched.ID)
	st.ApplyLaunch(protocol.Launch{ID: pending, Rev: 1, Status: protocol.LaunchDone, Thread: &launched})
	tt.Frame()
	sh.openThread(st, launched.ID)
	wantDraft(t, tt, sh, "the thread that it became", "Then paint it", "beach.png")

	// The thread can be there, with a draft, before the launch says it is its.
	late := st.NextPendingLaunchID()
	sh.Drafts[hub.ID+" "+late] = "And the door"
	launched.ID = "th-1"
	sh.openThread(st, "th-1")
	typeDraft(tt, sh, "Also the roof")
	st.ApplyLaunch(protocol.Launch{ID: late, Rev: 1, Status: protocol.LaunchDone, Thread: &launched})
	wantDraft(t, tt, sh, "a thread with two drafts", "Also the roof\n\nAnd the door")
}

// A file goes on uploading for its own chat after the user has opened another.
func TestPhoneUploadStaysWithItsChat(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
	be.during = func(context.Context) {
		be.during = nil
		sh.startNewThread(st)
	}
	pickFrom(t, tt, "Files")
	wantDraft(t, tt, sh, "the new chat", "")
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "the chat of the file", "", "notes.txt")
	if f := sh.DraftFiles(); len(f) != 1 || !f[0].uploaded() {
		t.Errorf("the file is %+v", f)
	}
}

func TestPhoneChatShowsThatItLoads(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	tt := newPhoneTester(t, st, sh)
	loads := false
	st.Backend = &slowLoadBackend{mockMobileBackend: &mockMobileBackend{}, meanwhile: func() {
		loads = true
		st.Touch(state.DomainMessages, state.DomainData)
		tt.Frame()
		if !tt.HasText("Loading messages…") || tt.HasText("What should we build?") {
			t.Errorf("while it loads: %q", tt.Texts())
		}
	}}
	sh.history(st, "th-1").Reload()
	tt.Frame()
	tt.Frame()
	if !loads || tt.HasText("Loading messages…") || !tt.HasText("What should we build?") {
		t.Errorf("an empty chat: %q", tt.Texts())
	}
}
