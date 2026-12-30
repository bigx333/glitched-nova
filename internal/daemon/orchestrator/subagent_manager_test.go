package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Leave workers off so each terminal event and each delivery boundary is
// deterministic, including the interval between commit and dispatch.
func subagentFixture(t *testing.T) (*Engine, protocol.Thread) {
	t.Helper()
	st := openTestStore(t)
	e, err := NewEngine(Config{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	e.EnableCaptainReactor().SetCoalesceWindow(time.Hour)
	root, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "root", WorktreePath: t.TempDir(), PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	return e, root
}

func sharedChild(t *testing.T, e *Engine, parent string) protocol.SubagentResult {
	t.Helper()
	d, err := e.DraftSubagent(t.Context(), protocol.SubagentDraftParams{ParentThreadID: parent, Prompt: "inspect", Title: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.StartSubagent(t.Context(), protocol.SubagentStartParams{ParentThreadID: parent, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementShared})
	if err != nil {
		t.Fatal(err)
	}
	if res.Thread.Subagent == nil || res.Thread.Subagent.Status != protocol.SubagentStatusWorking || res.Thread.Subagent.Prompt != "" || res.Thread.PermissionMode != protocol.PermissionPlan {
		t.Fatalf("started: %+v", res.Thread)
	}
	return res
}

func settleSubagent(t *testing.T, e *Engine, child protocol.SubagentResult, status protocol.RunStatus) {
	t.Helper()
	now := time.Now()
	reason := ""
	if status == protocol.RunStatusFailed {
		reason = "failed for test"
	}
	if err := e.store.UpdateRunStatus(t.Context(), child.RunID, status, "", reason, nil, &now); err != nil {
		t.Fatal(err)
	}
	e.notifyThreadRunEnd(child.Thread.ID, child.RunID, status, reason)
}

func TestSubagentDeferralStopAndRelease(t *testing.T) {
	ctx := t.Context()
	e, root := subagentFixture(t)
	a := sharedChild(t, e, root.ID)
	b := sharedChild(t, e, a.Thread.ID)
	c := sharedChild(t, e, b.Thread.ID)
	if c.Thread.WorktreePath != root.WorktreePath || c.Thread.Subagent.Path != "1.1.1" {
		t.Fatal("nested shared placement")
	}
	if _, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: c.Thread.ID, Prompt: "too deep"}); err == nil {
		t.Fatal("depth limit")
	}
	if _, err := e.MessageSubagent(ctx, protocol.SubagentMessageParams{ParentThreadID: root.ID, Ref: c.Thread.ID, Text: "busy"}); err == nil {
		t.Fatal("working subagent accepted a message")
	}
	settleSubagent(t, e, a, protocol.RunStatusCompleted)
	settleSubagent(t, e, b, protocol.RunStatusCompleted)
	for _, id := range []string{a.Thread.ID, b.Thread.ID} {
		th, _ := e.store.GetThread(ctx, id)
		if th.Subagent.Status != protocol.SubagentStatusWaiting || th.Subagent.ReportAt != nil {
			t.Fatalf("expected waiting: %+v", th.Subagent)
		}
	}
	if _, err := e.StopSubagents(ctx, protocol.SubagentStopParams{ParentThreadID: root.ID, Ref: "Subagent 1.1.1"}); err != nil {
		t.Fatal(err)
	}
	s, _ := e.store.GetSubagentState(ctx, b.Thread.ID)
	if s.ReportAt == nil || s.DeferredReportAt != nil || s.ReportRunID != b.RunID || s.ReportReleasedByRunID != c.RunID {
		t.Fatalf("unreleased: %+v", s)
	}
	s, _ = e.store.GetSubagentState(ctx, a.Thread.ID)
	if s.ReportAt != nil || s.DeferredReportAt == nil {
		t.Fatalf("skipped unread child: %+v", s)
	}
	s, _ = e.store.GetSubagentState(ctx, c.Thread.ID)
	if s.ReportAt != nil || s.RestState != protocol.SubagentStatusIdle {
		t.Fatalf("stopped child: %+v", s)
	}
	e.deliverSubagentReports(ctx, a.Thread.ID)
	th, _ := e.store.GetThread(ctx, a.Thread.ID)
	if th.ActiveRunID == "" {
		t.Fatal("parent not woken")
	}
	settleSubagent(t, e, protocol.SubagentResult{Thread: th, RunID: th.ActiveRunID}, protocol.RunStatusCompleted)
	s, _ = e.store.GetSubagentState(ctx, th.ID)
	if s.ReportRunID != th.ActiveRunID || s.ReportAt == nil || s.DeferredReportAt != nil {
		t.Fatalf("expected new parent report: %+v", s)
	}
}

func reportTurns(t *testing.T, st *store.Store, id string) int64 {
	t.Helper()
	r, err := st.ReadQuery(t.Context(), "SELECT subagent_report_turns FROM threads WHERE id=?", id)
	if err != nil {
		t.Fatal(err)
	}
	return r.Values[0][0].(int64)
}

func TestSubagentAtomicBatchRollbackBudgetAndRecovery(t *testing.T) {
	ctx := t.Context()
	e, root := subagentFixture(t)
	a := sharedChild(t, e, root.ID)
	b := sharedChild(t, e, root.ID)
	settleSubagent(t, e, a, protocol.RunStatusCompleted)
	settleSubagent(t, e, b, protocol.RunStatusFailed)
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER fail_wake BEFORE INSERT ON turn_items BEGIN SELECT RAISE(ABORT,'test rollback'); END`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DeliverAgentNotification(ctx, AgentNotificationParams{TargetThreadID: root.ID, subagentWake: true}); err == nil {
		t.Fatal("missing delivery error")
	}
	pending, err := e.store.PendingSubagentReports(ctx, root.ID)
	if err != nil || len(pending) != 2 || reportTurns(t, e.store, root.ID) != 0 {
		t.Fatalf("rollback: %+v %v", pending, err)
	}
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{SQL: "DROP TRIGGER fail_wake"}, {SQL: "UPDATE threads SET subagent_report_turns=30 WHERE id=?", Args: []any{root.ID}}}); err != nil {
		t.Fatal(err)
	}
	e.deliverSubagentReports(ctx, root.ID)
	if items, _ := e.store.ListTurnItems(ctx, root.ID, ""); len(items) != 0 {
		t.Fatal("budget ignored")
	}
	sent, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: root.ID, Text: "continue"})
	if err != nil || reportTurns(t, e.store, root.ID) != 0 {
		t.Fatalf("reset: %v", err)
	}
	e.deliverSubagentReports(ctx, root.ID)
	if items, _ := e.store.ListTurnItems(ctx, root.ID, ""); len(items) != 0 {
		t.Fatal("interrupted busy root")
	}
	settleSubagent(t, e, protocol.SubagentResult{Thread: root, RunID: sent.Run.ID}, protocol.RunStatusCompleted)
	if _, err = e.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := e.store.ListTurnItems(ctx, root.ID, "")
	if err != nil || len(items) != 1 || items[0].Kind != protocol.TurnItemKindNotification || !strings.Contains(items[0].InputSummary, "failed for test") || !strings.Contains(items[0].InputSummary, "Subagent 1") {
		t.Fatalf("bad card: %+v %v", items, err)
	}
	msgs, _ := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: root.ID})
	pending, _ = e.store.PendingSubagentReports(ctx, root.ID)
	if len(msgs.Messages) != 1 || len(pending) != 0 || reportTurns(t, e.store, root.ID) != 1 {
		t.Fatal("expected one coalesced wake without an extra user message")
	}
	if _, err := e.store.WriteTx(ctx, []sqlite.Statement{{SQL: "UPDATE threads SET subagent_report_turns=30 WHERE id=?", Args: []any{a.Thread.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.MessageSubagent(ctx, protocol.SubagentMessageParams{ParentThreadID: root.ID, Ref: "1", Text: "continue"}); err != nil || reportTurns(t, e.store, a.Thread.ID) != 0 {
		t.Fatalf("message reset: %v", err)
	}
}

func TestSubagentOwnershipAndMonotonicPaths(t *testing.T) {
	e, root := subagentFixture(t)
	ctx := t.Context()
	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindCaptain, protocol.ThreadKindAutomation, protocol.ThreadKindSideThread} {
		parent, err := e.store.CreateThread(ctx, protocol.ThreadCreateParams{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Prompt: "denied"}); err == nil {
			t.Fatal(kind)
		}
	}
	a := sharedChild(t, e, root.ID)
	b := sharedChild(t, e, root.ID)
	if _, err := e.ResolveSubagent(ctx, a.Thread.ID, b.Thread.ID); err == nil {
		t.Fatal("sibling access")
	}
	for i := 2; i < protocol.MaxSubagentsPerThread; i++ {
		if _, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "task"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "extra"}); err == nil {
		t.Fatal("capacity")
	}
	if _, err := e.store.SetThreadArchived(ctx, a.Thread.ID, true); err != nil {
		t.Fatal(err)
	}
	d, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: root.ID, Prompt: "new"})
	if err != nil || d.Thread.Subagent.Path != "13" {
		t.Fatalf("monotonic allocation: %+v %v", d, err)
	}
	if _, err := e.ResolveSubagent(ctx, root.ID, "1"); err == nil {
		t.Fatal("archived child resolved")
	}
	if _, err := e.StopSubagents(ctx, protocol.SubagentStopParams{ParentThreadID: root.ID, Refs: []string{"2", "garbage"}}); err == nil {
		t.Fatal("invalid stop selection")
	}
	th, _ := e.store.GetThread(ctx, b.Thread.ID)
	if th.ActiveRunID != b.RunID {
		t.Fatal("partial stop")
	}
}

func TestSubagentStopParentKeepsChildAndIgnoresLateCompletion(t *testing.T) {
	ctx := t.Context()
	e, root := subagentFixture(t)
	parent := sharedChild(t, e, root.ID)
	child := sharedChild(t, e, parent.Thread.ID)
	if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: parent.Thread.ID}); err != nil {
		t.Fatal(err)
	}
	settleSubagent(t, e, parent, protocol.RunStatusCompleted)
	active, err := e.store.GetThread(ctx, child.Thread.ID)
	if err != nil || active.ActiveRunID != child.RunID || active.Subagent.Status != protocol.SubagentStatusWorking {
		t.Fatalf("child affected by parent stop: %+v %v", active, err)
	}
	if _, err := e.StopSubagents(ctx, protocol.SubagentStopParams{ParentThreadID: root.ID, All: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{parent.Thread.ID, child.Thread.ID} {
		state, err := e.store.GetSubagentState(ctx, id)
		if err != nil || state.RestState != protocol.SubagentStatusIdle || state.DeferredReportAt != nil || state.ReportAt != nil {
			t.Fatalf("unexpected report after stop: %+v %v", state, err)
		}
	}
}

func TestSubagentRolePrompt(t *testing.T) {
	th := protocol.Thread{ID: "thr_s1", Kind: protocol.ThreadKindSubagent, Subagent: &protocol.SubagentSummary{Path: "2.3", Placement: protocol.SubagentPlacementShared}}
	got := formatSubagentRolePrompt(th)
	for _, want := range []string{"## Subagent Role", "Subagent 2.3", "read-only", "may delegate", "Do not call `clarify_questions`"} {
		if !strings.Contains(got, want) {
			t.Fatalf("shared subagent prompt missing %q:\n%s", want, got)
		}
	}
	baseDepth2 := formatNovaBasePrompt(th)
	if !strings.Contains(baseDepth2, "**Subagents:**") {
		t.Fatalf("depth-2 subagent base prompt should include Subagents guidance:\n%s", baseDepth2)
	}
	if strings.Contains(baseDepth2, "ALWAYS call `clarify_questions`") || strings.Contains(baseDepth2, "**Reply Actions:**") {
		t.Fatalf("subagent base prompt must not instruct direct user clarify_questions/reply_actions:\n%s", baseDepth2)
	}

	th.Subagent.Placement, th.Subagent.Path = protocol.SubagentPlacementFresh, "2.3.1"
	got = formatSubagentRolePrompt(th)
	for _, want := range []string{"Subagent 2.3.1", "uncommitted", "subagent_diff", "Do not spawn"} {
		if !strings.Contains(got, want) {
			t.Fatalf("depth-3 fresh subagent prompt missing %q:\n%s", want, got)
		}
	}
	baseDepth3 := formatNovaBasePrompt(th)
	if strings.Contains(baseDepth3, "**Subagents:**") || strings.Contains(baseDepth3, "subagent_create") {
		t.Fatalf("depth-3 subagent base prompt must omit subagent spawning instructions:\n%s", baseDepth3)
	}

	normalBase := formatNovaBasePrompt(protocol.Thread{ID: "thr_root", Kind: protocol.ThreadKindThread})
	for _, want := range []string{"**Subagents:**", "`subagent_draft`", "`subagent_start`", "`stack_on`", "Never poll or `wait` on subagents", "subagent_draft` or `subagent_create"} {
		if !strings.Contains(normalBase, want) {
			t.Fatalf("normal thread base prompt missing %q:\n%s", want, normalBase)
		}
	}

	capBase := formatNovaBasePrompt(protocol.Thread{ID: "thr_cap", Kind: protocol.ThreadKindCaptain})
	if strings.Contains(capBase, "**Subagents:**") || strings.Contains(capBase, "subagent_create") {
		t.Fatalf("captain base prompt leaked subagent spawning:\n%s", capBase)
	}
	if !strings.Contains(capBase, "crew_spawn") {
		t.Fatalf("captain base prompt missing crew_spawn host_id hint:\n%s", capBase)
	}

	crewBase := formatNovaBasePrompt(protocol.Thread{ID: "thr_crew", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap"})
	if strings.Contains(crewBase, "**Subagents:**") || strings.Contains(crewBase, "subagent_create") {
		t.Fatalf("crew base prompt leaked subagent spawning:\n%s", crewBase)
	}
	if !strings.Contains(crewBase, "cannot call `request_credentials` directly") {
		t.Fatalf("crew base prompt should note credential escalation:\n%s", crewBase)
	}
}

func TestSubagentBusyInputQueuesAndStopTeardownDoesNotRestart(t *testing.T) {
	ctx := t.Context()
	noAck := false
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"Initial reply."},
		WaitUntilStopped: true,
		AckSteers:        &noAck,
	})
	st := openTestStore(t)
	e, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.followUpWindow = time.Minute
	e.EnableCaptainReactor().SetCoalesceWindow(time.Hour)
	e.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })

	root, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "root", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	parent := sharedChild(t, e, root.ID)
	d, err := e.DraftSubagent(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.Thread.ID, Title: "Child", Prompt: "inspect", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.StartSubagent(ctx, protocol.SubagentStartParams{ParentThreadID: parent.Thread.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementShared})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return streamedText(e, child.Thread.ID) == "Initial reply." }, "child did not stream")
	as := sessionFor(t, e, child.Thread.ID)

	// Busy managed subagents queue messages/notifications instead of steering in-flight.
	res, err := e.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: child.Thread.ID, Text: "adjust"})
	if err != nil || res.Queued == nil || res.Queued.Text != "adjust" {
		t.Fatalf("busy subagent steer should queue: res=%+v err=%v", res, err)
	}
	if _, err := e.DeliverAgentNotification(ctx, AgentNotificationParams{TargetThreadID: child.Thread.ID, Summary: "note", WakePrompt: "note", Delivery: "steer"}); err != nil {
		t.Fatalf("busy subagent steer notification: %v", err)
	}
	if pending := as.ctrl.PendingSteers(); len(pending) != 0 {
		t.Fatalf("managed subagent accepted in-flight steer: %+v", pending)
	}

	// Parent completes while child is working -> parent defers.
	settleSubagent(t, e, parent, protocol.RunStatusCompleted)
	ps, _ := st.GetSubagentState(ctx, parent.Thread.ID)
	if ps.DeferredReportAt == nil || ps.ReportAt != nil {
		t.Fatalf("parent did not defer while child was working: %+v", ps)
	}

	// StopThread with Teardown=true terminates child cleanly without starting a second run,
	// leaves queued items preserved in queued_messages, and releases parent's deferred report.
	if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: child.Thread.ID, Teardown: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-as.pumpDone:
	case <-time.After(3 * time.Second):
		t.Fatal("child session pump did not exit after teardown")
	}
	cs, _ := st.GetSubagentState(ctx, child.Thread.ID)
	if cs.ReportAt != nil || cs.DeferredReportAt != nil || cs.RestState != protocol.SubagentStatusIdle {
		t.Fatalf("stopped child produced report: %+v", cs)
	}
	if runs, err := st.ListRuns(ctx, child.Thread.ID); err != nil || len(runs) != 1 {
		t.Fatalf("teardown started extra run after stop: runs=%+v err=%v", runs, err)
	}
	if queued, err := st.ListQueuedMessages(ctx, child.Thread.ID); err != nil || len(queued) != 2 || queued[0].Text != "adjust" {
		t.Fatalf("queued items not preserved on stop: %+v err=%v", queued, err)
	}
	if pending, _ := st.PendingSubagentReports(ctx, parent.Thread.ID); len(pending) != 0 {
		t.Fatalf("stopped child woke parent: %+v", pending)
	}
	ps, _ = st.GetSubagentState(ctx, parent.Thread.ID)
	if ps.ReportAt == nil || ps.DeferredReportAt != nil {
		t.Fatalf("parent deferred report not released after child stop: %+v", ps)
	}

	// Crew threads retain in-flight steering and completed run-end notifications on StopThread.
	capTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Cap", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	crewTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, ParentThreadID: capTh.ID, CaptainID: capTh.ID, Title: "Crew", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	var crewEndStatus protocol.RunStatus
	e.AddOnThreadRunEnd(func(tid, _ string, st protocol.RunStatus, _ string) {
		if tid == crewTh.ID {
			crewEndStatus = st
		}
	})
	if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: crewTh.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return streamedText(e, crewTh.ID) == "Initial reply." }, "crew did not stream")
	crewAS := sessionFor(t, e, crewTh.ID)
	steerAndAwaitWrite(t, ctx, e, crewAS, crewTh.ID, "extra")
	e.handleProviderEvent(ctx, crewAS, turnEndEvent(nil))
	if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: crewTh.ID}); err != nil {
		t.Fatal(err)
	}
	if crewEndStatus != protocol.RunStatusCompleted {
		t.Fatalf("crew run-end status = %q, want completed", crewEndStatus)
	}
}

func TestSubagentStopRaceAndSendNowWhileStarting(t *testing.T) {
	ctx := t.Context()
	// S29/S34: a clean completion paused after persisting `completed`, followed by StopThread
	// before draining, must leave the queued message untouched (exercising the stop-epoch gate).
	e, root := subagentFixture(t)
	child := sharedChild(t, e, root.ID)
	queuedRes, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: child.Thread.ID, Text: "after stop"})
	if err != nil || queuedRes.Queued == nil {
		t.Fatalf("queue busy subagent: %+v %v", queuedRes, err)
	}
	runEpoch := e.threadStopEpoch(child.Thread.ID)
	settleSubagent(t, e, child, protocol.RunStatusCompleted)
	if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: child.Thread.ID, Teardown: true}); err != nil {
		t.Fatal(err)
	}
	drainDone := make(chan bool, 1)
	e.drainNextQueued(child.Thread.ID, child.Thread.ProjectID, child.RunID, runEpoch, true, func(drained bool) {
		drainDone <- drained
	})
	if drained := <-drainDone; drained {
		t.Fatal("clean completion paused before StopThread still drained queued subagent input")
	}
	if runs, err := e.store.ListRuns(ctx, child.Thread.ID); err != nil || len(runs) != 1 || runs[0].Status != protocol.RunStatusCompleted {
		t.Fatalf("unexpected runs after stop race: %+v %v", runs, err)
	}
	if queued, err := e.store.ListQueuedMessages(ctx, child.Thread.ID); err != nil || len(queued) != 1 || queued[0].Text != "after stop" {
		t.Fatalf("queued message lost after stop race: %+v %v", queued, err)
	}

	// S32/S36: after Stop leaves a session alive, a new provider-started turn captures the post-stop
	// epoch and drains input queued behind it through normal turn settlement.
	as := &activeSession{threadID: child.Thread.ID, managedSubagent: true, runStopEpoch: runEpoch}
	as.mu.Lock()
	e.armProviderTurnLocked(as, time.Now())
	as.mu.Unlock()
	e.settleTurnTerminal(ctx, as, "settled", "", nil)
	waitUntil(t, 3*time.Second, func() bool {
		runs, err := e.store.ListRuns(ctx, child.Thread.ID)
		return err == nil && len(runs) == 2
	}, "post-stop provider-started turn did not drain queued input")

	// S30/S33/S35: Send now while a managed subagent run is still starting marks the old run interrupted,
	// and a late startup failure for the superseded run aborts any streaming placeholder without failing it.
	cold := sharedChild(t, e, root.ID)
	placeholder, err := e.store.CreateMessage(ctx, protocol.Message{
		ID:       "msg-streaming-placeholder",
		ThreadID: cold.Thread.ID,
		RunID:    cold.RunID,
		Role:     protocol.RoleAssistant,
		Status:   "streaming",
	})
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: cold.Thread.ID, Text: "replace starting"})
	if err != nil || q.Queued == nil {
		t.Fatalf("queue cold-starting subagent: %+v %v", q, err)
	}
	replaced, err := e.QueueSendNow(ctx, "", cold.Thread.ID, q.Queued.ID)
	if err != nil || replaced.Run == nil || replaced.Run.ID == cold.RunID {
		t.Fatalf("QueueSendNow: %+v %v", replaced, err)
	}
	oldRun, err := e.store.GetRun(ctx, cold.RunID)
	if err != nil || oldRun.Status != protocol.RunStatusInterrupted {
		t.Fatalf("superseded starting run = (%+v, %v), want interrupted", oldRun, err)
	}
	newRun, err := e.store.GetRun(ctx, replaced.Run.ID)
	if err != nil || newRun.Status != protocol.RunStatusStarting {
		t.Fatalf("replacement run = (%+v, %v), want starting", newRun, err)
	}
	e.failRunImmediately(ctx, cold.Thread, cold.RunID, placeholder.ID, "late provider start failure")
	if oldRunAfter, err := e.store.GetRun(ctx, cold.RunID); err != nil || oldRunAfter.Status != protocol.RunStatusInterrupted {
		t.Fatalf("late startup failure mutated superseded run: %+v %v", oldRunAfter, err)
	}
	gotPlaceholder, err := e.store.GetMessage(ctx, placeholder.ID)
	if err != nil || gotPlaceholder.Status != "aborted" {
		t.Fatalf("superseded streaming placeholder = (%+v, %v), want status aborted", gotPlaceholder, err)
	}
	msgs, err := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: cold.Thread.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs.Messages {
		if m.RunID == cold.RunID && m.Role == protocol.RoleAssistant && m.Status == "error" {
			t.Fatalf("late startup failure added error assistant message for superseded run: %+v", m)
		}
	}
}

// The answer of a subagent's machine may arrive while the subagent is deleted.
// What it changed is recorded no more, but the news of the deletion is.
func TestLateNewsOfADeletedPeerSubagentIsNotRecorded(t *testing.T) {
	ctx, st := t.Context(), openTestStore(t)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	parent, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: parent.ID, Title: "Child", HostID: "sandbox-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteThread(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	scopes := protocol.HintScopes{ThreadID: child.ID, HostID: "sandbox-1"}
	if seq := eng.EmitHint(ctx, protocol.TableThreads, protocol.HintDelete, child.ID, scopes); seq == 0 {
		t.Error("the deletion is not recorded")
	}
	before, err := st.EventSink().HighWaterSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eng.PeerSubagentChanged(ctx, child, "", false)
	late, _, err := st.EventSink().ListEventsAfter(ctx, child.ID, before, 10, 1<<20)
	if err != nil || len(late) != 0 {
		t.Errorf("recorded after the deletion: %+v, %v", late, err)
	}
	scopes.HostID = "sandbox-2" // A fork of the sandbox still has it.
	if seq := eng.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, child.ID, scopes); seq == 0 {
		t.Error("the copy on another machine is not recorded")
	}
}
