package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

func awayApp(dir, hub string) *state.AppState {
	st := state.NewAppState(nil)
	st.ActiveHub = state.HubProfileView{ID: hub}
	st.SetConnection(state.ConnReconnecting)
	keepUnsent(st, dir)
	return st
}

func TestUnsentMessagesAreKeptOnTheDevice(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, clientUnsentFileName)
	st := awayApp(dir, "h")
	defer runtime.KeepAlive(st) // The first app must still hold its lock when the second opens.
	if !st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "hello"}, nil, false, true) {
		t.Fatalf("not kept: %+v", st.Toasts)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", info, err)
	}

	// A second copy of the app neither shows nor changes the list.
	other := awayApp(dir, "h")
	if len(other.UnsentMessages) != 0 || other.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "mine"}, nil, false, true) {
		t.Errorf("a second copy has %+v", other.UnsentMessages)
	}
	if n := len(other.Toasts); n != 1 || !strings.Contains(other.Toasts[0].Body, "another copy") {
		t.Errorf("toasts %+v", other.Toasts)
	}
	other.SaveUnsentMessage("th", state.UnsentMessage{CommandID: "x", Text: "refused"})
	kept, err := readUnsent(path)
	if err != nil || len(kept["th"]) != 1 || kept["th"][0].Text != "hello" || !kept["th"][0].Waiting || kept["th"][0].HubID != "h" {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// A folder that can't be opened can't be synced, after the list is in place.
func TestAListInPlaceCountsAsKept(t *testing.T) {
	dir := t.TempDir()
	st := awayApp(dir, "h")
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	sent := st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "hello"}, nil, false, true)
	kept, err := readUnsent(filepath.Join(dir, clientUnsentFileName))
	if err != nil || sent != (len(kept["th"]) == 1) {
		t.Errorf("taken: %v, but the list has %+v, %v", sent, kept, err)
	}
}

func TestUnreadableUnsentMessagesAreSetAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, clientUnsentFileName)
	if err := os.WriteFile(path, []byte(`{"th": [{"Text": "cut o`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := awayApp(dir, "h")
	if len(st.Toasts) != 1 {
		t.Errorf("toasts %+v", st.Toasts)
	}
	if !st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "new"}, nil, false, true) {
		t.Error("nothing can wait after it")
	}
	aside, _ := filepath.Glob(path + ".unreadable-*")
	if len(aside) != 1 {
		t.Fatalf("set aside: %v", aside)
	}
	if data, _ := os.ReadFile(aside[0]); !strings.Contains(string(data), "cut o") {
		t.Errorf("it has %q", data)
	}
}

