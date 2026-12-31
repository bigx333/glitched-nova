package mobile

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

func TestPhoneOffersToContinueAfterARestart(t *testing.T) {
	st, _, tt := toolsChat(t, 320, 1, false)
	be := &mockMobileBackend{}
	st.Backend, st.Connection = be, state.ConnConnected
	const text = "Nova restarted on Prod VPS while the agent was working." // The thread is on that machine.
	wantNoTexts(t, tt, text)
	changeChat(st, tt, func() {
		st.UpdateThreadCopies(toolsThread, func(th *protocol.Thread) {
			th.Status, th.ActiveRunID, th.LastRunStatus, th.LastRunCutOff = protocol.ThreadStatusIdle, "", protocol.RunStatusAborted, "r1"
		})
	})
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, text)
	r, words := findRect(t, tt, chat.Continue), findRect(t, tt, text)
	if r.H < HitMin || r.X+r.W > 320 || words.X+words.W > r.X {
		t.Errorf("the button is at %+v, the text at %+v", r, words)
	}
	if dir := os.Getenv("NOVA_PROOF_DIR"); dir != "" {
		f, err := os.Create(filepath.Join(dir, "phone-restart.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	if len(be.sent) != 0 {
		t.Fatalf("it went on by itself: %+v", be.sent)
	}
	tapByLabel(t, tt, chat.Continue)
	advanceFrames(tt, 200*time.Millisecond)
	if len(be.sent) != 1 || be.sent[0].ThreadID != toolsThread {
		t.Errorf("sent %+v", be.sent)
	}
}

func TestPhoneSaysThatAChatContinuesAfterARestart(t *testing.T) {
	st, _, tt := toolsChat(t, 320, 1, false)
	th, _ := st.FindThread(toolsThread)
	hub := &archiveBackend{&mockMobileBackend{}, *th}
	st.Backend, st.Connection = hub, state.ConnConnected
	changeChat(st, tt, func() {
		st.UpdateThreadCopies(toolsThread, func(th *protocol.Thread) {
			th.Status, th.ActiveRunID, th.LastRunStatus, th.ContinuesSoon = protocol.ThreadStatusIdle, "", protocol.RunStatusAborted, true
		})
	})
	advanceFrames(tt, 200*time.Millisecond)
	const text = "Nova restarted on Prod VPS while the agent was working. This chat continues soon."
	wantTexts(t, tt, text)
	wantNoTexts(t, tt, chat.Continue)
	if r := findRect(t, tt, text); r.X < 0 || r.X+r.W > 320 {
		t.Errorf("the text is at %+v", r)
	}

	// The phone keeps the chat open without a desktop tab. Its roster
	// still has the old state when neither of the new lists includes it.
	changeChat(st, tt, func() {
		st.ApplyCaptainRosters([]protocol.Thread{{ID: "cap"}}, map[string][]protocol.Thread{"cap": {*th}}, st.NextRosterGen(), st.RequestsSeq())
		st.ShowThreads(nil)
		st.ShowSubagents(nil)
		st.RefreshOpenThreads()
	})
	advanceFrames(tt, 200*time.Millisecond)
	wantNoTexts(t, tt, text)
	if got, ok := st.KnownThread(toolsThread); !ok || got.ContinuesSoon {
		t.Fatalf("chat still waiting: %+v", got)
	}
}
