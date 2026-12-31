package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// A message for the new thread waits for the files of the launch that it was.
func TestUploadsGoAlongWithTheDraftOfADismissedLaunch(t *testing.T) {
	st := NewAppState(nil)
	st.ActiveHub = HubProfileView{ID: "hub-1"}
	id := st.StartLaunch(protocol.LaunchStartParams{Title: "Look", Thread: &protocol.ThreadCreateParams{ProjectID: "p", InitialPrompt: "Look"}})
	u := st.DraftUploads("hub-1", id)
	u.Pending.Set(1)
	st.DismissLaunchToDraft(id)

	now := st.DraftUploads("hub-1", NewThreadChat("p"))
	if now.Pending.Peek() != 1 || st.UploadsNow(u) != now {
		t.Fatalf("%d uploads are with the new thread, and they are at %q", now.Pending.Peek(), st.UploadsNow(u).Chat)
	}
	sent := 0
	now.SendBy(t, func() { sent++ })
	now.Wait("Look", "")
	st.UploadsNow(u).Done(true)
	st.UploadsNow(u).Done(true)
	if sent != 1 {
		t.Errorf("sent %d times", sent)
	}
}
