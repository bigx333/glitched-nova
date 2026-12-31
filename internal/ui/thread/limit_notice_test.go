package thread_test

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type limitBackend struct {
	continueBackend
	chosen []protocol.ThreadAtLimitResetParams
}

func (b *limitBackend) Call(ctx context.Context, method string, params, out any) error {
	if p, ok := params.(protocol.ThreadAtLimitResetParams); ok && method == protocol.MethodThreadAtLimitReset {
		b.chosen = append(b.chosen, p)
		return nil
	}
	return b.continueBackend.Call(ctx, method, params, out)
}

// CHAT-28, CHAT-29. The user can take back that a chat goes on at the reset, and have it go on after.
func TestChatAtAUsageLimit(t *testing.T) {
	restore := thread.SetNowForTest(limitsNow)
	t.Cleanup(func() { restore() })
	b := &limitBackend{continueBackend: continueBackend{mockBackend: &mockBackend{}}}
	st := state.NewAppState(b)
	st.Connection = state.ConnConnected
	reset := limitsNow.Add(3 * time.Hour)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Work", ProviderID: "claude", Status: protocol.ThreadStatusError, LastRunStatus: protocol.RunStatusFailed,
		LastRunLimit: &protocol.RunLimit{RunID: "r1", ResetsAt: &reset, Then: protocol.LimitContinues}})
	dark := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Watch(dark.Get, func(now, _ bool) { theme.ApplyTheme(now, s.Color{}) })
		thread.ChatView(st, "t")
	}, 700, 500)
	defer tt.Close()
	shot := func(name string) {
		t.Helper()
		for _, d := range []bool{true, false} {
			dark.Set(d)
			tt.Frame()
			tt.Frame()
			dir := os.Getenv("NOVA_PROOF_DIR")
			if dir == "" {
				continue
			}
			f, err := os.Create(filepath.Join(dir, name+map[bool]string{true: "-dark", false: "-light"}[d]+".png"))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, tt.Image()); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
		}
	}
	press := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	shot("limit-continues")
	press(chat.CancelAtReset)
	shot("limit-waits")
	if !tt.HasText("Claude Code: usage limit reached · resets " + reset.Local().Format("3:04 PM")) {
		t.Errorf("no limit and reset time: %q", tt.Texts())
	}
	press(chat.ContinueAtReset)
	if want := []bool{false, true}; len(b.chosen) != 2 || b.chosen[0].Continue != want[0] || b.chosen[1].Continue != want[1] || b.chosen[0].RunID != "r1" {
		t.Fatalf("chosen %+v", b.chosen)
	}
	if len(b.sent) != 0 {
		t.Fatalf("it went on before the reset: %+v", b.sent)
	}
	thread.SetNowForTest(reset.Add(time.Minute))
	shot("limit-over")
	press(chat.Continue)
	if len(b.sent) != 1 || b.sent[0].Text != protocol.LimitContinuePrompt || b.sent[0].CommandID != protocol.ContinueID("r1") {
		t.Errorf("sent %+v", b.sent)
	}
	if tt.HasText(chat.Continue) {
		t.Error("the notice stays after it went on")
	}
}
