package thread_test

import (
	"errors"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const pendingSteerNote = "Waiting for the agent's current step to finish"

// A steer the agent has not taken yet says so and offers "Interrupt now",
// which asks the hub to interrupt the turn and deliver that message.
func TestPendingSteerShowsWaitingAndInterruptsNow(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-steer-pending"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:          tid,
		Title:       "Busy captain",
		Status:      protocol.ThreadStatusWorking,
		ActiveRunID: "run-1",
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	st.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "msg-1", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Run the long tests", CreatedAt: now.Add(-2 * time.Second)},
		{ID: "msg-2", ThreadID: tid, RunID: "run-1", Role: protocol.RoleAssistant, Status: "streaming", Text: "Running go test...", CreatedAt: now.Add(-time.Second)},
		{ID: "msg-steer", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Stop and check the logs instead", SteerPending: true, CreatedAt: now},
	}})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)
	if !tt.HasText(pendingSteerNote) || !tt.HasText("Interrupt now") {
		t.Fatalf("pending steer not shown; texts=%q", tt.Texts())
	}

	if err := tt.Click("Interrupt now"); err != nil {
		t.Fatalf("click Interrupt now: %v", err)
	}
	mb.mu.Lock()
	calls := append([]protocol.MessageInterruptSteerParams(nil), mb.interruptSteers...)
	mb.mu.Unlock()
	if len(calls) != 1 || calls[0].ThreadID != tid || calls[0].MessageID != "msg-steer" {
		t.Fatalf("interrupt steer calls = %+v, want one for msg-steer", calls)
	}
	tt.Frame()
	if tt.HasText(pendingSteerNote) || tt.HasText("Interrupt now") {
		t.Fatalf("pending steer still shown after interrupting; texts=%q", tt.Texts())
	}
}

// Ordinary user messages, and steers the agent already took, show no pending state.
func TestTakenSteerShowsNoPendingState(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-steer-taken"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Busy", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", CreatedAt: now, UpdatedAt: now})
	st.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "msg-steer", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Check the logs", CreatedAt: now},
	}})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	if !tt.HasText("Check the logs") {
		t.Fatalf("message not rendered; texts=%q", tt.Texts())
	}
	if tt.HasText(pendingSteerNote) || tt.HasText("Interrupt now") {
		t.Fatalf("taken steer shown as pending; texts=%q", tt.Texts())
	}
}

// When the hub could not take the steer back yet, the note comes back.
func TestPendingSteerNoteRestoredWhenStillPending(t *testing.T) {
	mb := &mockBackend{interruptResult: protocol.MessageInterruptSteerResult{StillPending: true}}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-steer-still"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Busy", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", CreatedAt: now, UpdatedAt: now})
	st.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "msg-steer", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Check the logs", SteerPending: true, CreatedAt: now},
	}})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	if err := tt.Click("Interrupt now"); err != nil {
		t.Fatalf("click Interrupt now: %v", err)
	}
	tt.Frame()
	if !tt.HasText(pendingSteerNote) || !tt.HasText("Interrupt now") {
		t.Fatalf("pending note not restored for a still-pending steer; texts=%q", tt.Texts())
	}
}

// When message.interruptSteer fails with an RPC error, JSON-RPC discards the
// result; the note must be restored and an error toast surfaced.
func TestPendingSteerNoteRestoredOnRPCError(t *testing.T) {
	mb := &mockBackend{interruptErr: errors.New("connection lost")}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-steer-err"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Busy", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", CreatedAt: now, UpdatedAt: now})
	st.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "msg-steer", ThreadID: tid, RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "Check the logs", SteerPending: true, CreatedAt: now},
	}})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	if err := tt.Click("Interrupt now"); err != nil {
		t.Fatalf("click Interrupt now: %v", err)
	}
	tt.Frame()
	if !tt.HasText(pendingSteerNote) || !tt.HasText("Interrupt now") {
		t.Fatalf("pending note not restored after RPC error; texts=%q", tt.Texts())
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Interrupt failed" {
		t.Fatalf("expected Interrupt failed toast, got %+v", st.Toasts)
	}
}
