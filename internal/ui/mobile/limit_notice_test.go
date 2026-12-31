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
	"glitched-nova/internal/ui/usage"
)

// CHAT-28, CHAT-29
func TestPhoneAtAUsageLimit(t *testing.T) {
	st, _, tt := toolsChat(t, 320, 1, false)
	be := &mockMobileBackend{}
	st.Backend, st.Connection = be, state.ConnConnected
	reset := time.Now().Add(3 * time.Hour)
	show := func(at time.Time) {
		changeChat(st, tt, func() {
			st.UpdateThreadCopies(toolsThread, func(th *protocol.Thread) {
				th.Status, th.ActiveRunID, th.LastRunStatus = protocol.ThreadStatusError, "", protocol.RunStatusFailed
				th.LastRunLimit = &protocol.RunLimit{RunID: "r1", ResetsAt: &at, Then: protocol.LimitContinues}
			})
		})
		advanceFrames(tt, 200*time.Millisecond)
	}
	look := func(name, text, button string) {
		t.Helper()
		wantTexts(t, tt, text)
		r, notice := findRect(t, tt, button), findRect(t, tt, text)
		if r.H < HitMin || r.X < notice.X || r.X+r.W > notice.X+notice.W || notice.X+notice.W > 320 {
			t.Errorf("the button is at %+v, the notice at %+v", r, notice)
		}
		dir := os.Getenv("NOVA_PROOF_DIR")
		if dir == "" {
			return
		}
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	show(reset)
	at := usage.ResetTime(reset, time.Now())
	look("phone-limit-continues", "Claude Code: usage limit reached · continues at "+at, chat.CancelAtReset)
	tapByLabel(t, tt, chat.CancelAtReset)
	advanceFrames(tt, 200*time.Millisecond)
	want := protocol.ThreadAtLimitResetParams{ThreadID: toolsThread, RunID: "r1", Continue: false}
	if got := be.asked(protocol.MethodThreadAtLimitReset); len(got) != 1 || got[0] != want {
		t.Fatalf("after cancel: got %+v, want one call with %+v", got, want)
	}
	look("phone-limit-waits", "Claude Code: usage limit reached · resets "+at, chat.ContinueAtReset)
	tapByLabel(t, tt, chat.ContinueAtReset)
	tt.Frame()
	look("phone-limit-chosen", "Claude Code: usage limit reached · continues at "+at, chat.CancelAtReset)
	want.Continue = true
	if got := be.asked(protocol.MethodThreadAtLimitReset); len(got) != 2 || got[1] != want {
		t.Fatalf("after choosing to continue: got %+v, want a second call with %+v", got, want)
	}
	if len(be.sent) != 0 {
		t.Errorf("sent before the reset: %+v", be.sent)
	}
	show(time.Now().Add(-time.Minute))
	look("phone-limit-over", "The Claude Code usage limit has reset. This chat continues soon.", chat.Continue)
	tapByLabel(t, tt, chat.Continue)
	advanceFrames(tt, 200*time.Millisecond)
	if len(be.sent) != 1 || be.sent[0].CommandID != protocol.ContinueID("r1") {
		t.Errorf("sent %+v", be.sent)
	}
}
