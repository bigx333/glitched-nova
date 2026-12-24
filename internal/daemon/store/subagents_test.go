package store

import (
	"errors"
	"testing"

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
