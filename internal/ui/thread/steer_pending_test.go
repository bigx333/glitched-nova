package thread_test

import (
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// A message the agent has not taken yet has a clock beside its time, and
// nothing to read or press. The clock goes once the agent has the message.
func TestPendingSteerHasOnlyAClock(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	tid := "th-steer-pending"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Busy captain", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", CreatedAt: now, UpdatedAt: now})
	list := func(pending bool) {
		st.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
			{ID: "msg-1", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Run the long tests", CreatedAt: now.Add(-2 * time.Second)},
			{ID: "msg-2", ThreadID: tid, RunID: "run-1", Role: protocol.RoleAssistant, Status: "streaming", Text: "Running go test...", CreatedAt: now.Add(-time.Second)},
			{ID: "msg-steer", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Check the logs instead", SteerPending: pending, CreatedAt: now},
		}})
	}
	list(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	clock, ok := tt.Find(thread.WaitingLabel)
	if !ok {
		t.Fatalf("no clock on a waiting message; texts=%q", tt.Texts())
	}
	msg, ok := tt.Find("Check the logs instead")
	if !ok || clock.Y < msg.Y+msg.H {
		t.Errorf("the clock at %+v isn't below its message at %+v", clock, msg)
	}
	for _, text := range tt.Texts() {
		if strings.Contains(text, "Interrupt") || strings.Contains(text, "current step") {
			t.Errorf("a waiting message says %q", text)
		}
	}

	list(false)
	st.TouchThreadMessages(tid)
	tt.Frame()
	if _, ok := tt.Find(thread.WaitingLabel); ok {
		t.Error("the clock stays once the agent has the message")
	}
	if !tt.HasText("Check the logs instead") {
		t.Errorf("the message is gone; texts=%q", tt.Texts())
	}
}