func TestRemovedHubTakesItsUnsentMessages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, clientUnsentFileName)
	if err := removeUnsentForHub(dir, "a"); err != nil {
		t.Fatal(err)
	}
	if err := writeUnsent(path, map[string][]state.UnsentMessage{
		"th": {{CommandID: "1", HubID: "a"}, {CommandID: "2", HubID: "b"}}, "only": {{CommandID: "3", HubID: "a"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := removeUnsentForHub(dir, "a"); err != nil {
		t.Fatal(err)
	}
	if kept, err := readUnsent(path); err != nil || len(kept) != 1 || len(kept["th"]) != 1 || kept["th"][0].HubID != "b" {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// An older phone app saved them with what it had on the screen.
func TestUnsentMessagesOfAnOlderPhoneApp(t *testing.T) {
	dir := t.TempDir()
	st := awayApp(dir, "h")
	st.SaveUnsentMessage("th", state.UnsentMessage{CommandID: "1", Text: "known"})
	applyKeptMobileState(mobile.NewShell(), st, decodeKeptMobileState([]byte(`{"Unsent": {"th": [{"CommandID": "1", "Text": "known"}, {"CommandID": "2", "Text": "old", "MayHaveArrived": true}]}}`)))
	kept, err := readUnsent(filepath.Join(dir, clientUnsentFileName))
	if err != nil || len(kept["th"]) != 2 || kept["th"][1].Text != "old" || !kept["th"][1].MayHaveArrived || kept["th"][1].Waiting {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// The app looks for a hub that it didn't reach, as long as a message waits for it.
func TestHubIsTriedAgainForWaitingMessages(t *testing.T) {
	st := awayApp(t.TempDir(), "h")
	tries := make(chan struct{}, 10)
	retryForUnsent(t.Context(), st, func(context.Context) error { tries <- struct{}{}; return nil }, time.Millisecond)
	st.SetConnection(state.ConnDisconnected)
	time.Sleep(20 * time.Millisecond)
	if len(tries) != 0 {
		t.Fatal("tried without need")
	}
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "hello"}, nil, false, true)
	for range 3 {
		select {
		case <-tries:
		case <-time.After(5 * time.Second):
			t.Fatal("not tried")
		}
		st.SetConnection(state.ConnReconnecting)
		st.SetConnection(state.ConnDisconnected) // It failed.
	}
}

func TestUnreadableEntryLeavesOtherMessagesAndLaunches(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, clientUnsentFileName)
	data := []byte(`{
		"th":[{"CommandID":"first","Text":"old message"},{"Text":"recover me","At":"bad"},{"CommandID":"last","Text":"also old"}],
		"pending-1":[{"CommandID":"pending-1","HubID":"h","Waiting":true,"Launch":{"id":"pending-1","thread":{"initialPrompt":"start here"}}}],
		"pending-2":[{"CommandID":"pending-2","HubID":"h","Waiting":true,"Launch":{"id":"wrong","thread":{"initialPrompt":"wrong ID"}}}]
	}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	st := awayApp(dir, "h")
	msgs := st.Unsent("th")
	if len(msgs) != 2 || msgs[0].Text != "old message" || msgs[1].Text != "also old" || st.PendingLaunch("pending-1") == nil || st.PendingLaunch("pending-2") != nil {
		t.Fatalf("restored %+v", st.UnsentMessages)
	}
	st.ForgetHubUnsent("h")
	if kept, err := readUnsent(path); err != nil || len(kept) != 1 || len(kept["th"]) != 2 || st.PendingLaunch("pending-1") != nil {
		t.Fatalf("kept %+v, %v", kept, err)
	}
	aside, _ := filepath.Glob(path + ".unreadable-*")
	if len(aside) != 1 {
		t.Fatalf("set aside %v", aside)
	}
	if original, err := os.ReadFile(aside[0]); err != nil || string(original) != string(data) {
		t.Fatalf("original %q, %v", original, err)
	}
}

// The app reads the outbox before loading the saved hub profiles. Two hubs
// opened directly can have the same profile ID but different addresses.
func TestLaunchOnDiskBelongsToItsHub(t *testing.T) {
	dir := t.TempDir()
	a := state.HubProfileView{ID: "adhoc-remote", Address: "https://a.example"}
	b := state.HubProfileView{ID: "adhoc-remote", Address: "https://b.example"}
	st := awayApp(dir, "")
	st.SetActiveHub(a)
	id := st.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{InitialPrompt: "only for A", AttachmentIDs: []string{"f"}}}, protocol.Attachment{ID: "f", Filename: "here.txt"})
	data, err := os.ReadFile(filepath.Join(dir, clientUnsentFileName))
	if err != nil {
		t.Fatal(err)
	}
	// A new process has only the file, without the old process's lock.
	restart := t.TempDir()
	path := filepath.Join(restart, clientUnsentFileName)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	st = awayApp(restart, "")
	st.SetActiveHub(b)
	if st.PendingLaunch(id) != nil {
		t.Fatal("shown on B")
	}
	st.SetActiveHub(a)
	if pl := st.PendingLaunch(id); pl == nil || !pl.Waiting || pl.InitialPrompt != "only for A" || len(pl.Attachments) != 1 {
		t.Fatalf("on A: %+v", pl)
	}
	st.SetActiveHub(b)
	if _, ok := st.FindThread(id); ok || st.PendingLaunch(id) != nil {
		t.Fatal("left on B")
	}
	st.SetActiveHub(a)
	st.DismissPendingLaunch(id)
	if kept, err := readUnsent(path); err != nil || len(kept) != 0 {
		t.Fatalf("after discard: %+v, %v", kept, err)
	}
}
