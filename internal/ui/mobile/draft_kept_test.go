package mobile

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// keptDrafts stands for the file of an app that the user stops by force: open
// starts the app anew, with what sh had kept by then and nothing else.
type keptDrafts struct {
	t    *testing.T
	last map[string]state.ComposerDraft
	n    int // times that they were kept
}

func (k *keptDrafts) keep(d map[string]state.ComposerDraft) { k.last, k.n = d, k.n+1 }

func (k *keptDrafts) open(st *state.AppState) (*Shell, *ui.Tester) {
	k.t.Helper()
	sh := NewShell()
	sh.LoadDrafts(maps.Clone(k.last), k.keep)
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(k.t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	return sh, tt
}

func TestPhoneDraftsSurviveAForceStop(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	k := &keptDrafts{t: t}
	sh.LoadDrafts(nil, k.keep)
	tt.Frame()
	typeDraft(tt, sh, "For the first")
	pickFrom(t, tt, "Photos")
	sh.startNewThread(st)
	tt.Frame()
	sh.DraftHostID, sh.DraftProjectID = st.Projects[0].HostID, st.Projects[0].ID
	sh.pickWork(st, func(w *WorkPick) { w.Mode = "worktree"; w.Branch = "dev" })
	typeDraft(tt, sh, "For a new one")
	host, project, work := sh.DraftHostID, sh.DraftProjectID, sh.DraftWork
	n := k.n
	for range 5 {
		st.Touch(state.DomainThreads, state.DomainData)
		tt.Frame()
	}
	if k.n != n {
		t.Errorf("kept %d times without a change", k.n-n)
	}

	sh, tt = k.open(st)
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "the thread", "For the first", "beach.png")
	sh.chooseNewThread(st)
	wantDraft(t, tt, sh, "the new thread", "For a new one")
	sh, tt = k.open(st) // It opened without a change, and the new thread's place is still known.
	sh.chooseNewThread(st)
	wantDraft(t, tt, sh, "the new thread at once", "For a new one")
	if sh.DraftHostID != host || sh.DraftProjectID != project || sh.DraftWork != work {
		t.Errorf("it is to run on %q in %q as %+v, want %q, %q, %+v", sh.DraftHostID, sh.DraftProjectID, sh.DraftWork, host, project, work)
	}

	sh.openThread(st, "th-1")
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	if len(be.sent) != 1 || len(be.sent[0].AttachmentIDs) != 1 {
		t.Fatalf("sent %+v", be.sent)
	}
	sh, tt = k.open(st)
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "after sending", "")
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "the new thread after that", "For a new one")
	sh.setDraftText("")
	tt.Frame()
	if len(k.last) != 0 {
		t.Errorf("once cleared, %+v is kept", k.last)
	}
}

// A file that the hub doesn't have yet comes back while its copy is there. After
// that the message box says so.
func TestPhoneSaysWhichFileItLost(t *testing.T) {
	be, st, sh, tt, paths := pickPhone(t, "th-1", "beach.png", "notes.txt")
	k := &keptDrafts{t: t}
	sh.LoadDrafts(nil, k.keep)
	st.Connection = state.ConnReconnecting // so that they wait
	pickFrom(t, tt, "Photos")
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}

	sh, tt = k.open(st)
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "after a restart", "", "beach.png", "notes.txt")
	wantTexts(t, tt, "2 files aren't uploaded. beach.png: The upload was interrupted.")
	st.Connection = state.ConnConnected
	tapByLabel(t, tt, "Try the upload again")
	tt.Frame()
	tt.Frame()
	if len(be.uploads) != 1 {
		t.Errorf("uploaded %+v", be.uploads)
	}
	wantTexts(t, tt, "notes.txt isn't uploaded: "+fileGone)
	sh, tt = k.open(st)
	sh.openThread(st, "th-1")
	tt.Frame()
	wantTexts(t, tt, "notes.txt isn't uploaded: "+fileGone)
	tapByLabel(t, tt, "Remove notes.txt")
	wantDraft(t, tt, sh, "without it", "", "beach.png")
}

