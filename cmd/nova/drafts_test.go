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
		return st, sh, keepPhoneDrafts(sh, dir)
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
	saver := keepPhoneDrafts(sh, dir)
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
	keepPhoneDrafts(sh, dir)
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
