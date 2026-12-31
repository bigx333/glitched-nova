package mobile

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The answer to a secret question is masked and goes to the hub. The phone
// forgets it with the chat, or once it is sent.
func TestPhoneSecretAnswerIsNotKept(t *testing.T) {
	const field, secret = "Other answer", "made_up_answer_9035"
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Sound.SetMuted(true)
	for _, id := range []string{"t", "t2"} {
		st.UpsertThread(protocol.Thread{ID: id, Title: "Ask " + id, Status: protocol.ThreadStatusWaiting, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "t", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Sign in", CreatedAt: time.Now(),
		Questions: []protocol.ClarifyQuestion{{ID: "pass", Prompt: "Which password?", Secret: true}}}}
	sh := NewShell()
	sh.openThread(st, "t")
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)
	write := func() {
		t.Helper()
		tapByLabel(t, tt, field)
		tt.Type(secret)
		advanceFrames(tt, 200*time.Millisecond)
	}
	kept := func() bool {
		return len(sh.ClarifyOther)+len(sh.clarifyOtherSigs)+len(sh.EnvRevealed)+len(sh.ClarifySelected) > 0
	}

	write()
	if !kept() || slices.Contains(tt.Texts(), secret) {
		t.Errorf("typed: %v, texts %q", kept(), tt.Texts())
	}
	tapByLabel(t, tt, "Show answer")
	if !slices.Contains(tt.Texts(), secret) {
		t.Error("Show doesn't show it")
	}
	sh.openThread(st, "t2")
	advanceFrames(tt, time.Second)
	if kept() {
		t.Error("the draft stays when the chat is left")
	}

	sh.openThread(st, "t")
	advanceFrames(tt, time.Second)
	write()
	tt.Type(" ") // A space can be a part of it.
	tt.Frame()
	tapByLabel(t, tt, "Confirm")
	var got []protocol.RequestResolveParams
	for end := time.Now().Add(3 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		tt.Frame()
		be.mu.Lock()
		got = append(got, be.resolved...)
		be.mu.Unlock()
	}
	if len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["pass"], []string{secret + " "}) {
		t.Fatalf("%d answers", len(got))
	}
	if a := st.ActiveRequests["t"][0].Resolution.Answers["pass"]; !slices.Equal(a, []string{protocol.AnswerHidden}) {
		t.Errorf("the app keeps %q", a)
	}
	advanceFrames(tt, time.Second)
	if kept() {
		t.Error("the draft stays after the answer")
	}
}
