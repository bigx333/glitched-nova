package thread_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type replyActionBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	presses []string
	press   func(actionID string) (*protocol.ReplyActionPressResult, error)
}

func (b *replyActionBackend) PressReplyAction(_ context.Context, _, actionID string) (*protocol.ReplyActionPressResult, error) {
	b.mu.Lock()
	b.presses = append(b.presses, actionID)
	b.mu.Unlock()
	return b.press(actionID)
}

func (b *replyActionBackend) pressCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.presses)
}

func TestReplyActionButtonsLaunchLinkAndOpen(t *testing.T) {
	const tid = "thr_parent"
	now := time.Now()
	started := func(a protocol.ReplyAction, childID string) protocol.ReplyAction {
		a.State, a.StartedThreadID, a.UpdatedAt = protocol.ReplyActionStateStarted, childID, a.UpdatedAt.Add(time.Second)
		return a
	}
	runTests := protocol.ReplyAction{ID: "act_tests", ThreadID: tid, MessageID: "m-asst", Label: "Run the tests", Prompt: "Run go test ./...", Target: protocol.ReplyActionTargetSubagent, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}
	fixLint := protocol.ReplyAction{ID: "act_lint", ThreadID: tid, MessageID: "m-asst", Ordinal: 1, Label: "Fix lint", Prompt: "Fix lint", Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateFailed, Error: "provider offline", CreatedAt: now, UpdatedAt: now}

	mb := &replyActionBackend{}
	mb.press = func(id string) (*protocol.ReplyActionPressResult, error) {
		switch id {
		case runTests.ID:
			return &protocol.ReplyActionPressResult{
				Action: started(runTests, "thr_sub"),
				Thread: &protocol.Thread{ID: "thr_sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: tid, Title: "Run the tests", Status: protocol.ThreadStatusWorking, ActiveRunID: "run_sub"},
			}, nil
		case fixLint.ID:
			return &protocol.ReplyActionPressResult{
				Action: started(fixLint, "thr_new"),
				Thread: &protocol.Thread{ID: "thr_new", Kind: protocol.ThreadKindThread, Title: "Fix lint", Status: protocol.ThreadStatusWorking},
			}, nil
		}
		return nil, errors.New("unknown action")
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Parent", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m-user", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "What next?", CreatedAt: now, UpdatedAt: now},
		{ID: "m-asst", ThreadID: tid, RunID: "run_1", Role: protocol.RoleAssistant, Status: "complete", Text: "Two follow-ups are ready.", CreatedAt: now.Add(time.Second), UpdatedAt: now},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 920, 900)

	if tt.HasText("Run the tests") {
		t.Fatalf("buttons render before any reply action exists; texts=%q", tt.Texts())
	}
	st.ApplyReplyActionDelta(runTests)
	st.ApplyReplyActionDelta(fixLint)
	tt.Frame()
	if !tt.HasText("Run the tests") || !tt.HasText("Subagent") || !tt.HasText("Fix lint") {
		t.Fatalf("expected ready subagent button and failed button; texts=%q", tt.Texts())
	}
	if d := buttonDescription(tt, "Fix lint"); !strings.Contains(d, "provider offline") || !strings.Contains(d, "retry") {
		t.Fatalf("failed button tooltip = %q, want the error and a retry hint", d)
	}

	// First press launches and links; the user stays on the parent thread.
	if err := tt.Click("Run the tests"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := mb.pressCount(); got != 1 {
		t.Fatalf("presses = %d, want 1", got)
	}
	if r := st.ActiveRoute(); r.ID != tid {
		t.Fatalf("first press navigated to %q, want to stay on %q", r.ID, tid)
	}
	if subs := st.SubagentsForParent(tid); len(subs) != 1 || subs[0].ID != "thr_sub" {
		t.Fatalf("launched subagent not attached under parent: %+v", subs)
	}
	if a, _ := st.ReplyAction(tid, runTests.ID); st.ReplyActionPhaseOf(a) != state.ReplyActionRunning {
		t.Fatalf("phase = %v, want running while the subagent works", st.ReplyActionPhaseOf(a))
	}
	if !tt.HasText("Open") || !strings.Contains(buttonDescription(tt, "Run the tests"), "Click to open") {
		t.Fatalf("started button shows no Open affordance; texts=%q", tt.Texts())
	}

	// The subagent's run ends through the realtime path; the button turns done.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRunEnd, ThreadID: "thr_sub", RunID: "run_sub",
		RunEnd: &protocol.RunEndDelta{RunID: "run_sub", Status: protocol.RunStatusCompleted},
	}})
	tt.Frame()
	if a, _ := st.ReplyAction(tid, runTests.ID); st.ReplyActionPhaseOf(a) != state.ReplyActionDone {
		t.Fatalf("phase = %v, want done after the subagent run ends", st.ReplyActionPhaseOf(a))
	}

	// A stale message.list snapshot never regresses the started button.
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages:     st.MessagesFor(tid),
		ReplyActions: []protocol.ReplyAction{runTests},
	})
	tt.Frame()
	if a, _ := st.ReplyAction(tid, runTests.ID); a.State != protocol.ReplyActionStateStarted {
		t.Fatalf("stale snapshot regressed action to %q", a.State)
	}

	// Pressing the started button opens the subagent and never presses again.
	if err := tt.Click("Run the tests"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != "thr_sub" {
		t.Fatalf("started click opened %+v, want thr_sub", r)
	}
	if got := mb.pressCount(); got != 1 {
		t.Fatalf("started click pressed again: presses = %d", got)
	}

	// Back on the parent, the failed button retries.
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
	tt.Frame()
	if err := tt.Click("Fix lint"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := mb.pressCount(); got != 2 {
		t.Fatalf("retry presses = %d, want 2", got)
	}
	if th, ok := st.FindThread("thr_new"); !ok || th.Kind != protocol.ThreadKindThread {
		t.Fatalf("retry did not add the launched thread")
	}
	if d := buttonDescription(tt, "Fix lint"); !strings.Contains(d, "Click to open") {
		t.Fatalf("retried button tooltip = %q, want it to open the new thread", d)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}

func TestUnattachedReplyActionsRenderAtTimelineEnd(t *testing.T) {
	const tid = "thr_orphan"
	now := time.Now()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Orphan", Status: protocol.ThreadStatusIdle})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m-asst", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: "Done.", CreatedAt: now},
	}
	st.ApplyReplyActionDelta(protocol.ReplyAction{ID: "act_far", ThreadID: tid, MessageID: "m-unloaded", Label: "Open follow-up", Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now})

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 920, 700)
	if !tt.HasText("Open follow-up") {
		t.Fatalf("unattached reply action not rendered; texts=%q", tt.Texts())
	}
}

func TestThreadLinkWithMessageFragmentJumpsToSourceMessage(t *testing.T) {
	now := time.Now()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "thr_src", Title: "Source", Status: protocol.ThreadStatusIdle, CreatedAt: now})
	st.ActiveMessages["thr_src"] = []protocol.Message{
		{ID: "msg_1", ThreadID: "thr_src", Role: protocol.RoleAssistant, Status: "complete", Text: "First reply.", CreatedAt: now},
		{ID: "msg_target", ThreadID: "thr_src", Role: protocol.RoleAssistant, Status: "complete", Text: "Target reply.", CreatedAt: now.Add(time.Second)},
	}
	st.OpenOrFocusThreadMessage("thr_src", "msg_target")
	if got := st.PendingMessageJumpFor("thr_src"); got != "msg_target" {
		t.Fatalf("PendingMessageJumpFor = %q, want msg_target", got)
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, "thr_src")
	}, 920, 700)
	tt.Frame()

	if got := st.PendingMessageJumpFor("thr_src"); got != "" {
		t.Fatalf("pending message jump was not consumed after mounting timeline: %q", got)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}

func buttonDescription(tt *ui.Tester, name string) string {
	info, _ := tt.AccessByRole(ui.RoleButton, name)
	return info.Description
}