func TestPhoneForgetsTheDraftsOfARemovedHub(t *testing.T) {
	_, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	k := &keptDrafts{t: t}
	hub := st.ActiveHub.ID
	sh.LoadDrafts(map[string]state.ComposerDraft{
		hub + " th-1": {Text: "For the VPS"}, hub + " ": {Text: "A new one"}, "hub-2 th-1": {Text: "For the laptop"},
	}, k.keep)
	sh.touch()
	pickFrom(t, tt, "Photos")
	wantDraft(t, tt, sh, "the first hub", "For the VPS", "beach.png")
	st.ForgetHubDrafts(hub)
	wantDraft(t, tt, sh, "after the hub was removed", "")
	if len(k.last) != 1 || k.last["hub-2 th-1"].Text != "For the laptop" {
		t.Errorf("kept %+v", k.last)
	}
}

// The app was closed while a thread was starting, and the hub has forgotten that
// start since: what was typed for it is in the new thread, as on the desktop.
func TestPhoneKeepsTheDraftOfAForgottenLaunch(t *testing.T) {
	_, st, sh, tt, _ := pickPhone(t, "")
	hub := st.ActiveHub.ID
	st.ApplyLaunches(nil, time.Now())
	sh.LoadDrafts(map[string]state.ComposerDraft{hub + " " + st.NextPendingLaunchID(): {Text: "And the door"}}, func(map[string]state.ComposerDraft) {})
	sh.touch()
	wantDraft(t, tt, sh, "the new thread", "And the door")
}

func TestPhoneDropsTheDraftOfADeletedThread(t *testing.T) {
	_, st, sh, tt, _ := pickPhone(t, "th-1")
	k := &keptDrafts{t: t}
	sh.LoadDrafts(nil, k.keep)
	typeDraft(tt, sh, "Too late")
	if len(k.last) != 1 {
		t.Fatalf("kept %+v", k.last)
	}
	st.RemoveThread("th-1")
	tt.Frame()
	tt.Frame()
	if len(k.last) != 0 {
		t.Errorf("kept %+v", k.last)
	}
}

// What waits in the new thread is to run where it was picked to, whatever chats
// and hubs the user looks at meanwhile, and also after a restart.
func TestPhoneNewThreadStaysInItsProject(t *testing.T) {
	_, st, sh, tt, _ := pickPhone(t, "")
	st.Threads[0].ProjectID, st.Threads[0].HostID = "of-the-chat", "host-2"
	k := &keptDrafts{t: t}
	sh.LoadDrafts(nil, k.keep)
	sh.DraftHostID, sh.DraftProjectID = "", "proj-1"
	typeDraft(tt, sh, "For a new one")
	in := func(where string) {
		t.Helper()
		wantDraft(t, tt, sh, where, "For a new one")
		if sh.DraftProjectID != "proj-1" || sh.DraftHostID != "" {
			t.Errorf("%s: it is in %q on %q", where, sh.DraftProjectID, sh.DraftHostID)
		}
	}
	look := func() { // from a list, at two chats
		for range 2 {
			sh.openThread(st, "th-1")
			tt.Frame()
			sh.ActiveThreadID, sh.ActiveTab = "", TabInbox
			sh.touch()
			tt.Frame()
		}
	}
	look()
	sh.startNewThread(st)
	in("after other chats")

	vps, threads := st.ActiveHub, st.Threads
	visit := func(hub state.HubProfileView) {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Threads = hub, threads
		st.Touch(state.DomainThreads, state.DomainData, state.DomainConnection)
		tt.Frame()
		tt.Frame()
	}
	visit(state.HubProfileView{ID: "hub-2", Name: "Laptop"})
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "another hub", "")
	visit(vps)
	sh.startNewThread(st)
	in("after another hub")

	look()
	sh, tt = k.open(st)
	look()
	sh.startNewThread(st)
	in("after a restart and other chats")
}

