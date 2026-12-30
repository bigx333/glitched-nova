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
	t.Cleanup(tt.Close)

	if tt.HasText("Run the tests") {
		t.Fatalf("buttons render before any reply action exists; texts=%q", tt.Texts())
	}
	st.ApplyReplyActionDelta(runTests)
	st.ApplyReplyActionDelta(fixLint)
	tt.Frame()
	if !tt.HasText("Run the tests") || !tt.HasText("Fix lint") {
		t.Fatalf("expected ready subagent button and failed button; texts=%q", tt.Texts())
	}
	if d := buttonDescription(tt, "Run the tests"); !strings.Contains(d, "Start as new subagent") {
		t.Fatalf("ready subagent tooltip = %q, want it to name the subagent target", d)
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
	if d := buttonDescription(tt, "Run the tests"); !strings.Contains(d, "Working") || !strings.Contains(d, "Click to open") {
		t.Fatalf("started button tooltip = %q, want working and an open hint", d)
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
	t.Cleanup(tt.Close)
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
	t.Cleanup(tt.Close)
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

func TestInlineReplyActionsRenderInBullets(t *testing.T) {
	const tid = "thr_brief"
	now := time.Now()
	action := func(id, label string, target protocol.ReplyActionTarget, ord int) protocol.ReplyAction {
		return protocol.ReplyAction{ID: id, ThreadID: tid, MessageID: "m-brief", Ordinal: ord, Label: label, Prompt: label, Target: target, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}
	}
	form := action("act_form", "Fill in the form", protocol.ReplyActionTargetThread, 0)
	done := action("act_done", "Summarize inbox", protocol.ReplyActionTargetThread, 1)
	done.State, done.StartedThreadID = protocol.ReplyActionStateStarted, "thr_done"
	draft := action("act_draft", "Draft the reply", protocol.ReplyActionTargetSubagent, 2)
	clear := action("act_clear", "Clear the old exports", protocol.ReplyActionTargetThread, 3)
	clear.State, clear.Error = protocol.ReplyActionStateFailed, "disk busy"
	extra := action("act_extra", "Archive newsletters", protocol.ReplyActionTargetThread, 4)
	foreign := protocol.ReplyAction{ID: "act_foreign", ThreadID: "thr_other", MessageID: "m-other", Label: "Foreign", Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}

	mb := &replyActionBackend{press: func(id string) (*protocol.ReplyActionPressResult, error) {
		if id != form.ID {
			return nil, errors.New("unexpected press " + id)
		}
		started := form
		started.State, started.StartedThreadID, started.UpdatedAt = protocol.ReplyActionStateStarted, "thr_form", now.Add(time.Second)
		return &protocol.ReplyActionPressResult{Action: started, Thread: &protocol.Thread{ID: "thr_form", Title: "Fill in the form", Status: protocol.ThreadStatusWorking}}, nil
	}}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Morning Brief", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.UpsertThread(protocol.Thread{ID: "thr_done", Title: "Summarize inbox", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
	brief := "Morning Brief:\n\n" +
		"- Pebble sent a replacement link. [Fill in the form](action:act_form)\n" +
		"- Inbox is summarized. [Summarize inbox](action:act_done)\n" +
		"- Kai asked for a reply. [Draft the reply](action:act_draft)\n" +
		"- Exports are piling up. [Clear the old exports](action:act_clear)\n" +
		"- An old idea. [Missing thing](action:missing)\n" +
		"- From elsewhere. [Foreign](action:act_foreign)\n"
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m-user", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Brief me", CreatedAt: now, UpdatedAt: now},
		{ID: "m-brief", ThreadID: tid, RunID: "run_1", Role: protocol.RoleAssistant, Status: "complete", Text: brief, CreatedAt: now.Add(time.Second), UpdatedAt: now},
	}
	for _, a := range []protocol.ReplyAction{form, done, draft, clear, extra, foreign} {
		st.ApplyReplyActionDelta(a)
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 920, 900)
	t.Cleanup(tt.Close)
	tt.Frame()

	// Each placed action renders once, inline, and none repeats below.
	for _, label := range []string{"Fill in the form", "Summarize inbox", "Draft the reply", "Clear the old exports", "Archive newsletters"} {
		if n := countButtons(tt, label); n != 1 {
			t.Fatalf("%q renders as %d buttons, want 1; texts=%q", label, n, tt.Texts())
		}
	}
	for _, c := range []struct{ bullet, label string }{
		{"Pebble sent a replacement link.", "Fill in the form"},
		{"Inbox is summarized.", "Summarize inbox"},
		{"Kai asked for a reply.", "Draft the reply"},
		{"Exports are piling up.", "Clear the old exports"},
	} {
		line, ok := tt.Find(c.bullet + " ￼")
		if !ok {
			t.Fatalf("bullet %q not one line with its button; texts=%q", c.bullet, tt.Texts())
		}
		btn := buttonRect(t, tt, c.label)
		if btn.Y < line.Y-4 || btn.Y+btn.H > line.Y+line.H+4 || btn.X < line.X {
			t.Fatalf("%q at %+v, outside its bullet line %+v", c.label, btn, line)
		}
	}
	// The fallback row holds only the action the reply did not place.
	extraRect, line := buttonRect(t, tt, "Archive newsletters"), buttonRect(t, tt, "Clear the old exports")
	if extraRect.Y <= line.Y {
		t.Fatalf("fallback button at %+v not below the reply's bullets (%+v)", extraRect, line)
	}

	// Unknown and cross-thread links read as plain text.
	for _, label := range []string{"Missing thing", "Foreign"} {
		if !tt.HasText(label) {
			t.Fatalf("%q missing; texts=%q", label, tt.Texts())
		}
		if _, ok := tt.AccessByRole(ui.RoleButton, label); ok {
			t.Fatalf("%q renders as a button", label)
		}
		if _, ok := tt.AccessByRole(ui.RoleLink, label); ok {
			t.Fatalf("%q renders as a link", label)
		}
	}

	if d := buttonDescription(tt, "Summarize inbox"); !strings.Contains(d, "Done") {
		t.Fatalf("started action tooltip = %q, want done", d)
	}
	if d := buttonDescription(tt, "Clear the old exports"); !strings.Contains(d, "disk busy") {
		t.Fatalf("failed action tooltip = %q, want its error", d)
	}

	// A click on an inline button presses it, and the pill updates in place.
	if err := tt.Click("Fill in the form"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := mb.pressCount(); got != 1 {
		t.Fatalf("presses = %d, want 1", got)
	}
	if d := buttonDescription(tt, "Fill in the form"); !strings.Contains(d, "Working") {
		t.Fatalf("pressed inline button tooltip = %q, want working", d)
	}
	if n := countButtons(tt, "Fill in the form"); n != 1 {
		t.Fatalf("pressed inline action renders as %d buttons", n)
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

func countButtons(tt *ui.Tester, name string) int {
	n := 0
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && a.Name == name {
			n++
		}
	}
	return n
}

func buttonRect(t *testing.T, tt *ui.Tester, name string) ui.Rect {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, name)
	if !ok {
		t.Fatalf("no %q button; texts=%q", name, tt.Texts())
	}
	return info.Bounds
}
