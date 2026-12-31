package mobile

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func TestPhoneSendWithComposition(t *testing.T) {
	for _, tc := range []struct{ prefix, mark, delivery string }{
		{"Between thi", "s", "auto"},
		{"caf", "é", "queue"},
		{"", "你好", "auto"},
	} {
		t.Run(tc.prefix+tc.mark, func(t *testing.T) {
			be, st, sh, tt := busyPhone(t, true, tc.delivery)
			kept := &keptDrafts{t: t}
			sh.LoadDrafts(nil, kept.keep)
			typeDraft(tt, sh, tc.prefix)
			if got := kept.last[sh.DraftChat].Text; got != tc.prefix {
				t.Fatalf("kept %q before sending", got)
			}
			// As Android's setComposingText, with the caret at the end.
			client := tt.TextInputState().Client
			end := ui.UTF16Len(tc.mark)
			client.SetMarkedText(nil, tc.mark, ui.TextInputRange{Start: end, End: end})
			tt.Frame()
			if !sh.composerText.Composing() || sh.draftTextSig.Peek() != tc.prefix {
				t.Fatal("expected uncommitted text")
			}
			tapByLabel(t, tt, "Send message")
			if len(be.sent) != 1 || be.sent[0].Text != tc.prefix+tc.mark || be.sent[0].Delivery != tc.delivery {
				t.Fatalf("sent %+v", be.sent)
			}
			client.UnmarkText() // A late finishComposingText must do nothing.
			wantDraft(t, tt, sh, "after send", "")
			if sh.composerText.Composing() || len(kept.last) != 0 {
				t.Fatal("sent text stayed in the composer or saved drafts")
			}
			sh, tt = kept.open(st)
			sh.openThread(st, "th-1")
			wantDraft(t, tt, sh, "after restart", "")
		})
	}
}

func TestPhoneNewThreadWithComposition(t *testing.T) {
	be, _, sh, tt, _ := pickPhone(t, "")
	typeDraft(tt, sh, "Say ")
	tt.Compose("こんにちは", 5)
	tapByLabel(t, tt, "Send message")
	got := be.asked(protocol.MethodLaunchStart)
	if len(got) != 1 || got[0].(protocol.LaunchStartParams).Thread.InitialPrompt != "Say こんにちは" {
		t.Fatalf("launches %+v", got)
	}
	wantDraft(t, tt, sh, "after launch", "")
}

func TestPhoneConfirmWithComposition(t *testing.T) {
	be, st, sh := phoneAsk(t, false)
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "t", Kind: protocol.RequestKindClarify,
		Status: protocol.RequestStatusPending, Title: "Name it"}}
	sh.openThread(st, "t")
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)
	tapByLabel(t, tt, "Other answer")
	tt.Compose("你好", 2)
	tapByLabel(t, tt, "Confirm")
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.resolved) != 1 || !slices.Equal(be.resolved[0].Resolution.Answers["q-default"], []string{"你好"}) {
		t.Fatalf("answers %+v", be.resolved)
	}
}
