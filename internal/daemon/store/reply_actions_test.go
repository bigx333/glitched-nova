package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func replyActionInputs(labels ...string) []protocol.ReplyActionInput {
	out := make([]protocol.ReplyActionInput, len(labels))
	for i, l := range labels {
		out[i] = protocol.ReplyActionInput{Label: l, Prompt: "do " + l, Target: protocol.ReplyActionTargetThread}
	}
	return out
}

func newReplyActionThread(t *testing.T, s *Store) protocol.Thread {
	t.Helper()
	thr, err := s.CreateThread(context.Background(), protocol.ThreadCreateParams{Title: "reply actions"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	return thr
}

func TestReplyActionsMigrationUpgradesV9Database(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	thr := newReplyActionThread(t, s)
	// Roll the database back to schema 9.
	if _, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DROP TABLE github_issue_sync`},
		{SQL: `DROP TABLE github_issue_links`},
		{SQL: `DROP TABLE github_comment_links`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN reason`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN once_only`},
		{SQL: `ALTER TABLE deleted_machines DROP COLUMN confirmed`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN raw_input`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN files_json`},
		{SQL: `ALTER TABLE queued_messages DROP COLUMN settings_json`},
		{SQL: `ALTER TABLE issues DROP COLUMN remote_captain_id`},
		{SQL: `ALTER TABLE issues DROP COLUMN from_host_id`},
		{SQL: `DROP TABLE issue_takeovers`},
		{SQL: `DROP TABLE issue_outbox`},
		{SQL: `DROP TABLE crew_links`},
		{SQL: `DROP TABLE crew_inbox`},
		{SQL: `DROP TABLE crew_captains`},
		{SQL: `DROP TABLE crew_outbox`},
		{SQL: `DROP TABLE waiting_messages`},
		{SQL: `DROP TABLE access_choices`},
		{SQL: `DROP TABLE thread_reads`},
		{SQL: `ALTER TABLE threads DROP COLUMN answered_at`},
		{SQL: `DROP TABLE remote_captains`},
		{SQL: `DROP INDEX idx_runtime_requests_answer`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN answer_state`},
		{SQL: `ALTER TABLE runtime_requests DROP COLUMN answer_via`},
		{SQL: `DROP TABLE subagent_peers`},
		{SQL: `DROP TABLE subagent_publications`},
		{SQL: `DROP TABLE subagent_states`},
		{SQL: `ALTER TABLE queued_messages DROP COLUMN edit_id`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN edit_due`}, {SQL: `ALTER TABLE turn_items DROP COLUMN parent_item_id`}, {SQL: `ALTER TABLE turn_items DROP COLUMN thought_at`}, {SQL: `ALTER TABLE turn_items DROP COLUMN text_at`}, {SQL: `ALTER TABLE messages DROP COLUMN thoughts_json`}, {SQL: `ALTER TABLE turn_items DROP COLUMN input_json`}, {SQL: `DROP INDEX idx_runs_limit`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_login`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_resets_at`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_choice`}, {SQL: `ALTER TABLE runs DROP COLUMN instructions_told`}, {SQL: `ALTER TABLE runs DROP COLUMN continues`}, {SQL: `ALTER TABLE runs DROP COLUMN started_by`},
		{SQL: `ALTER TABLE runs DROP COLUMN answer`},
		{SQL: `ALTER TABLE queued_messages DROP COLUMN started_by`},
		{SQL: `ALTER TABLE push_outbox DROP COLUMN started_by`},
		{SQL: `ALTER TABLE remote_threads_replica DROP COLUMN active_run_id`},
		{SQL: `ALTER TABLE threads DROP COLUMN subagent_last_index`},
		{SQL: `ALTER TABLE threads DROP COLUMN access_before_plan`},
		{SQL: `ALTER TABLE threads DROP COLUMN subagent_report_turns`},
		{SQL: `DROP TABLE IF EXISTS visual_artifacts`},
		{SQL: `DROP TABLE reply_actions`},
		{SQL: `DELETE FROM schema_migrations WHERE version >= 10`},
	}); err != nil {
		t.Fatalf("rollback to v9: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	if ver, err := s.SchemaVersion(ctx); err != nil || ver < 10 {
		t.Fatalf("SchemaVersion = (%d, %v), want (>= 10, nil)", ver, err)
	}
	rows, err := s.ReadQuery(ctx, `SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'reply_actions' ORDER BY name`)
	if err != nil {
		t.Fatalf("read indexes: %v", err)
	}
	var names []string
	for _, r := range rows.Values {
		if n := asString(r[0]); strings.HasPrefix(n, "idx_") {
			names = append(names, n)
		}
	}
	if strings.Join(names, ",") != "idx_reply_actions_message,idx_reply_actions_thread" {
		t.Fatalf("indexes = %v", names)
	}
	if _, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "", replyActionInputs("a")); err != nil {
		t.Fatalf("CreateReplyActions after upgrade: %v", err)
	}
}

