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
