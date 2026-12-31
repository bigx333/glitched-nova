package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

func TestDraftsAreKeptOnDisk(t *testing.T) {
	dir := t.TempDir()
	st := state.NewAppState(nil)
	saver := keepDrafts(st, dir)
	want := state.ComposerDraft{Text: "half written", Files: []protocol.Attachment{{ID: "att-1", Filename: "a.txt"}}}
	st.SetDraft("hub-1", "th-1", want)
	st.SetDraft("hub-2", "th-1", state.ComposerDraft{Text: "elsewhere"})
	path := filepath.Join(dir, clientDraftsFileName)
	for end := time.Now().Add(10 * draftSaveDelay); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("nothing is saved while the app runs")
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info.Mode(), err)
	}
	st.SetDraft("hub-1", "th-2", state.ComposerDraft{Text: "just before quitting"})
	saver.save()

	again := state.NewAppState(nil)
	keepDrafts(again, dir)
	again.ActiveHub.ID = "hub-1"
	if d := again.Draft("th-1"); d.Text != want.Text || len(d.Files) != 1 || d.Files[0].ID != "att-1" {
		t.Errorf("th-1 has %+v", d)
	}
	if d := again.Draft("th-2"); d.Text != "just before quitting" {
		t.Errorf("th-2 has %+v", d)
	}

	if err := removeDraftsForHub(path, "hub-1"); err != nil {
		t.Fatal(err)
	}
	if left, err := readDrafts(path); err != nil || len(left) != 1 || left["hub-2 th-1"].Text != "elsewhere" {
		t.Errorf("after hub-1 was removed: %+v, %v", left, err)
	}
}

// The phone keeps its drafts in the same way. Nothing tells the app that the user
// stops it by force, and it starts without what OnSaveState gives.
func TestPhoneDraftsAreKeptOnDisk(t *testing.T) {
	dir := t.TempDir()
	open := func() (*state.AppState, *mobile.Shell, *draftSaver) {
		st, sh := state.NewAppState(nil), mobile.NewShell()
		st.ActiveHub.ID = "hub-1"
		return st, sh, keepPhoneDrafts(st, sh, dir)
	}
	st, sh, _ := open()
	sh.DraftChat, sh.DraftText = "hub-1 th-1", "half written"
	sh.Drafts = map[string]string{"hub-1 ": "for a new thread", "hub-2 th-1": "elsewhere"}
	sh.NoteDrafts(st)
	path := filepath.Join(dir, clientDraftsFileName)
	for end := time.Now().Add(10 * draftSaveDelay); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("nothing is saved while the app runs")
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}

	st, sh, saver := open()
	if sh.Drafts["hub-1 th-1"] != "half written" || sh.Drafts["hub-1 "] != "for a new thread" || sh.Drafts["hub-2 th-1"] != "elsewhere" {
		t.Errorf("after a restart: %q", sh.Drafts)
	}
	// What was sent or cleared goes.
	delete(sh.Drafts, "hub-1 th-1")
	sh.NoteDrafts(st)
	saver.save()
	_, sh, _ = open()
	if len(sh.Drafts) != 2 || sh.Drafts["hub-1 th-1"] != "" {
		t.Errorf("after one was sent: %q", sh.Drafts)
	}
}