func TestCreateReplyActionsValidatesAndNormalizes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr := newReplyActionThread(t, s)

	created, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "run_1", []protocol.ReplyActionInput{{
		Label: "  Run \n the\ttests  ", Prompt: "\n  run go test  \n", Target: protocol.ReplyActionTargetSubagent,
		ModelID: " claude-opus-5-5 ", Cwd: " /tmp/repo ",
	}})
	if err != nil {
		t.Fatalf("CreateReplyActions: %v", err)
	}
	a := created[0]
	if !strings.HasPrefix(a.ID, "act_") || a.Label != "Run the tests" || a.Prompt != "run go test" ||
		a.ModelID != "claude-opus-5-5" || a.Cwd != "/tmp/repo" || a.State != protocol.ReplyActionStateReady ||
		a.ThreadID != thr.ID || a.MessageID != "msg_1" || a.RunID != "run_1" || a.CreatedAt.IsZero() {
		t.Fatalf("unexpected created action: %+v", a)
	}
	got, err := s.GetReplyAction(ctx, a.ID)
	if err != nil || got.Label != a.Label || !got.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("GetReplyAction = (%+v, %v), want %+v", got, err, a)
	}

	valid := protocol.ReplyActionInput{Label: "ok", Prompt: "ok", Target: protocol.ReplyActionTargetThread}
	with := func(f func(*protocol.ReplyActionInput)) []protocol.ReplyActionInput {
		in := valid
		f(&in)
		return []protocol.ReplyActionInput{in}
	}
	invalid := map[string][]protocol.ReplyActionInput{
		"no actions":     nil,
		"too many":       replyActionInputs("1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13"),
		"blank label":    with(func(in *protocol.ReplyActionInput) { in.Label = " \t " }),
		"long label":     with(func(in *protocol.ReplyActionInput) { in.Label = strings.Repeat("é", 81) }),
		"blank prompt":   with(func(in *protocol.ReplyActionInput) { in.Prompt = "  " }),
		"long prompt":    with(func(in *protocol.ReplyActionInput) { in.Prompt = strings.Repeat("x", 32001) }),
		"bad target":     with(func(in *protocol.ReplyActionInput) { in.Target = "tab" }),
		"missing target": with(func(in *protocol.ReplyActionInput) { in.Target = "" }),
	}
	for name, inputs := range invalid {
		if _, err := s.CreateReplyActions(ctx, thr.ID, "", "", inputs); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	if _, err := s.CreateReplyActions(ctx, thr.ID, "", "", with(func(in *protocol.ReplyActionInput) { in.Label = strings.Repeat("é", 80) })); err != nil {
		t.Errorf("80-rune label rejected: %v", err)
	}
	if _, err := s.CreateReplyActions(ctx, "", "", "", replyActionInputs("a")); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("empty thread: err = %v, want ErrInvalidInput", err)
	}
	if _, err := s.CreateReplyActions(ctx, "thr_missing", "", "", replyActionInputs("a")); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing thread: err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetReplyAction(ctx, "act_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetReplyAction missing: err = %v, want ErrNotFound", err)
	}
}

func TestCreateReplyActionsOrdinalsAndThreadCap(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr := newReplyActionThread(t, s)

	first, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "", replyActionInputs("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "", replyActionInputs("c"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateReplyActions(ctx, thr.ID, "msg_2", "", replyActionInputs("x"))
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Ordinal != 0 || first[1].Ordinal != 1 || second[0].Ordinal != 2 || other[0].Ordinal != 0 {
		t.Fatalf("ordinals = %d,%d,%d,%d; want 0,1,2,0", first[0].Ordinal, first[1].Ordinal, second[0].Ordinal, other[0].Ordinal)
	}

	listed, err := s.ListReplyActions(ctx, thr.ID, "msg_1")
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, a := range listed {
		labels = append(labels, a.Label)
	}
	if strings.Join(labels, ",") != "a,b,c" {
		t.Fatalf("ListReplyActions(msg_1) labels = %v", labels)
	}
	all, err := s.ListReplyActions(ctx, thr.ID, "")
	if err != nil || len(all) != 4 {
		t.Fatalf("ListReplyActions(thread) = (%d, %v), want 4", len(all), err)
	}

	// Fill the thread up to 200, then one more must fail.
	for n := len(all); n < maxReplyActionsPerThread; {
		k := min(maxReplyActionsPerCall, maxReplyActionsPerThread-n)
		in := make([]string, k)
		for i := range in {
			in[i] = "f"
		}
		if _, err := s.CreateReplyActions(ctx, thr.ID, "msg_3", "", replyActionInputs(in...)); err != nil {
			t.Fatalf("filling at %d: %v", n, err)
		}
		n += k
	}
	if _, err := s.CreateReplyActions(ctx, thr.ID, "msg_4", "", replyActionInputs("over")); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("over cap: err = %v, want ErrInvalidInput", err)
	}
}

