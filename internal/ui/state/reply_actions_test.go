package state_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type pressBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	presses int
	release chan struct{}
	result  protocol.ReplyActionPressResult
}

func (b *pressBackend) PressReplyAction(_ context.Context, _, _ string) (*protocol.ReplyActionPressResult, error) {
	b.mu.Lock()
	b.presses++
	b.mu.Unlock()
	if b.release != nil {
		<-b.release
	}
	res := b.result
	return &res, nil
}

func (b *pressBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.presses
}

func replyAction(id string, st protocol.ReplyActionState, child string, at time.Time) protocol.ReplyAction {
	return protocol.ReplyAction{ID: id, ThreadID: "thr", MessageID: "m1", Label: id, Target: protocol.ReplyActionTargetSubagent, State: st, StartedThreadID: child, CreatedAt: at, UpdatedAt: at}
}

func TestReplyActionsMergeMonotonically(t *testing.T) {
	t0 := time.Now()
	st := state.NewAppState(nil)
	msg := protocol.Message{ID: "m1", ThreadID: "thr", RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: t0}

	started := replyAction("act", protocol.ReplyActionStateStarted, "thr_child", t0.Add(time.Second))
	st.ApplyMessageList("thr", protocol.MessageListResult{Messages: []protocol.Message{msg}})
	st.ApplyReplyActionDelta(started)

	// A later snapshot taken before the press still says ready.
	stale := msg
	stale.Actions = []protocol.ReplyAction{replyAction("act", protocol.ReplyActionStateReady, "", t0.Add(time.Hour))}
	st.ApplyMessageList("thr", protocol.MessageListResult{Messages: []protocol.Message{stale}, ReplyActions: stale.Actions})

	got := st.ReplyActionsForMessage("thr", "m1")
	if len(got) != 1 || got[0].State != protocol.ReplyActionStateStarted || got[0].StartedThreadID != "thr_child" {
		t.Fatalf("ReplyActionsForMessage = %+v, want the started action", got)
	}
	if acts := st.MessagesFor("thr")[0].Actions; len(acts) != 1 || acts[0].State != protocol.ReplyActionStateStarted {
		t.Fatalf("message actions regressed: %+v", acts)
	}

	// Delta through the realtime path, attached by run when the message ID is unknown.
	byRun := replyAction("act_run", protocol.ReplyActionStateReady, "", t0)
	byRun.MessageID, byRun.RunID = "", "r1"
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaReplyAction, ThreadID: "thr", ReplyAction: &protocol.ReplyActionDelta{Action: byRun}}})
	if got := st.ReplyActionsForMessage("thr", "m1"); len(got) != 2 {
		t.Fatalf("run-attached delta not shown under its reply: %+v", got)
	}

	orphan := replyAction("act_orphan", protocol.ReplyActionStateReady, "", t0)
	orphan.MessageID = "m_unloaded"
	st.ApplyReplyActionDelta(orphan)
	if got := st.UnattachedReplyActionsFor("thr"); len(got) != 1 || got[0].ID != "act_orphan" {
		t.Fatalf("UnattachedReplyActionsFor = %+v, want only act_orphan", got)
	}
}

func TestSubagentsLiveApartFromThreads(t *testing.T) {
	t0 := time.Now()
	st := state.NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "parent", Title: "Parent"})
	st.UpsertThread(protocol.Thread{ID: "s2", Kind: protocol.ThreadKindSubagent, ParentThreadID: "parent", Title: "Second", CreatedAt: t0.Add(time.Minute)})
	st.UpsertThread(protocol.Thread{ID: "s1", Kind: protocol.ThreadKindSubagent, ParentThreadID: "parent", Title: "First", CreatedAt: t0})
	st.UpsertThread(protocol.Thread{ID: "s3", Kind: protocol.ThreadKindSubagent, ParentThreadID: "parent", Archived: true, CreatedAt: t0})
	st.UpsertThread(protocol.Thread{ID: "other", Kind: protocol.ThreadKindSubagent, ParentThreadID: "elsewhere"})

	if len(st.Threads) != 1 {
		t.Fatalf("subagents leaked into Threads: %+v", st.Threads)
	}
	subs := st.SubagentsForParent("parent")
	if len(subs) != 2 || subs[0].ID != "s1" || subs[1].ID != "s2" {
		t.Fatalf("SubagentsForParent = %+v, want s1, s2", subs)
	}
	if th, ok := st.FindThread("s1"); !ok || th.Title != "First" {
		t.Fatalf("FindThread misses a subagent")
	}

	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaRunStart, ThreadID: "s1", RunStart: &protocol.RunStartDelta{RunID: "r"}}})
	if th, _ := st.FindThread("s1"); th.Status != protocol.ThreadStatusWorking {
		t.Fatalf("run start did not reach the subagent: %q", th.Status)
	}
	st.UpdateThreadCopies("s1", func(th *protocol.Thread) { th.NeedsAttention = true })
	if th, _ := st.FindThread("s1"); !th.NeedsAttention {
		t.Fatalf("UpdateThreadCopies did not reach the subagent")
	}

	st.RemoveThread("s1")
	if _, ok := st.FindThread("s1"); ok {
		t.Fatalf("RemoveThread left the subagent")
	}
}