// An edit of a queued message goes on after a restart, also without text.
func TestPhoneKeepsAnEmptyEdit(t *testing.T) {
	_, st, _, _, _ := pickPhone(t, "th-1")
	key := st.ActiveHub.ID + " th-1#q-1#e-1"
	k := &keptDrafts{t: t, last: map[string]state.ComposerDraft{key: {}}}
	sh, tt := k.open(st)
	sh.openThread(st, "th-1")
	tt.Frame()
	if st.EditedMessage("th-1") != "q-1" {
		t.Error("the message box doesn't edit it")
	}
	if _, ok := k.last[key]; !ok {
		t.Errorf("kept %+v", k.last)
	}
}

// The edit of a message, sent or queued, is kept beside the draft of its thread, never
// as that draft. It goes on after a force stop, and nothing of it is left at its end.
func TestPhoneKeepsAnEditApartFromTheDraft(t *testing.T) {
	const own = "My own"
	for _, tc := range []struct {
		name, was, end string
		queued         bool
	}{
		{"sent, then sent again", "Second try", "Send edited message", false},
		{"sent, then cancelled", "Second try", "Cancel edit", false},
		{"queued, then saved", "one", "Save to queue", true},
		{"queued, then cancelled", "one", "Cancel edit", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &keptDrafts{t: t}
			hub := &queueHub{queue: []protocol.QueuedMessage{{ID: "q1", ThreadID: "th-1", Text: "one", Mode: "queue"}}}
			start := func() *state.AppState { // the app anew, with what the hub has
				be, st, _, _ := messagePhone(t)
				if hub.mockMobileBackend = be; tc.queued {
					st.Backend, st.QueuedMessages["th-1"] = hub, slices.Clone(hub.queue)
				}
				return st
			}
			kept := func(when, edit string) {
				t.Helper()
				want := map[string]bool{own: true}
				if edit != "" {
					want[edit] = true
				}
				for key, d := range k.last {
					if isEdit := strings.Contains(key, "#"); !want[d.Text] || isEdit != (d.Text == edit) {
						t.Errorf("%s: %q is kept under %q", when, d.Text, key)
					}
				}
				if len(k.last) != len(want) {
					t.Errorf("%s: kept %+v", when, k.last)
				}
			}
			st := start()
			sh, tt := k.open(st)
			sh.openThread(st, "th-1")
			tt.Frame()
			typeDraft(tt, sh, own)
			if kept("before", ""); tc.queued {
				st.EditQueued("th-1", "q1")
			} else {
				st.EditSent("th-1", st.ActiveMessages["th-1"][0])
			}
			wantDraft(t, tt, sh, "editing", tc.was)
			kept("editing", tc.was)
			sh.setDraftText("Better")
			tt.Frame()
			kept("changed", "Better")

			st = start()
			sh, tt = k.open(st)
			sh.openThread(st, "th-1")
			wantDraft(t, tt, sh, "after a force stop", "Better")
			kept("after a force stop", "Better")
			if st.EditsSent("th-1") == tc.queued || len(hub.sent) != 0 {
				t.Errorf("edits a sent one: %v; sent %+v", st.EditsSent("th-1"), hub.sent)
			}
			tapByLabel(t, tt, tc.end)
			tt.Frame()
			wantDraft(t, tt, sh, "at its end", own)
			kept("at its end", "")
			if edits := len(hub.asked(protocol.MethodMessageEdit)); edits != 0 != (tc.end == "Send edited message") || len(hub.sent) != 0 {
				t.Errorf("%d edits, sent %+v", edits, hub.sent)
			}

			sh, _ = k.open(start())
			if len(sh.Drafts) != 1 {
				t.Errorf("after another force stop: %q", sh.Drafts)
			}
		})
	}
}
