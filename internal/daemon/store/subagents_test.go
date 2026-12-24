package store

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func TestSubagentV14AdoptsRegularTreesOnly(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	create := func(kind protocol.ThreadKind, parent, captain string) protocol.Thread {
		t.Helper()
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: kind, ParentThreadID: parent, CaptainID: captain, PermissionMode: protocol.PermissionAutoEdit})
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	root := create(protocol.ThreadKindThread, "", "")
	a := create(protocol.ThreadKindSubagent, root.ID, "")
	b := create(protocol.ThreadKindSubagent, a.ID, "")
	side := create(protocol.ThreadKindSideThread, root.ID, "")
	captain := create(protocol.ThreadKindCaptain, "", "")
	crew := create(protocol.ThreadKindSubagent, captain.ID, captain.ID)
	if _, err := st.WriteTx(ctx, []sqlite.Statement{
		{SQL: "DROP TABLE subagent_peers"}, {SQL: "DROP TABLE subagent_publications"}, {SQL: "DROP TABLE subagent_states"},
		{SQL: "ALTER TABLE threads DROP COLUMN subagent_last_index"},
		{SQL: "ALTER TABLE threads DROP COLUMN subagent_report_turns"}, {SQL: "DELETE FROM schema_migrations WHERE version=15"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for id, path := range map[string]string{a.ID: "1", b.ID: "1.1"} {
		child, err := st.GetThread(ctx, id)
		if err != nil || child.Subagent == nil || child.Subagent.Path != path || child.Subagent.Status != protocol.SubagentStatusIdle || child.PermissionMode != protocol.PermissionPlan {
			t.Fatalf("legacy child %+v %v", child, err)
		}
	}
	if c, err := st.GetThread(ctx, crew.ID); err != nil || c.Subagent != nil || c.PermissionMode != crew.PermissionMode {
		t.Fatalf("Crew changed: %+v %v", c, err)
	}
	for _, want := range []string{"1.2", "1.3"} {
		next, err := st.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: a.ID, InitialPrompt: "inspect"})
		if err != nil || next.Subagent == nil || next.Subagent.Path != want {
			t.Fatalf("allocated %+v, want path %s: %v", next, want, err)
		}
		if err := st.DeleteThread(ctx, next.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SetThreadArchived(ctx, root.ID, true); err != nil {
		t.Fatal(err)
	}
	if c, err := st.GetThread(ctx, b.ID); err != nil || !c.Archived {
		t.Fatalf("descendant not archived: %+v %v", c, err)
	}
	if err := st.DeleteThread(ctx, root.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetThread(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("descendant survived deletion: %v", err)
	}
	if s, err := st.GetThread(ctx, side.ID); err != nil || s.Archived {
		t.Fatalf("side thread affected: %+v %v", s, err)
	}
}

func TestSubagentFollowUpHoldTreeAndPeerDeactivation(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	start := func(parentID string) (protocol.Thread, protocol.Run) {
		t.Helper()
		draft, err := st.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: parentID, InitialPrompt: "work"})
		if err != nil {
			t.Fatal(err)
		}
		run, err := st.CreateRun(ctx, protocol.Run{ThreadID: draft.ID, ProviderID: "mock", ModelID: "mock", Status: protocol.RunStatusRunning, StartedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		stmts := append(SubagentStartProjections(draft, SubagentState{Placement: protocol.SubagentPlacementShared, SharedWorkspaceThreadID: parentID}, now),
			sqlite.Statement{SQL: `UPDATE threads SET status='working',active_run_id=? WHERE id=?`, Args: []any{run.ID, draft.ID}})
		if _, err := st.WriteTx(ctx, stmts); err != nil {
			t.Fatal(err)
		}
		th, err := st.GetThread(ctx, draft.ID)
		if err != nil {
			t.Fatal(err)
		}
		return th, run
	}

	root, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "root"})
	if err != nil {
		t.Fatal(err)
	}
	a, runA := start(root.ID)
	b, runB := start(a.ID)
	c, runC := start(b.ID)

	// Hold c's completion for a steer follow-up: both b (direct parent) and a (grandparent) must see c as busy.
	if err := st.UpdateRunStatusHoldSubagentReport(ctx, runC.ID, protocol.RunStatusCompleted, "", "", nil, &now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRunStatus(ctx, runB.ID, protocol.RunStatusCompleted, "", "", nil, &now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRunStatus(ctx, runA.ID, protocol.RunStatusCompleted, "", "", nil, &now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		th, err := st.GetThread(ctx, id)
		if err != nil || th.Subagent.Status != protocol.SubagentStatusWaiting || th.Subagent.ReportAt != nil {
			t.Fatalf("ancestor %s should defer while descendant holds follow-up: %+v %v", id, th.Subagent, err)
		}
	}
	// Stopping a descendant must not release a held follow-up report.
	if err := st.ReleaseSubagentReport(ctx, c.ID, "stopped-child-run"); err != nil {
		t.Fatal(err)
	}
	if cs, err := st.GetSubagentState(ctx, c.ID); err != nil || !cs.FollowUpHeld || cs.ReportAt != nil {
		t.Fatalf("held follow-up released prematurely: %+v %v", cs, err)
	}
	// Reopen atomically restores working/active_run_id while clearing followup_held.
	if err := st.ReopenRunForFollowUp(ctx, runC.ID, "sess-1"); err != nil {
		t.Fatal(err)
	}
	cth, err := st.GetThread(ctx, c.ID)
	cs, err2 := st.GetSubagentState(ctx, c.ID)
	if err != nil || err2 != nil || cth.Status != protocol.ThreadStatusWorking || cth.ActiveRunID != runC.ID || cs.FollowUpHeld {
		t.Fatalf("reopen not atomic: thread=%+v state=%+v errs=%v,%v", cth, cs, err, err2)
	}

	// Hydrating against a stale caller Thread struct still reads runtime status atomically with followup_held (S22).
	stale := protocol.Thread{ID: c.ID, Status: protocol.ThreadStatusIdle}
	if err := st.withReader(ctx, func(reader *sqlite.DB) error { return hydrateSubagent(ctx, reader, &stale) }); err != nil {
		t.Fatal(err)
	}
	if stale.Status != protocol.ThreadStatusWorking || stale.ActiveRunID != runC.ID || stale.Subagent.Status != protocol.SubagentStatusWorking {
		t.Fatalf("stale hydration lost active reopen: %+v %+v", stale, stale.Subagent)
	}

	// SyncPeerSubagent mirrors FollowUpHeld without RecoverSubagentReports turning it into a local report (S21),
	// and reports deactivation when an active peer returns an unchanged terminal snapshot (S19).
	peerDraft, err := st.CreateOutboundDraft(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, ParentThreadID: root.ID, HostID: "h1", InitialPrompt: "peer"}, "")
	if err != nil {
		t.Fatal(err)
	}
	snap := peerDraft
	snap.Status = protocol.ThreadStatusIdle
	snap.Subagent.Status = protocol.SubagentStatusWorking
	if deactivated, err := st.SyncPeerSubagent(ctx, snap, SubagentState{StartedAt: &now, FollowUpHeld: true}, ""); err != nil || deactivated {
		t.Fatalf("SyncPeerSubagent hold=(%v,%v), want (false,nil)", deactivated, err)
	}
	wakeParents, err := st.RecoverSubagentReports(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range wakeParents {
		if pid == root.ID {
			t.Fatalf("RecoverSubagentReports converted mirrored peer hold into local wake: %v", wakeParents)
		}
	}
	if ps, err := st.GetSubagentState(ctx, peerDraft.ID); err != nil || !ps.FollowUpHeld || ps.ReportAt != nil || ps.DeferredReportAt != nil {
		t.Fatalf("RecoverSubagentReports mutated mirrored peer hold: %+v %v", ps, err)
	}
	snap.Subagent.Status = protocol.SubagentStatusDone
	deactivated, err := st.SyncPeerSubagent(ctx, snap, SubagentState{StartedAt: &now, RestState: protocol.SubagentStatusDone}, "")
	if err != nil || !deactivated {
		t.Fatalf("SyncPeerSubagent deactivated=(%v,%v), want (true,nil)", deactivated, err)
	}
}
