package thread_test

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type continueBackend struct {
	*mockBackend
	sent []protocol.MessageSendParams
}

func (b *continueBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent = append(b.sent, p)
	return protocol.MessageSendResult{}, nil
}

func TestChatOffersToContinueAfterARestart(t *testing.T) {
	b := &continueBackend{mockBackend: &mockBackend{}}
	st := state.NewAppState(b)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Work", Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusAborted, LastRunCutOff: "r1"})
	dark := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Watch(dark.Get, func(now, _ bool) { theme.ApplyTheme(now, s.Color{}) })
		thread.ChatView(st, "t")
	}, 700, 500)
	defer tt.Close()
	shot := func(name string) {
		tt.Frame()
		tt.Frame()
		dir := os.Getenv("NOVA_PROOF_DIR")
		if dir == "" {
			return
		}
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	shot("restart.png")
	dark.Set(false)
	shot("restart-light.png")
	if !tt.HasText("The hub restarted while the agent was working.") || len(b.sent) != 0 {
		t.Fatalf("sent %+v; texts=%q", b.sent, tt.Texts())
	}
	if err := tt.Click(chat.Continue); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(b.sent) != 1 || b.sent[0].ThreadID != "t" {
		t.Errorf("sent %+v", b.sent)
	}
}

// A chat that goes on by itself says so, and has no button that would do it twice.
func TestChatSaysThatItContinuesAfterARestart(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Work", Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusAborted, ContinuesSoon: true})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "t")
	}, 700, 500)
	defer tt.Close()
	tt.Frame()
	const notice = "The hub restarted while the agent was working. This chat continues soon."
	if !tt.HasText(notice) || tt.HasText(chat.Continue) {
		t.Errorf("texts=%q", tt.Texts())
	}
	// A chat outside the sidebar still gets its new title and run state.
	st.Backend = &archiveBackend{pagedBackend: &pagedBackend{}}
	st.ShowThreads(nil)
	st.RefreshOpenThreads()
	tt.Frame()
	if tt.HasText(notice) || !tt.HasText("Long") || len(st.Threads) != 0 {
		t.Errorf("after refresh: texts=%q, sidebar has %d threads", tt.Texts(), len(st.Threads))
	}
}
