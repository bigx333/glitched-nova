package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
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