func TestReplyActionStateMachine(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr := newReplyActionThread(t, s)
	created, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "", replyActionInputs("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := created[0], created[1]
	startedAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// ready -> started
	got, err := s.MarkReplyActionStarted(ctx, a.ID, "thr_child_a", startedAt)
	if err != nil || got.State != protocol.ReplyActionStateStarted || got.StartedThreadID != "thr_child_a" ||
		got.StartedAt == nil || !got.StartedAt.Equal(startedAt) || !got.UpdatedAt.After(a.UpdatedAt) {
		t.Fatalf("ready->started = (%+v, %v)", got, err)
	}
	// A second start keeps the first started thread.
	again, err := s.MarkReplyActionStarted(ctx, a.ID, "thr_child_other", startedAt.Add(time.Hour))
	if err != nil || again.StartedThreadID != "thr_child_a" || !again.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("second start = (%+v, %v), want unchanged %+v", again, err, got)
	}
	// Failing a started action never regresses it.
	failedAfter, err := s.MarkReplyActionFailed(ctx, a.ID, "late failure")
	if err != nil || failedAfter.State != protocol.ReplyActionStateStarted || failedAfter.Error != "" || failedAfter.StartedThreadID != "thr_child_a" {
		t.Fatalf("fail after start = (%+v, %v)", failedAfter, err)
	}

	// ready -> failed (error cut to 300 runes) -> failed -> started (error cleared)
	failed, err := s.MarkReplyActionFailed(ctx, b.ID, "  "+strings.Repeat("é", 400)+"  ")
	if err != nil || failed.State != protocol.ReplyActionStateFailed || len([]rune(failed.Error)) != 300 || !failed.UpdatedAt.After(b.UpdatedAt) {
		t.Fatalf("ready->failed = (%+v, %v)", failed, err)
	}
	refailed, err := s.MarkReplyActionFailed(ctx, b.ID, "second")
	if err != nil || refailed.Error != "second" || !refailed.UpdatedAt.After(failed.UpdatedAt) {
		t.Fatalf("failed->failed = (%+v, %v)", refailed, err)
	}
	started, err := s.MarkReplyActionStarted(ctx, b.ID, "thr_child_b", startedAt)
	if err != nil || started.State != protocol.ReplyActionStateStarted || started.Error != "" || started.StartedThreadID != "thr_child_b" {
		t.Fatalf("failed->started = (%+v, %v)", started, err)
	}
	// Each persisted transition supersedes the snapshot before it.
	if !protocol.ReplyActionSupersedes(started, refailed) || protocol.ReplyActionSupersedes(refailed, started) {
		t.Fatalf("store snapshots are not monotonic")
	}

	if _, err := s.MarkReplyActionStarted(ctx, "act_missing", "thr_x", startedAt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("start missing: err = %v, want ErrNotFound", err)
	}
	if _, err := s.MarkReplyActionFailed(ctx, "act_missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fail missing: err = %v, want ErrNotFound", err)
	}
	if _, err := s.MarkReplyActionStarted(ctx, b.ID, "", startedAt); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("start without thread: err = %v, want ErrInvalidInput", err)
	}
}