func TestTriggerReplyActionPressesOnceThenOpens(t *testing.T) {
	t0 := time.Now()
	be := &pressBackend{release: make(chan struct{})}
	be.result = protocol.ReplyActionPressResult{
		Action: replyAction("act", protocol.ReplyActionStateStarted, "thr_child", t0.Add(time.Second)),
		Thread: &protocol.Thread{ID: "thr_child", Kind: protocol.ThreadKindSubagent, ParentThreadID: "thr", Status: protocol.ThreadStatusWorking},
	}
	st := state.NewAppState(be)
	ui := make(chan func(), 1)
	st.SetAsyncDispatchForTest(func(fn func()) { ui <- fn })
	st.UpsertThread(protocol.Thread{ID: "thr"})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "thr"})
	st.ApplyReplyActionDelta(replyAction("act", protocol.ReplyActionStateReady, "", t0))

	st.TriggerReplyAction("thr", "act", nil)
	a, _ := st.ReplyAction("thr", "act")
	if st.ReplyActionPhaseOf(a) != state.ReplyActionPressing {
		t.Fatalf("phase while in flight = %v, want pressing", st.ReplyActionPhaseOf(a))
	}
	st.TriggerReplyAction("thr", "act", nil) // double click while in flight
	close(be.release)
	(<-ui)()
	if n := be.count(); n != 1 {
		t.Fatalf("presses = %d, want 1 despite the double click", n)
	}
	if r := st.ActiveRoute(); r.ID != "thr" {
		t.Fatalf("first press navigated to %q", r.ID)
	}
	if subs := st.SubagentsForParent("thr"); len(subs) != 1 {
		t.Fatalf("launched subagent missing: %+v", subs)
	}

	var opened string
	st.TriggerReplyAction("thr", "act", func(id string) { opened = id })
	if opened != "thr_child" || be.count() != 1 {
		t.Fatalf("started click opened %q with %d presses; want thr_child and no new press", opened, be.count())
	}
}

func TestApplyMessageListPrunesInactiveReplyActions(t *testing.T) {
	t0 := time.Now()
	st := state.NewAppState(nil)
	oldMsg := protocol.Message{ID: "m_old", ThreadID: "thr", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: t0}
	oldAct := protocol.ReplyAction{ID: "act_old", ThreadID: "thr", MessageID: "m_old", Label: "Old", Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateReady, CreatedAt: t0, UpdatedAt: t0}
	st.ApplyMessageList("thr", protocol.MessageListResult{
		Messages:     []protocol.Message{oldMsg},
		ReplyActions: []protocol.ReplyAction{oldAct},
	})
	if got := st.ReplyActionsForMessage("thr", "m_old"); len(got) != 1 {
		t.Fatalf("precondition: want old action loaded, got %+v", got)
	}

	// Switching to a new message version drops m_old and its action from message.list.
	newMsg := protocol.Message{ID: "m_new", ThreadID: "thr", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: t0.Add(time.Second)}
	st.ApplyMessageList("thr", protocol.MessageListResult{
		Messages:     []protocol.Message{newMsg},
		ReplyActions: nil,
		HasMore:      true,
	})
	if got := st.UnattachedReplyActionsFor("thr"); len(got) != 0 {
		t.Fatalf("inactive reply action leaked into unattached list: %+v", got)
	}
	if got := st.ReplyActionsForMessage("thr", "m_old"); len(got) != 0 {
		t.Fatalf("inactive reply action stayed on older kept message: %+v", got)
	}
	for _, m := range st.MessagesFor("thr") {
		if len(m.Actions) != 0 {
			t.Fatalf("message %s kept stale actions after partial refresh: %+v", m.ID, m.Actions)
		}
	}
}

