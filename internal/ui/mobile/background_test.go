package mobile

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// seedBackground has the gallery's working thread wait for its own work.
func seedBackground(g *mobileGallery) {
	th, ok := g.st.FindThread(galWorking)
	if !ok {
		g.t.Fatal("the fixture has no working thread")
	}
	th.Status, th.ActiveRunID = protocol.ThreadStatusBackground, ""
	msgs := g.st.ActiveMessages[galWorking]
	last := &msgs[len(msgs)-1]
	last.Status, last.Text = "complete", "The queue is in place. The full test suite runs in the background; I'll go on when it's done."
	for i := range g.st.ActiveTurnItems[galWorking] {
		g.st.ActiveTurnItems[galWorking][i].Phase = protocol.TurnPhaseDone
	}
}

// A chat whose agent waits for its background work says so, stops on demand
// and takes a new message as an idle one does.
func TestBackgroundOnPhone(t *testing.T) {
	g := newMobileGallery(t, galFull, true, nil)
	seedBackground(g)
	inboxBucket(bucketWorking)(g)
	g.settle()
	if !g.tt.HasText("Build PR review queue") || !g.tt.HasText("In background") {
		t.Errorf("Working doesn't list the thread as in background; texts=%q", g.tt.Texts())
	}
	th, _ := g.st.FindThread(galWorking)
	if s, label := agentStatus(g.st, *th); s != StatusBackground || label != "In background" {
		t.Errorf("agent status = %v %q", s, label)
	}
	openChat(galWorking)(g)
	g.settle()
	if !g.tt.HasText("Waiting for background work") || g.tt.HasText("Thinking…") {
		t.Errorf("the chat doesn't say what it waits for; texts=%q", g.tt.Texts())
	}
	g.tap("Stop")
	g.settle()
	if g.tt.HasText("Waiting for background work") {
		t.Error("the chat still waits after Stop")
	}
}