func TestListMessagesHydratesReplyActionsAcrossReload(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	thr := newReplyActionThread(t, s)
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	mustMessage := func(id, runID string, role protocol.MessageRole, at time.Time) {
		t.Helper()
		if _, err := s.CreateMessage(ctx, protocol.Message{ID: id, ThreadID: thr.ID, RunID: runID, Role: role, Text: id, CreatedAt: at}); err != nil {
			t.Fatalf("CreateMessage %s: %v", id, err)
		}
	}
	mustMessage("msg_user", "", protocol.RoleUser, base)
	mustMessage("msg_a1", "run_1", protocol.RoleAssistant, base.Add(time.Second))
	mustMessage("msg_a2", "run_1", protocol.RoleAssistant, base.Add(2*time.Second))

	byMessage, err := s.CreateReplyActions(ctx, thr.ID, "msg_a1", "run_1", replyActionInputs("one", "two"))
	if err != nil {
		t.Fatal(err)
	}
	// Reply not flushed under its own ID: falls back to the run's last assistant message.
	byRun, err := s.CreateReplyActions(ctx, thr.ID, "msg_unflushed", "run_1", replyActionInputs("run"))
	if err != nil {
		t.Fatal(err)
	}
	// No match at all: only reachable through MessageListResult.ReplyActions.
	orphan, err := s.CreateReplyActions(ctx, thr.ID, "msg_gone", "run_gone", replyActionInputs("orphan"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkReplyActionStarted(ctx, byMessage[1].ID, "thr_child", base); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	res, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: thr.ID})
	if err != nil {
		t.Fatal(err)
	}
	actionsOf := func(id string) []string {
		for _, m := range res.Messages {
			if m.ID == id {
				var out []string
				for _, a := range m.Actions {
					out = append(out, a.Label+":"+string(a.State))
				}
				return out
			}
		}
		t.Fatalf("message %s not listed", id)
		return nil
	}
	if got := strings.Join(actionsOf("msg_a1"), ","); got != "one:ready,two:started" {
		t.Fatalf("msg_a1 actions = %q", got)
	}
	if got := strings.Join(actionsOf("msg_a2"), ","); got != "run:ready" {
		t.Fatalf("msg_a2 actions = %q", got)
	}
	if got := actionsOf("msg_user"); len(got) != 0 {
		t.Fatalf("user message got actions %v", got)
	}
	var ids []string
	for _, a := range res.ReplyActions {
		ids = append(ids, a.ID)
	}
	want := []string{byMessage[0].ID, byMessage[1].ID, byRun[0].ID, orphan[0].ID}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("ReplyActions = %v, want %v", ids, want)
	}

	// A page without the run's messages still carries every action.
	page, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: thr.ID, BeforeID: "msg_a1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 1 || len(page.Messages[0].Actions) != 0 || len(page.ReplyActions) != 4 {
		t.Fatalf("older page = %d messages, %d actions on first, %d reply actions", len(page.Messages), len(page.Messages[0].Actions), len(page.ReplyActions))
	}
}

func TestReplyActionsCascadeWithThreadDelete(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr := newReplyActionThread(t, s)
	keep := newReplyActionThread(t, s)
	created, err := s.CreateReplyActions(ctx, thr.ID, "msg_1", "", replyActionInputs("a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateReplyActions(ctx, keep.ID, "msg_1", "", replyActionInputs("b")); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThread(ctx, thr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetReplyAction(ctx, created[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetReplyAction after thread delete: err = %v, want ErrNotFound", err)
	}
	if left, err := s.ListReplyActions(ctx, keep.ID, ""); err != nil || len(left) != 1 {
		t.Fatalf("other thread's actions = (%d, %v), want 1", len(left), err)
	}
}

func TestListMessagesExcludesInactiveMessageReplyActions(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr := newReplyActionThread(t, s)

	for _, id := range []string{"msg_old", "msg_active"} {
		if _, err := s.CreateMessage(ctx, protocol.Message{
			ID: id, ThreadID: thr.ID, Role: protocol.RoleAssistant, Status: "complete", Text: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateReplyActions(ctx, thr.ID, "msg_old", "", replyActionInputs("stale")); err != nil {
		t.Fatal(err)
	}
	activeActs, err := s.CreateReplyActions(ctx, thr.ID, "msg_active", "", replyActionInputs("keep"))
	if err != nil {
		t.Fatal(err)
	}
	unattachedActs, err := s.CreateReplyActions(ctx, thr.ID, "", "", replyActionInputs("unattached"))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		_, err := w.Execute(ctx, `UPDATE messages SET is_active = 0 WHERE id = ?`, "msg_old")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: thr.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ReplyActions) != 2 {
		t.Fatalf("ReplyActions = %+v, want only active and unattached (2)", res.ReplyActions)
	}
	if res.ReplyActions[0].ID != activeActs[0].ID || res.ReplyActions[1].ID != unattachedActs[0].ID {
		t.Fatalf("ReplyActions IDs = [%s, %s], want [%s, %s]", res.ReplyActions[0].ID, res.ReplyActions[1].ID, activeActs[0].ID, unattachedActs[0].ID)
	}
}