// An app from before the file saved the drafts as the system suspended it.
func TestDraftsOfAnOlderPhoneApp(t *testing.T) {
	dir := t.TempDir()
	st, sh := state.NewAppState(nil), mobile.NewShell()
	saver := keepPhoneDrafts(st, sh, dir)
	applyKeptMobileState(sh, st, decodeKeptMobileState([]byte(`{"DraftText": "on the screen", "DraftChat": "hub-1 th-1", "Drafts": {"hub-1 th-2": "another", "hub-1 ": "a new one"}, "DraftSettingsOf": "th-1", "LeftIn": {"HostID": "", "ProjectID": "proj-1"},
		"DraftFiles": [{"Attachment": {"id": "att-1", "filename": "a.txt"}, "HubID": "hub-1", "Chat": "hub-1 th-2"}]}`)))
	if sh.DraftText != "on the screen" || sh.Drafts["hub-1 th-2"] != "another" || len(sh.DraftFiles()) != 1 {
		t.Errorf("came back: %q, %q, %+v", sh.DraftText, sh.Drafts, sh.DraftFiles())
	}
	sh.NoteDrafts(st)
	saver.save()
	kept, err := readDrafts(filepath.Join(dir, clientDraftsFileName))
	if err != nil || len(kept) != 3 || kept["hub-1 "].Start == nil || kept["hub-1 "].Start.ProjectID != "proj-1" || kept["hub-1 th-1"].Text != "on the screen" || len(kept["hub-1 th-2"].Files) != 1 {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// The system can suspend the app while it edits a queued message that has only files.
func TestAnEmptyEditComesBackOnThePhone(t *testing.T) {
	dir := t.TempDir()
	const edit = "hub-1 th-1#q-1#e-1"
	if err := writeDrafts(filepath.Join(dir, clientDraftsFileName), map[string]state.ComposerDraft{edit: {}}); err != nil {
		t.Fatal(err)
	}
	st, sh := state.NewAppState(nil), mobile.NewShell()
	keepPhoneDrafts(st, sh, dir)
	applyKeptMobileState(sh, st, &mobileKeepState{ActiveThreadID: "th-1", DraftChat: edit})
	if _, ok := sh.Drafts[edit]; !ok {
		t.Errorf("drafts %q", sh.Drafts)
	}
}

// Drafts written before their time, as the system suspends the app, leave a timer
// behind that isn't for the next ones.
func TestDraftsWaitTheirWholeSecond(t *testing.T) {
	s, _ := openDrafts(t.TempDir())
	s.keep(map[string]state.ComposerDraft{"hub-1 th-1": {Text: "a"}})
	first := s.batch
	s.save()
	s.keep(map[string]state.ComposerDraft{"hub-1 th-1": {Text: "ab"}})
	s.saveBatch(first)
	if kept, err := readDrafts(s.path); err != nil || kept["hub-1 th-1"].Text != "a" {
		t.Errorf("the timer of the first wrote %+v, %v", kept, err)
	}
	s.saveBatch(s.batch)
	if kept, err := readDrafts(s.path); err != nil || kept["hub-1 th-1"].Text != "ab" {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// Copy only the two device files. No timer, shutdown hook or in-memory
// composer gets to run between the action and opening the next app.
func stoppedDevice(t *testing.T, dir string) string {
	t.Helper()
	next := t.TempDir()
	for _, name := range []string{clientDraftsFileName, clientUnsentFileName} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) && name == clientUnsentFileName {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(next, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return next
}

func TestLaunchDraftChangesHandsOnDisk(t *testing.T) {
	open := func(dir string) (*state.AppState, *draftSaver) {
		st := awayApp(dir, "h")
		saver := keepDrafts(st, dir)
		t.Cleanup(saver.save)
		return st, saver
	}
	dir := t.TempDir()
	st, saver := open(dir)
	chat := state.NewThreadChat("p")
	file := protocol.Attachment{ID: "a", Filename: "notes.txt"}
	d := state.ComposerDraft{Text: "hello", Files: []protocol.Attachment{file}}
	st.SetDraft("h", chat, d)
	st.SetDraft("other", chat, d)
	saver.save()
	p := protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{
		ProjectID: "p", InitialPrompt: d.Text, AttachmentIDs: []string{"a"}, WorktreeMode: "existing_worktree", WorktreePath: "/topic",
	}}
	id := st.StartLaunch(p, file)
	st.SetDraft("h", chat, state.ComposerDraft{})
	dir = stoppedDevice(t, dir)
	st, _ = open(dir)
	if pl := st.PendingLaunch(id); pl == nil || !pl.Waiting || len(pl.Attachments) != 1 || !st.Draft(chat).Empty() {
		t.Fatalf("after Send: launch %+v, draft %+v", pl, st.Draft(chat))
	}
	st.KeepUnsent(id, st.UnsentMessages[id][0], protocol.NewRPCError(protocol.ErrCodeNotFound, "refused", false))
	st.DismissLaunchToDraft(id)
	st, _ = open(stoppedDevice(t, dir))
	got := st.Draft(chat)
	if len(st.UnsentMessages) != 0 || got.Text != d.Text || len(got.Files) != 1 || got.Files[0].ID != "a" || got.Start == nil || got.Start.WorktreePath != "/topic" {
		t.Fatalf("after Edit: outbox %+v, draft %+v", st.UnsentMessages, got)
	}
	if got := st.Drafts()[state.DraftKey("other", chat)]; got.Text != d.Text || len(got.Files) != 1 {
		t.Fatal("another hub's identical draft was removed")
	}
}

// A stop in the middle of either transfer must leave exactly one copy.
// The phone can lose its process at any of these writes, including before
// the one-second draft timer has fired.
func TestPhoneLaunchBetweenDraftAndOutboxWrites(t *testing.T) {
	dir := t.TempDir()
	st, sh := awayApp(dir, "h"), mobile.NewShell()
	keepPhoneDrafts(st, sh, dir)
	file := protocol.Attachment{ID: "a", Filename: "a.txt"}
	sh.DraftChat, sh.DraftText = state.DraftKey("h", ""), "read this"
	sh.RestoreDraftFiles([]mobile.DraftFile{{Chat: sh.DraftChat, Attachment: file, HubID: "h"}})
	sh.NoteDrafts(st)
	check := func(id string, launched bool) {
		t.Helper()
		next := stoppedDevice(t, dir)
		again, phone := awayApp(next, "h"), mobile.NewShell()
		keepPhoneDrafts(again, phone, next)
		pl := again.PendingLaunch(id)
		if launched {
			if pl == nil || pl.InitialPrompt != "read this" || len(pl.Attachments) != 1 || pl.Attachments[0].ID != "a" || phone.Drafts["h "] != "" || len(phone.DraftFiles()) != 0 {
				t.Fatalf("wanted only launch %q, got %+v and %+v", id, pl, phone.Drafts)
			}
		} else if pl != nil || phone.Drafts["h "] != "read this" || len(phone.DraftFiles()) != 1 || phone.DraftFiles()[0].Attachment.ID != "a" {
			t.Fatalf("wanted only draft, got %+v and %+v", pl, phone.Drafts)
		}
	}
	transfer := st.TransferLaunch
	moves := 0
	st.TransferLaunch = func(id, project string, edit *state.ComposerDraft, commit func() error) error {
		moves++
		return transfer(id, project, edit, func() error {
			check(id, edit != nil)
			if err := commit(); err != nil {
				return err
			}
			check(id, edit == nil)
			return nil
		})
	}
	id := st.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{
		InitialPrompt: sh.DraftText, ProjectID: "p", AttachmentIDs: []string{"a"},
	}}, file)
	check(id, true)
	sh.DraftText = ""
	sh.RestoreDraftFiles(nil)
	sh.NoteDrafts(st)
	st.KeepUnsent(id, st.UnsentMessages[id][0], protocol.NewRPCError(protocol.ErrCodeConflict, "refused", false))
	st.EditPendingLaunch(id)
	check(id, false)
	if moves != 2 {
		t.Fatalf("got %d transfers", moves)
	}
}