func TestReplyActionsPlacedInlineLeaveTheRow(t *testing.T) {
	t0 := time.Now()
	st := state.NewAppState(nil)
	msg := protocol.Message{ID: "m1", ThreadID: "thr", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: t0,
		Text: "- Pebble sent a link. [Fill in the form](action:act_inline)\n- And `[x](action:act_code)` is code.\n- Also [Gone](action:act_orphan_inline)\n"}
	st.ApplyMessageList("thr", protocol.MessageListResult{Messages: []protocol.Message{msg}})
	for _, a := range []protocol.ReplyAction{
		replyAction("act_inline", protocol.ReplyActionStateReady, "", t0),
		replyAction("act_code", protocol.ReplyActionStateReady, "", t0.Add(time.Second)),
		replyAction("act_row", protocol.ReplyActionStateReady, "", t0.Add(2*time.Second)),
	} {
		st.ApplyReplyActionDelta(a)
	}
	var ids []string
	for _, a := range st.ReplyActionsForMessage("thr", "m1") {
		ids = append(ids, a.ID)
	}
	if len(ids) != 2 || ids[0] != "act_code" || ids[1] != "act_row" {
		t.Fatalf("row actions = %v, want [act_code act_row]", ids)
	}

	// An action whose reply is not loaded, but that a loaded message places
	// inline, shows there only.
	inline := replyAction("act_orphan_inline", protocol.ReplyActionStateReady, "", t0)
	inline.MessageID = "m_unloaded"
	orphan := replyAction("act_orphan", protocol.ReplyActionStateReady, "", t0)
	orphan.MessageID = "m_unloaded"
	st.ApplyReplyActionDelta(inline)
	st.ApplyReplyActionDelta(orphan)
	if got := st.UnattachedReplyActionsFor("thr"); len(got) != 1 || got[0].ID != "act_orphan" {
		t.Fatalf("UnattachedReplyActionsFor = %+v, want only act_orphan", got)
	}
}

func TestReplyActionPillLooks(t *testing.T) {
	thread := protocol.ReplyAction{ID: "a", Label: "Go", Target: protocol.ReplyActionTargetThread}
	sub := protocol.ReplyAction{ID: "b", Label: "Go", Target: protocol.ReplyActionTargetSubagent}
	for _, c := range []struct {
		a     protocol.ReplyAction
		phase state.ReplyActionPhase
		tone  theme.Tone
		glyph theme.ActionGlyph
	}{
		{thread, state.ReplyActionReady, theme.ToneInfo, theme.ActionGlyphPlay},
		{sub, state.ReplyActionReady, theme.ToneAccent, theme.ActionGlyphSubagent},
		{thread, state.ReplyActionPressing, theme.ToneNeutral, theme.ActionGlyphSpinner},
		{thread, state.ReplyActionRunning, theme.ToneInfo, theme.ActionGlyphSpinner},
		{sub, state.ReplyActionRunning, theme.ToneAccent, theme.ActionGlyphSpinner},
		{sub, state.ReplyActionDone, theme.ToneSuccess, theme.ActionGlyphCheck},
		{thread, state.ReplyActionWaiting, theme.ToneWarning, theme.ActionGlyphDot},
		{thread, state.ReplyActionFailed, theme.ToneDanger, theme.ActionGlyphAlert},
		{sub, state.ReplyActionErrored, theme.ToneDanger, theme.ActionGlyphAlert},
	} {
		got := state.ReplyActionPill(c.a, c.phase)
		if got.Tone != c.tone || got.Glyph != c.glyph || got.Disabled != (c.phase == state.ReplyActionPressing) || got.Label != "Go" {
			t.Errorf("%s phase %d = %+v, want tone %d glyph %d", c.a.Target, c.phase, got, c.tone, c.glyph)
		}
	}
}

// The note that a restart cut the run off is no reply of the run: its buttons go
// to the end of the chat instead.
func TestReplyActionIsNotAtTheNoteOfARestart(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveMessages["thr"] = []protocol.Message{{ID: protocol.CutOffNote + "r1", ThreadID: "thr", RunID: "r1", Role: protocol.RoleAssistant, Status: "aborted"}}
	a := replyAction("act", protocol.ReplyActionStateReady, "", time.Now())
	a.MessageID, a.RunID = "", "r1"
	st.ApplyReplyActionDelta(a)
	if acts := st.MessagesFor("thr")[0].Actions; len(acts) != 0 || len(st.UnattachedReplyActionsFor("thr")) != 1 {
		t.Errorf("the note has %+v", acts)
	}
}
